#!/usr/bin/env python3
"""Validate all FDBase Workspace Suite manifests, SQL schema isolation, icons, docs, and hygiene."""

from __future__ import annotations

import ipaddress
import json
import pathlib
import re
import sys

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent

EXPECTED_PLUGINS = {
    "workspace-calendar": ("app_workspace_calendar", 5),
    "workspace-meetings": ("app_workspace_meetings", 11),
    "workspace-projects": ("app_workspace_projects", 4),
    "workspace-hub-chat": ("app_workspace_hub_chat", 6),
}

SECRET_FIELD_HINTS = (
    "secret",
    "token",
    "password",
    "passwd",
    "api_key",
    "apikey",
    "private_key",
    "access_key",
)

FORBIDDEN_PATTERNS = [
    (re.compile(r"/Users/"), "local macOS path"),
    (re.compile(r"realchendahuang/fdbase"), "stale personal module path"),
    (re.compile(r"github\.com/fdbase/fdbase/server/internal/"), "forbidden host internal import"),
    (re.compile(r"\bghp_[A-Za-z0-9]{20,}\b"), "GitHub personal access token"),
    (re.compile(r"\bsk-[A-Za-z0-9]{20,}\b"), "API secret key"),
]

MAX_ICON_SVG_BYTES = 16 * 1024

UNSAFE_SVG_PATTERNS = [
    (re.compile(r"<\s*(?:script|foreignObject|iframe|object|embed)\b", re.IGNORECASE), "forbidden SVG tag"),
    (re.compile(r"\bon[a-z]{2,24}\s*=", re.IGNORECASE), "inline SVG event handler"),
    (re.compile(r"javascript\s*:", re.IGNORECASE), "javascript: URI in SVG"),
    (re.compile(r"(?:xlink:)?href\s*=\s*[\"']\s*https?:", re.IGNORECASE), "external URL reference in SVG"),
]

FORBIDDEN_PUBLIC_FK_RE = re.compile(
    r"\bREFERENCES\s+(?:public\.)?(organizations|spaces|users|agent_runs|im_channels)\b",
    re.IGNORECASE,
)


def validate_egress_domain(pattern: str) -> str | None:
    p = pattern.strip().lower().rstrip(".")
    if not p or p in ("*", "*.*"):
        return f"egress domain {pattern!r} is too permissive"
    if any(ch in p for ch in " /\\:@?#"):
        return f"egress domain {pattern!r} must be a bare hostname or *.suffix"
    check_host = p[2:] if p.startswith("*.") else p
    if "*" in check_host or (p.startswith("*.") and "." not in check_host):
        return f"invalid wildcard egress domain {pattern!r}"
    try:
        ipaddress.ip_address(check_host)
        return f"egress domain {pattern!r} must not be a raw IP literal"
    except ValueError:
        pass
    if check_host in ("localhost", "metadata.google.internal", "metadata.goog") or check_host.endswith(".localhost"):
        return f"egress domain {pattern!r} targets forbidden local/metadata host"
    return None


def validate_extension_docs_and_icon(ext_dir: pathlib.Path) -> list[str]:
    errs: list[str] = []
    rel_dir = str(ext_dir.relative_to(REPO_ROOT))
    for req_doc in ("README.md", "README.zh-CN.md"):
        doc_path = ext_dir / req_doc
        if not doc_path.is_file() or not doc_path.read_text(encoding="utf-8").strip():
            errs.append(f"{rel_dir}: missing or empty required {req_doc} (Extension Standard v1)")

    icon_path = ext_dir / "icon.svg"
    if not icon_path.is_file():
        errs.append(f"{rel_dir}: missing required icon.svg (Extension Standard v1)")
    else:
        raw = icon_path.read_bytes()
        if len(raw) == 0 or len(raw) > MAX_ICON_SVG_BYTES:
            errs.append(f"{rel_dir}/icon.svg: size must be 1..{MAX_ICON_SVG_BYTES} bytes")
        else:
            try:
                svg_text = raw.decode("utf-8")
            except UnicodeDecodeError:
                errs.append(f"{rel_dir}/icon.svg: must be valid UTF-8")
            else:
                if "<svg" not in svg_text.lower() or "</svg>" not in svg_text.lower():
                    errs.append(f"{rel_dir}/icon.svg: missing <svg> root element")
                for pat, label in UNSAFE_SVG_PATTERNS:
                    if pat.search(svg_text):
                        errs.append(f"{rel_dir}/icon.svg: {label}")
    return errs


