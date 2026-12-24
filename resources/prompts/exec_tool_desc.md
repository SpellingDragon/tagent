Managed external command execution surface exposing two tools: `exec_run` and `exec_release`.

Use this surface for direct command execution that does not require dedicated file-editing logic:
- System commands (ls, pwd, whoami, ps, df)
- One-off script or build execution
- Quick file inspection (head, wc)
- Long-running commands or persistent managed sessions

Tools:
- `exec_run`: Run an external command under a declared execution resource session (`command` and `resource` required; optional `args`, `dir`, `kind`, `ttl`, `monitor`).
  - `resource` is a session name (`[A-Za-z0-9_-]{1,64}`, e.g. `wx-fetch`), never a filesystem path or `<kind>:<key>` string.
  - `kind` names the execution resource family (leave empty or set `"tmux"`, the only supported family).
  - Works for both one-off commands and persistent sessions: calling `exec_run` with a live `resource` reuses/reattaches that session and returns its captured output; calling it for a dead held session releases and rebuilds a fresh session; calling it for an already settled resource returns its recorded final output without overwriting it.
  - `ttl` sets the lease duration (e.g. `"30m"`), automatically renewed while the call runs; `monitor` optionally overrides `interval`, `stable_duration`, `interactive_stable_duration`, and `fake_dead_duration`.
  - OS account isolation: commands execute under the host operating-system account statically bound by `agents[*].exec.user` (or the host process account when unset). Model arguments cannot specify or override the OS user; if the declared account is unavailable or switching fails, execution fails closed with `ErrExecUserUnavailable` without silent fallback.
- `exec_release`: Explicitly stop and release the persistent session behind a declared `resource` (and optional `kind`).
  - Returns confirmed stop evidence (`exit` code and recorded final output when available); if stop cannot be confirmed, reports that the resource remains `retained` with the reason.

For structured file reading or editing, prefer the dedicated file tools (`read_file`, `save_file`, `replace_content`) or the appropriate specialist sub-agent. Physical filesystem and process access boundaries are enforced by host OS account permissions rather than an application-layer path sandbox.
