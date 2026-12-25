Delegate to the knowledge agent: a read-only research turn that searches and loads skills, discovers registered MCP metadata, and reads files via `read_file` (relative paths resolve from its configured `file.base_dir`).

Use it when the answer needs material the conversation does not carry: a skill's procedure, a local document readable by the host OS account, or a lookup described in the knowledge agent's own prompt. The turn runs on that agent's own read-only tools (`skill_search`, `skill_load`, `read_file`, `mcp_discover`), and its answer returns as the terminal notification of the admitted task.

Do not use it to send messages, execute commands, invoke external MCP tools, or reach memory: this conversation routes execution to `action` and history lookup to `recall`.
