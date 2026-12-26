#!/usr/bin/env bash
set -euo pipefail

# Deterministic per-arch Tier 2 .fdbpkg packager for FDBase Workspace Suite (ADR-0006 Plan B).
# Enforces <= 50 MiB per-architecture bundles with flat checksums.json, fitout.json,
# optional deterministic Ed25519 signature.ed25519, and deterministic tar metadata across macOS/Linux.

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${REPO_ROOT}/dist"
VERSION="0.9.0"
TARGETS="linux/amd64,linux/arm64,darwin/arm64"
PLUGINS="all"
MAX_TIER2_BYTES=$((50 * 1024 * 1024))
SIGN_KEY_FILE="${FDBASE_SIGNING_KEY_FILE:-}"
SIGN_KEY_B64="${FDBASE_SIGNING_KEY_B64:-}"
SIGN_KEY_ID="${FDBASE_SIGNING_KEY_ID:-}"
SIGNED_AT="${FDBASE_SIGNED_AT:-}"
REQUIRE_SIGNATURE=0

usage() {
  cat <<EOF
Usage: $(basename "$0") [options]
  --plugins <csv|all>     Plugins to package (default: all)
                          Supported: workspace-calendar, workspace-meetings,
                          workspace-projects, workspace-hub-chat
  --targets <csv>         OS/Arch targets (default: linux/amd64,linux/arm64,darwin/arm64)
  --version <semver>      Package version without leading v (default: 0.9.0)
  --out-dir <path>        Output directory (default: ./dist)
  --sign-key <path>       Ed25519 private key file (PKCS#8 PEM or base64; env: FDBASE_SIGNING_KEY_FILE)
  --sign-key-b64 <b64>    Ed25519 private key base64 (env: FDBASE_SIGNING_KEY_B64)
  --key-id <id>           Optional key_id override (env: FDBASE_SIGNING_KEY_ID)
  --signed-at <rfc3339>   Optional RFC3339 signed_at timestamp (default: 1970-01-01T00:00:00Z for determinism)
  --require-signature     Fail closed if no Ed25519 signing key is configured
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --plugins) PLUGINS="$2"; shift 2 ;;
    --targets) TARGETS="$2"; shift 2 ;;
    --version) VERSION="${2#v}"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --sign-key) SIGN_KEY_FILE="$2"; shift 2 ;;
    --sign-key-b64) SIGN_KEY_B64="$2"; shift 2 ;;
    --key-id) SIGN_KEY_ID="$2"; shift 2 ;;
    --signed-at) SIGNED_AT="$2"; shift 2 ;;
    --require-signature) REQUIRE_SIGNATURE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "ERROR: unknown argument: $1" >&2; usage; exit 2 ;;
  esac
done

ALL_PLUGINS=(
  "workspace-calendar"
  "workspace-meetings"
  "workspace-projects"
  "workspace-hub-chat"
)

