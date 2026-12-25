# Workspace Meetings (`workspace-meetings`)

Meeting transcripts, ADR-0011 Step 1–3 pure-software voice intelligence (governed enterprise voiceprints, hotword glossary & evolve-diff flywheel, cross-device capture sessions with 3-layer deduplication, explicit cross-space promotion, 7-state honest retrieval with CJK FTS, and HITL Ontology action proposals), dual-ink AI & deterministic note enhancement, speaker refinement, multi-format export, pure-Go attachment parsing, retention cleanup, and DECISIONS #26 host `scoped-ticket` / `vfs-stream` audio streaming for FDBase spaces.

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_meetings`, 11 Tables)**: Owns `meetings`, `meeting_rules`, `meeting_attachments`, `org_voiceprint_policies`, `speaker_voiceprints`, `voiceprint_prototypes`, `asr_glossary_terms`, `asr_evolution_candidates`, `capture_sessions`, `audio_segments`, and `meeting_action_proposals` with zero physical foreign keys to `public.*`. Seamlessly supports both fresh PG17 installs and `migrate-adopt-external` non-owner role adoption of legacy host tables.
- **ADR-0011 Step 1 — Governed Voiceprints & ASR Glossary**: Tenant-level `org_voiceprint_policies` (`disabled` default zero-biometric, `personal_only`, `org_opt_in`), multi-prototype voiceprint profiles (`<= 12` prototypes + EMA centroid + Right-to-Erasure hard delete), 0-GPU `ClaimSpeaker` (`asr.reprocess`), hotword/correction glossary (`Top-24` dynamic ASR context), and deterministic/plugin `evolve-diff` candidate approval queue.
- **ADR-0011 Step 2 — Cross-Device Capture Sessions & Explicit Promotion**: Multi-device capture sessions (`desktop_dual_track > mobile_ios = mobile_android > usb_watch > omi_ble > webhook`), 3-layer deduplication (L1 exact SHA-256/`(session_id, seq_no)`, L2 time overlap, L3 `env32:v1` acoustic envelope cosine similarity), extended sources (`tencent_meeting`, `external_sync`), and explicit cross-space promotion (`strip_raw_audio`, `redact_speakers`, `redact_pii`, tenant voiceprint guardrail).
- **ADR-0011 Step 3 — 7-State Honest Retrieval & HITL Action Proposals**: Deterministic 7-state transcript search (`found|truncated|not_found|disabled|privacy_off|no_permission|no_coverage`) with CJK bigram + English FTS tokenization (`< 512 KiB`), `coverage_gaps` detection, prompt-injection-neutralized `<untrusted_meeting_transcript>` blocks, millisecond-evidence-anchored Ontology action proposals (`#t=start_ms-end_ms`, 15-second playback window, `tone.blocks/v1` `ApprovalActionCard`), and idempotent `approval.decided` execution.
- **Strict Tenant & SpaceACL Isolation**: Every HTTP route, Agent/MCP tool, search query (`ext:workspace-meetings`), and URI resolution validates authenticated `Principal` (`OrgID`, `SpaceRoles`/`SpaceSlug`, `Role`, and `Scopes`).
- **Host DECISIONS #26 Audio Streaming (`scoped-ticket` / `vfs-stream`)**: Requests short-lived single-file tickets directly from host `POST /api/v1/spaces/{slug}/files/scoped-ticket` and streams audio out-of-band via `/api/v1/ext/vfs-stream/{ticket}`.
- **Sandboxed Tone UI v1.3 Iframe**: Embedded L2 UI served from `/apps/workspace-meetings/index.html` over strict CSP and MessageChannel `api_proxy` RPC with Workbench, Voiceprints & Glossary, Capture & Promote, and Honest Search & Proposals views.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_GATEWAY_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-meetings -health-addr :18102
```
