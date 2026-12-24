Information, skill, and workflow discovery sub-agent delegation. Searches local skills and authorized discovery sources to find how to accomplish tasks.

Local skill discovery is backed by the two `tool/knowledge` tools:
- `skill_search`: Search declared skill repositories by task-domain keywords.
- `skill_load`: Load a matched skill's body into request context.

External capability discovery uses read-only `mcp_discover` (and any host-configured search or read-only retrieval tools).

Use this BEFORE action when:
- You need an approach for a task (fetch a URL, process a file, deploy, etc.) — knowledge searches local skills via `skill_search` / `skill_load` for ready-made workflows
- You need facts, documentation, or current information from configured research sources
- You need an external capability (search, APIs, data sources) — knowledge discovers registered MCP tools via `mcp_discover` and returns the exact `mcp_call` invocation

Knowledge discovers how to do it; action executes it. For past conversation memory, delegate to `recall`. Each call runs as a non-blocking single-turn asynchronous sub-agent task whose result returns in a follow-up turn.

## event_keys parameter (when configured via `event_params`)
When the delegation declares `event_params: [event_keys]`, pass relevant event keys from your conversation context (the `[evt_KEY|type]` prefixes) to forward explicit event references to the knowledge agent. When `event_keys` is omitted, no event references are forwarded.