if [[ ! "${VERSION}" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "ERROR: invalid SemVer version '${VERSION}'" >&2
  exit 2
fi

SIGN_ENABLED=0
if [[ -n "${SIGN_KEY_FILE}" || -n "${SIGN_KEY_B64}" ]]; then
  SIGN_ENABLED=1
elif [[ "${REQUIRE_SIGNATURE}" -eq 1 ]]; then
  echo "ERROR: --require-signature set, but neither --sign-key/--sign-key-b64 nor FDBASE_SIGNING_KEY_* was provided" >&2
  exit 2
fi

SELECTED_PLUGINS=()
if [[ "${PLUGINS}" == "all" ]]; then
  SELECTED_PLUGINS=("${ALL_PLUGINS[@]}")
else
  IFS=',' read -r -a RAW_PLUGINS <<< "${PLUGINS}"
  for item in "${RAW_PLUGINS[@]}"; do
    trimmed="${item//[[:space:]]/}"
    if [[ -n "${trimmed}" ]]; then
      SELECTED_PLUGINS+=("${trimmed}")
    fi
  done
fi

if [[ "${#SELECTED_PLUGINS[@]}" -eq 0 ]]; then
  echo "ERROR: no plugins selected" >&2
  exit 2
fi

IFS=',' read -r -a TARGET_LIST <<< "${TARGETS}"

mkdir -p "${OUT_DIR}"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/fdbase-workspace-pkg.XXXXXX")"
trap 'rm -rf "${WORK_DIR}"' EXIT

SIGNER_BIN=""
if [[ "${SIGN_ENABLED}" -eq 1 ]]; then
  SIGNER_BIN="${WORK_DIR}/bin/fdbpkg-sign"
  mkdir -p "$(dirname "${SIGNER_BIN}")"
  (
    cd "${REPO_ROOT}"
    GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
      go build -trimpath -buildvcs=false -o "${SIGNER_BIN}" ./cmd/fdbpkg-sign
  )
fi

build_binary_once() {
  local pkg_path="$1"
  local bin_name="$2"
  local os="$3"
  local arch="$4"
  local cached="${WORK_DIR}/bin/${os}-${arch}/${bin_name}"
  if [[ -f "${cached}" ]]; then
    echo "${cached}"
    return 0
  fi
  mkdir -p "$(dirname "${cached}")"
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o "${cached}" "${pkg_path}"
  )
  chmod 0755 "${cached}"
  echo "${cached}"
}

write_checksums_json() {
  local stage_dir="$1"
  python3 - "$stage_dir" <<'PY'
import hashlib
import json
import os
import sys

stage_dir = sys.argv[1]
files = []
for root, _, filenames in os.walk(stage_dir):
    for name in filenames:
        full = os.path.join(root, name)
        rel = os.path.relpath(full, stage_dir).replace(os.sep, "/")
        if rel in ("checksums.json", "signature.ed25519"):
            continue
        files.append((rel, full))
files.sort(key=lambda x: x[0])

checksums = {}
for rel, full in files:
    h = hashlib.sha256()
    with open(full, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    checksums[rel] = h.hexdigest()

checksums_path = os.path.join(stage_dir, "checksums.json")
with open(checksums_path, "w", encoding="utf-8") as f:
    json.dump(checksums, f, indent=2, sort_keys=True)
    f.write("\n")
PY
}

sign_stage_checksums() {
  local stage_dir="$1"
  local checksums_path="${stage_dir}/checksums.json"
  local sig_path="${stage_dir}/signature.ed25519"
  local sign_args=(-in "${checksums_path}" -out "${sig_path}")
  if [[ -n "${SIGN_KEY_FILE}" ]]; then
    sign_args+=(-key-file "${SIGN_KEY_FILE}")
  fi
  if [[ -n "${SIGN_KEY_ID}" ]]; then
    sign_args+=(-key-id "${SIGN_KEY_ID}")
  fi
  if [[ -n "${SIGNED_AT}" ]]; then
    sign_args+=(-signed-at "${SIGNED_AT}")
  fi
  # Pass base64 key via environment rather than argv to avoid leaking secrets in process listings.
  FDBASE_SIGNING_KEY_B64="${SIGN_KEY_B64}" "${SIGNER_BIN}" sign "${sign_args[@]}" >/dev/null
}

pack_dir_deterministic() {
  local stage_dir="$1"
  local out_file="$2"
  write_checksums_json "${stage_dir}"
  if [[ "${SIGN_ENABLED}" -eq 1 ]]; then
    sign_stage_checksums "${stage_dir}"
  fi
  python3 - "$stage_dir" "$out_file" "$MAX_TIER2_BYTES" <<'PY'
import gzip
import os
import sys
import tarfile

stage_dir, out_file, max_bytes = sys.argv[1], sys.argv[2], int(sys.argv[3])

all_entries = []
for root, _, filenames in os.walk(stage_dir):
    for name in filenames:
        full = os.path.join(root, name)
        rel = os.path.relpath(full, stage_dir).replace(os.sep, "/")
        all_entries.append((rel, full))
all_entries.sort(key=lambda x: x[0])

with open(out_file, "wb") as raw_f:
    with gzip.GzipFile(filename="", mode="wb", fileobj=raw_f, mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.PAX_FORMAT) as tf:
            for rel, full in all_entries:
                st = os.stat(full)
                ti = tarfile.TarInfo(name=rel)
                ti.size = st.st_size
                ti.mtime = 0
                ti.uid = 0
                ti.gid = 0
                ti.uname = ""
                ti.gname = ""
                ti.mode = 0o755 if (st.st_mode & 0o111) else 0o644
                with open(full, "rb") as f:
                    tf.addfile(ti, f)

size = os.path.getsize(out_file)
if size > max_bytes:
    raise SystemExit(f"ERROR: {out_file} is {size} bytes, exceeding Tier 2 limit ({max_bytes} bytes)")
signed_tag = " [signed]" if any(rel == "signature.ed25519" for rel, _ in all_entries) else ""
print(f"PACKED {os.path.basename(out_file)} ({size} bytes){signed_tag}")
PY
}

for target in "${TARGET_LIST[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  if [[ -z "${os}" || -z "${arch}" || "${os}" == "${arch}" ]]; then
    echo "ERROR: invalid target '${target}' (expected os/arch)" >&2
    exit 2
  fi

  for slug in "${SELECTED_PLUGINS[@]}"; do
    case "${slug}" in
      workspace-calendar|workspace-meetings|workspace-projects|workspace-hub-chat) ;;
      *) echo "ERROR: unsupported plugin slug '${slug}'" >&2; exit 2 ;;
    esac

    stage="${WORK_DIR}/stage/${slug}-${os}-${arch}"
    rm -rf "${stage}"
    mkdir -p "${stage}/sidecar/bin" "${stage}/migrations"

    bin_path="$(build_binary_once "./${slug}/cmd" "${slug}" "${os}" "${arch}")"
    cp "${bin_path}" "${stage}/sidecar/bin/${slug}"
    cp "${REPO_ROOT}/${slug}/fdbase-extension.json" "${stage}/fdbase-extension.json"
    cp "${REPO_ROOT}/${slug}/fitout.json" "${stage}/fitout.json"
    python3 - "${stage}/package.json" "${os}" "${arch}" "sidecar/bin/${slug}" <<'PY'
