# Workspace Meetings (`workspace-meetings`)

Meeting transcripts, ASR transcription with lossless WAV chunking, dual-ink AI & deterministic note enhancement, speaker refinement, multi-format export, pure-Go attachment parsing, retention cleanup, and DECISIONS #26 host `scoped-ticket` / `vfs-stream` audio streaming for FDBase spaces.

[简体中文说明](README.zh-CN.md)

## Features

- **Isolated PostgreSQL Schema (`app_workspace_meetings`)**: Owns `meetings`, `meeting_rules`, and `meeting_attachments` with zero physical foreign keys to `public.*` and zero biometric voiceprint tables (BIPA/GDPR/PIPL compliant).
- **Strict Tenant & SpaceACL Isolation**: Every HTTP route, Agent/MCP tool, search query, and URI resolution validates authenticated `Principal` (`OrgID`, `SpaceRoles`/`SpaceSlug`, `Role`, and `Scopes`).
- **Host DECISIONS #26 Audio Streaming (`scoped-ticket` / `vfs-stream`)**: Requests short-lived single-file tickets directly from host `POST /api/v1/spaces/{slug}/files/scoped-ticket` and streams audio out-of-band via `/api/v1/ext/vfs-stream/{ticket}` (zero local HMAC secret, zero Base64 JSON-RPC buffering).
- **ASR Transcription & WAV Chunking**: OpenAI Whisper-compatible `/v1/audio/transcriptions` client with pure-Go PCM WAV frame-aligned chunking (`<= 20 MiB`) and millisecond timestamp stitching.
- **Dual-Ink Note Enhancement & Recipes**: Supports 5 built-in scene templates (`general`, `sales`, `review`, `interview`, `weekly`), custom templates, optional LLM enhancement with deterministic fallback, and cross-meeting extraction recipes without ever overwriting handwritten `user_notes_md`.
- **Speaker & Segment Refinement, Multi-Format Export & Attachment Parsing**: Rename speakers, edit transcript segments, export to Markdown/SRT/WebVTT/JSON, parse `.srt`/`.vtt`/`.docx`/`.pdf`/`.md`/`.txt` attachments in pure Go, push action items to host tables/projects, and enforce `burn_24h` / `burn_7d` `purge_raw_at` retention sweeps.
- **Sandboxed Tone UI v1.3 Iframe**: Embedded L2 UI served from `/apps/workspace-meetings/index.html` over strict CSP and MessageChannel `api_proxy` RPC.

## Running Standalone

```bash
CGO_ENABLED=0 go build -o bin/workspace-meetings ./workspace-meetings/cmd
FDBASE_WIRE_ENDPOINT=ws://127.0.0.1:8080/api/v1/ext/wire/ws \
FDBASE_GATEWAY_URL=http://127.0.0.1:8080 \
FDBASE_PLUGIN_TOKEN=<token> \
./bin/workspace-meetings -health-addr :18102
```
