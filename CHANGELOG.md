# Changelog

## Unreleased

### Added
- Decoupled foreground/background concurrency channels and hierarchical Linux `cgroup v2` slices: background tasks (`POST /rooms/{token}/exec` with `async:true` and `POST /commands/jobs`) acquire dedicated per-room (`--max-bg-per-room`, default `3`, `429 room_bg_busy`) and host-wide (`--max-active-bg`, default `12`, `429 bg_busy`) slots so foreground agent commands (`--room-fg-concurrency`, default `2`; `--max-active-exec`, default `8`) continue executing with zero blocking; on Linux `systemd` hosts, all scopes in a room share `keel_sandbox-r_<room>.slice` nested under pool-wide `keel_sandbox.slice` (`--total-memory-max-mb`, default `6144` MiB).
- Out-of-sandbox host vault (`VaultDir` / `--vault-dir`) and outbound credential broker (`/credentials`, `/rooms/{token}/credentials`, and `/__keel_egress/{name}` gateway on `EgressProxy`): migrates `EnvStore` out of workspace `.agentos/env.json`, keeps brokered API tokens strictly on the host (`0600`), injects non-secret `KEEL_EGRESS_<NAME>_URL` local gateway endpoints into sandboxed processes, blocks path traversal & cross-origin `3xx` redirect leaks, and wipes the room vault on lease expiry/release.
- End-to-end four-gate red-team regression suite (`security_gates_test.go` & `credentials_test.go`) verifying mount, process/lease, egress, and secret isolation across Linux `bwrap` and macOS `Seatbelt`.
- Multi-tenant room pool (`RoomManager`) and `/rooms` HTTP lifecycle API (`POST /rooms`, `GET /rooms/{token}`, `POST /rooms/{token}/renew`, `DELETE /rooms/{token}`) with 256-bit opaque `leaseToken` (SHA-256 hashed on disk), owner-scoped idempotency & release authorization, soft-idle hibernation (`hibernated`), hard TTL expiry (`410 expired` with zero silent directory recreation), startup crash reconciliation, and isomorphic `/rooms/{token}/...` subroutes plus `/exec` & `/cancel`.
- Host-wide concurrency semaphore (`--max-active-exec` / `KEEL_SANDBOX_MAX_ACTIVE_EXEC`), single-active-exec per-room slot (`RoomSlot`), and Linux `cgroup v2` transient `systemd-run --scope` resource limits (`MemoryMax`, `MemorySwapMax=0`, `CPUQuota`, `TasksMax`, plus `--require-cgroup` Fail-Closed flag).
- Pure Go `Confiner` abstraction (`bwrap` on Linux, `sandbox-exec` on macOS) with Fail-Closed startup probing.
- Explicit read-only toolchain mounts via `--ro-mount` / `KEEL_SANDBOX_RO_MOUNTS`, integrated with `DiscoverPythonRuntimes` and exposed on `GET /info`.
- Host-side controlled HTTP + HTTPS `CONNECT` egress proxy (`EgressProxy`) with SSRF & DNS-rebinding protection and optional `--egress-allow-domain` / `KEEL_SANDBOX_EGRESS_ALLOW_DOMAINS`, plus built-in Linux `--unshare-net` Unix-socket bridge (`__netns-bridge`).

### Fixed
- `cgroup=systemd-user`：外层 `systemd-run --user --scope` 补上宿主机进程中的 `XDG_RUNTIME_DIR` 与 `DBUS_SESSION_BUS_ADDRESS`（有值才带），以便连接 user D-Bus；内层沙箱命令经 `env -i` 只继承清洗后的环境。前台命令、后台作业、技能命令与持久 shell 共用这条边界。

### Changed
- Replaced coarse `bwrap --ro-bind / /` with minimal system read-only whitelist mounts + `--unshare-pid` / `--unshare-ipc` / `--unshare-uts` / `--unshare-net` + isolated `/tmp`.
- Hardened macOS Seatbelt profile to deny reading sensitive host credential paths (`~/.ssh`, `~/.aws`, Docker socket, etc.) and restrict outbound traffic to the controlled proxy.
- Replaced raw `os.Environ()` inheritance in child processes with sanitized base environment (`BuildChildEnv`) so host secrets such as `KEEL_SANDBOX_API_KEY` never enter the sandbox.
- Enforced process-group cancellation (`cmd.Cancel` + `WaitDelay`) on command timeouts and soft-idle deferral while a persistent shell command is running.

## 0.5.0 — 2026-10-20

### Added
- Room-level env store: `GET /env`, `PUT /env`, `PUT /env/{key}`, `DELETE /env/{key}`. Persisted at workspace `.agentos/env.json` (mode `0600`, plaintext). Keys listed in `secrets` are returned as `"***"`.
- New shells (`POST /shells`, including `init`) and one-shot commands (`POST /commands` without `shellId`, plus `POST /commands/jobs`) inherit that map. Shell `path` / `export` override room keys. `POST /commands` with `shellId` does not re-merge; a running shell keeps the env from create time.
- `GET /info` adds `capabilities.envStore` and `envKeyCount` (count only, no values).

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