import json, sys
dst, target_os, target_arch, ep = sys.argv[1:5]
with open(dst, "w", encoding="utf-8") as f:
    json.dump({"arch": target_arch, "entrypoint": ep, "os": target_os}, f, indent=2, sort_keys=True)
    f.write("\n")
PY

    for req_asset in icon.svg README.md README.zh-CN.md ui/index.html ui/app.js; do
      if [[ ! -f "${REPO_ROOT}/${slug}/${req_asset}" ]]; then
        echo "ERROR: ${slug} is missing required ${req_asset}" >&2
        exit 2
      fi
      if [[ "${req_asset}" != ui/* ]]; then
        cp "${REPO_ROOT}/${slug}/${req_asset}" "${stage}/${req_asset}"
      fi
    done

    for sql_file in "${REPO_ROOT}/${slug}/migrations"/*.sql; do
      if [[ -f "${sql_file}" ]]; then
        cp "${sql_file}" "${stage}/migrations/$(basename "${sql_file}")"
      fi
    done

    cp "${REPO_ROOT}/LICENSE" "${stage}/LICENSE"
    cp "${REPO_ROOT}/NOTICE" "${stage}/NOTICE"
    out_pkg="${OUT_DIR}/${slug}-${VERSION}-${os}-${arch}.fdbpkg"
    pack_dir_deterministic "${stage}" "${out_pkg}"
  done
done

python3 - "${OUT_DIR}" <<'PY'
import hashlib
import os
import sys

out_dir = sys.argv[1]
pkgs = sorted(f for f in os.listdir(out_dir) if f.endswith(".fdbpkg"))
lines = []
for name in pkgs:
    h = hashlib.sha256()
    with open(os.path.join(out_dir, name), "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    lines.append(f"{h.hexdigest()}  {name}")
with open(os.path.join(out_dir, "SHA256SUMS.txt"), "w", encoding="utf-8") as f:
    f.write("\n".join(lines) + ("\n" if lines else ""))
print(f"WROTE SHA256SUMS.txt ({len(lines)} archive(s))")
PY