def validate_migrations(ext_dir: pathlib.Path, expected_schema: str, expected_tables: int) -> list[str]:
    errs: list[str] = []
    rel_dir = str(ext_dir.relative_to(REPO_ROOT))
    mig_dir = ext_dir / "migrations"
    sql_path = mig_dir / "0001_init.sql"
    if not sql_path.is_file():
        return [f"{rel_dir}: missing required migrations/0001_init.sql"]

    sql = sql_path.read_text(encoding="utf-8")
    if f"CREATE SCHEMA IF NOT EXISTS {expected_schema}" not in sql:
        errs.append(f"{rel_dir}/migrations/0001_init.sql: must declare CREATE SCHEMA IF NOT EXISTS {expected_schema}")

    all_sql_files = sorted(mig_dir.glob("*.sql"))
    combined_sql = "\n".join(p.read_text(encoding="utf-8") for p in all_sql_files)

    m_fk = FORBIDDEN_PUBLIC_FK_RE.search(combined_sql)
    if m_fk:
        errs.append(f"{rel_dir}/migrations: forbidden cross-public FK to {m_fk.group(1)!r}")

    table_matches = re.findall(
        rf"CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+{re.escape(expected_schema)}\.([a-z0-9_]+)",
        sql,
        flags=re.IGNORECASE,
    )
    if len(table_matches) != expected_tables:
        errs.append(
            f"{rel_dir}/migrations/0001_init.sql: expected {expected_tables} tables in {expected_schema}, found {len(table_matches)} ({table_matches})"
        )

    all_tables = re.findall(
        rf"CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+{re.escape(expected_schema)}\.([a-z0-9_]+)",
        combined_sql,
        flags=re.IGNORECASE,
    )
    for tbl in all_tables:
        enable_re = re.compile(
            rf"ALTER\s+TABLE\s+{re.escape(expected_schema)}\.{re.escape(tbl)}\s+ENABLE\s+ROW\s+LEVEL\s+SECURITY",
            re.IGNORECASE,
        )
        force_re = re.compile(
            rf"ALTER\s+TABLE\s+{re.escape(expected_schema)}\.{re.escape(tbl)}\s+FORCE\s+ROW\s+LEVEL\s+SECURITY",
            re.IGNORECASE,
        )
        if not enable_re.search(combined_sql):
            errs.append(f"{rel_dir}/migrations: table {expected_schema}.{tbl} missing ENABLE ROW LEVEL SECURITY")
        if not force_re.search(combined_sql):
            errs.append(f"{rel_dir}/migrations: table {expected_schema}.{tbl} missing FORCE ROW LEVEL SECURITY")
        policy_re = re.compile(
            rf"CREATE\s+POLICY\s+\S+\s+ON\s+{re.escape(expected_schema)}\.{re.escape(tbl)}\b",
            re.IGNORECASE,
        )
        if not policy_re.search(combined_sql):
            errs.append(f"{rel_dir}/migrations: table {expected_schema}.{tbl} missing CREATE POLICY")

    fail_open_org_rls_re = re.compile(
        r"NULLIF\s*\(\s*current_setting\s*\(\s*'fdbase\.org_id'\s*,\s*true\s*\)\s*,\s*''\s*\)\s+IS\s+NULL\s+OR",
        re.IGNORECASE,
    )
    if fail_open_org_rls_re.search(combined_sql):
        errs.append(
            f"{rel_dir}/migrations: forbidden fail-open org_id RLS policy "
            "(must require org_id::text = NULLIF(current_setting('fdbase.org_id', true), ''))"
        )

    if ext_dir.name == "workspace-hub-chat" and re.search(r"\bCREATE\s+TABLE\b.*\bagent_runs\b", combined_sql, re.IGNORECASE):
        errs.append(f"{rel_dir}/migrations: must NOT define agent_runs table (owned by core host)")

    return errs


