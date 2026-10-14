# Changelog

## 0.4.0 — 2026-10-14

### Added
- `POST /files/submit` — place a skill file from base64 `bytes` or an allowlisted `https` URL (explicit `http://` prefixes only), then return `{ path, hash, skipped }`. Optional sha256 skips a repeat write. Fetch headers limited to `Authorization` and `X-Amz-*`. Redirects are not followed; `file://` and host filesystem paths are rejected.
- `POST /commands/skill` accepts already-submitted `{ path, hash }` refs. The previous `{ path, url, hash }` payload still fetches from the allowlist (including local directory prefixes).

## 0.3.0 — 2026-10-11

### Added
- `POST /commands/skill` — whitelist fetch (local path or HTTP URL), sha256 verify, write into workspace, then run (Keel TS parity).
- Config: `--skill-allow-prefix` (repeatable), `KEEL_SANDBOX_SKILL_ALLOW_PREFIXES`.
- Approval for HTTP mode: default auto-approve; optional `--approve-webhook` / `KEEL_SANDBOX_APPROVE_WEBHOOK`; `--auto-approve=false` deny-all without webhook.
- `Files.WriteBytes` for binary skill payloads.

### Changed
- Session shells spawn `bash --noprofile --norc`; end-of-command marker passed as printf argument; cmd script mode `0600` and removed after run; stderr sliced from command start.
- File tools resolve relative paths against live `shellId` cwd (hardened join + tests).
- Docker image: go symlinks + `/etc/profile.d/keel-path.sh` so `bash -lc` one-shots see the toolchain.

### Docs
- NOTES.md trimmed to remaining true gaps; README updated for skill + approve.

## 0.2.0 — 2026-10-11

- Initial Keel-compatible HTTP runtime port (files, commands, jobs, shells, /info pythonRuntimes, Docker image).
