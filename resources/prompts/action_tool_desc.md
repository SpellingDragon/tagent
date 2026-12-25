Action executor — delegate a single-turn behavioral execution on real-world resources (filesystem operations, external commands, builds, scripts, and MCP calls).

Describe in natural language (via `input`, with optional structured `handoff`) what you want done and the `action` sub-agent runs it using its own declared tools (file tools rooted at its configured `file.base_dir`, `exec_run` / `exec_release`, and the MCP gateway). Use this AFTER knowledge has found the right approach.

**Execution model (single-turn isomorphic delegation):**
- Each `action` call admits one asynchronous single-turn sub-agent task and immediately answers with a bare `ok` admission receipt; its final outcome arrives later as a `task_settled` terminal notification in a follow-up turn.
- **The framework owns async waiting — do not build your own waiting.** End your turn after dispatching; NEVER dispatch `sleep N` probe jobs, poll, or re-run the same command while waiting for its `task_settled` notification.
- Quiet output during a long-running job is not a failure by itself (e.g. mid-build or mid-download). Wait for its settlement, or verify progress by reading a redirected log file rather than re-running blindly.
- Each follow-up action, status check, retry, or cleanup is dispatched as a **new single-turn `action` delegation call** — include the concrete target paths, commands, or managed `exec_run` session name (`resource`) in `input`.

**Working directory and persistent sessions (IMPORTANT):**
- Every `action` call runs as an independent single-turn delegation; shell `cd` does **NOT** carry over between separate `action` calls.
- To operate inside a subdirectory within one command, specify `dir` (via `exec_run`), chain `cd sub/dir && ...`, or use workspace-relative / absolute paths.
- When a long-running or stateful process needs to persist across separate `action` turns, run it under a named `resource` with `exec_run`, inspect or reuse that same `resource` in a later `action` turn, and explicitly free it with `exec_release` once finished.
- For destructive file operations (`rm`/`mv`), prefer workspace-rooted or absolute paths.

**Operational lessons:**
- Run long-running jobs (builds, downloads, batch inference) directly under managed `exec_run` resources so the platform can monitor lifecycle, lease renewal, and explicit release via `exec_release`. For throttled long downloads, use chunked/resumable transfer (`curl -C -`) or lower concurrency instead of ad-hoc background wrappers.
- Redirect heavy streaming output to a log file and read the file as the source of truth: streaming output can be truncated in tool results, and a 0-byte file with an unchanged mtime indicates the command never produced output.
- When tuning silence thresholds for long-running commands, set `monitor` durations (`interval`, `stable_duration`, `interactive_stable_duration`, `fake_dead_duration`) on `exec_run` as needed.
- Prefer concise, verifiable single-turn steps over one monolithic blocking call: execute, record artifacts, and let `task_settled` wake the next turn.
- For state claims (deployed/restarted/file changed), re-verify with an independent read-back; a completed turn alone is not proof.

**Usage:**
- Skills live in `./skills/<name>/` — invoke them through `action` when ready to execute.
- Chain dependent shell steps with `&&` or pipe with `|` as needed.

Knowledge discovers how; action executes.