def validate_manifest(path: pathlib.Path) -> list[str]:
    errs: list[str] = []
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        return [f"{path.relative_to(REPO_ROOT)}: invalid JSON: {exc}"]

    rel = str(path.relative_to(REPO_ROOT))
    if data.get("schemaVersion") != "fdbase.ext/v2":
        errs.append(f"{rel}: expected schemaVersion 'fdbase.ext/v2', got {data.get('schemaVersion')!r}")

    for req in ("id", "slug", "version", "license"):
        if not str(data.get(req, "")).strip():
            errs.append(f"{rel}: missing required field {req!r}")

    if data.get("license") != "Apache-2.0":
        errs.append(f"{rel}: expected Apache-2.0 license, got {data.get('license')!r}")

    slug = str(data.get("slug", ""))
    if slug != path.parent.name:
        errs.append(f"{rel}: slug {slug!r} must match directory name {path.parent.name!r}")

    for i18n_field in ("name", "description"):
        obj = data.get(i18n_field)
        if not isinstance(obj, dict) or not obj.get("en") or not obj.get("zh-CN"):
            errs.append(f"{rel}: {i18n_field} must include both 'en' and 'zh-CN'")

    runtime = data.get("runtime")
    if not isinstance(runtime, dict) or runtime.get("tier") != "sidecar":
        errs.append(f"{rel}: runtime.tier must be 'sidecar'")
    if isinstance(runtime, dict) and runtime.get("transport") != "unix_socket":
        errs.append(f"{rel}: runtime.transport must be 'unix_socket' for Tier-2 sidecar parity, got {runtime.get('transport')!r}")
    if isinstance(runtime, dict) and runtime.get("endpoint"):
        errs.append(f"{rel}: runtime.endpoint must be omitted for unix_socket sidecar manifests")
    if isinstance(runtime, dict) and not runtime.get("healthcheck"):
        errs.append(f"{rel}: runtime.healthcheck is required")

    storage = data.get("storage")
    expected_schema = EXPECTED_PLUGINS.get(slug, ("", 0))[0]
    if not isinstance(storage, dict) or storage.get("pgIsolation") != "app_schema":
        errs.append(f"{rel}: storage.pgIsolation must be 'app_schema'")
    elif expected_schema and storage.get("schemaName") != expected_schema:
        errs.append(f"{rel}: storage.schemaName must be {expected_schema!r}, got {storage.get('schemaName')!r}")

    props = (data.get("configSchema") or {}).get("properties") or {}
    if isinstance(props, dict):
        for field_name, field_def in props.items():
            lower = field_name.lower()
            if any(hint in lower for hint in SECRET_FIELD_HINTS):
                if not isinstance(field_def, dict) or field_def.get("x-secret") is not True:
                    errs.append(f"{rel}: secret-like configSchema field {field_name!r} must declare x-secret: true")

    egress = (data.get("permissions") or {}).get("egressDomains") or []
    for dom in egress:
        d_err = validate_egress_domain(str(dom))
        if d_err:
            errs.append(f"{rel}: {d_err}")

    expected_endpoint_prefix = f"/api/v1/ext/routes/{slug}/"
    for idx, slot in enumerate(data.get("uiSlots") or []):
        if not isinstance(slot, dict):
            continue
        slot_props = slot.get("props") if isinstance(slot.get("props"), dict) else {}
        if slot_props.get("render_tier") == "l2_iframe":
            platforms = slot_props.get("platforms")
            if platforms != ["web", "desktop"]:
                errs.append(f"{rel}: uiSlots[{idx}] l2_iframe slot must declare props.platforms=['web', 'desktop']")
            fb = slot_props.get("mobile_fallback")
            if fb not in ("summary_card", "link", "hidden"):
                errs.append(f"{rel}: uiSlots[{idx}] l2_iframe slot has invalid props.mobile_fallback {fb!r}")
            ep = str(slot_props.get("tone_ir_endpoint") or "").strip()
            if fb == "summary_card":
                if not ep.startswith(expected_endpoint_prefix) or ".." in ep or "://" in ep or ep.startswith("//"):
                    errs.append(
                        f"{rel}: uiSlots[{idx}] summary_card slot tone_ir_endpoint {ep!r} must start with {expected_endpoint_prefix!r}"
                    )

    return errs


def scan_hygiene() -> list[str]:
    errs: list[str] = []
    skip_dirs = {".git", "dist", "bin"}
    self_path = pathlib.Path(__file__).resolve()
    for p in sorted(REPO_ROOT.rglob("*")):
        if any(part in skip_dirs for part in p.parts) or not p.is_file():
            continue
        if p.resolve() == self_path:
            continue
        try:
            text = p.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue
        for pat, label in FORBIDDEN_PATTERNS:
            if pat.search(text):
                errs.append(f"{p.relative_to(REPO_ROOT)}: matched forbidden {label}")
    return errs


def main() -> int:
    manifests = sorted(REPO_ROOT.glob("*/fdbase-extension.json"))
    if len(manifests) != len(EXPECTED_PLUGINS):
        print(
            f"ERROR: expected {len(EXPECTED_PLUGINS)} workspace plugin manifests, found {len(manifests)}",
            file=sys.stderr,
        )
        return 1

    errors: list[str] = []
    seen_slugs: set[str] = set()
    for m in manifests:
        slug = m.parent.name
        errors.extend(validate_manifest(m))
        errors.extend(validate_extension_docs_and_icon(m.parent))
        if slug in EXPECTED_PLUGINS:
            exp_schema, exp_tables = EXPECTED_PLUGINS[slug]
            errors.extend(validate_migrations(m.parent, exp_schema, exp_tables))
        else:
            errors.append(f"unexpected plugin directory {slug!r}")
        if slug in seen_slugs:
            errors.append(f"duplicate plugin slug {slug!r}")
        seen_slugs.add(slug)

    missing = sorted(set(EXPECTED_PLUGINS) - seen_slugs)
    for slug in missing:
        errors.append(f"missing required plugin directory {slug!r}")

    errors.extend(scan_hygiene())

    if errors:
        for e in errors:
            print(f"FAIL: {e}", file=sys.stderr)
        return 1

    print(
        f"WORKSPACE_SUITE_MANIFEST_PASS: {len(manifests)} plugin manifests, SQL schemas, icons & docs validated, 0 hygiene issues."
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
