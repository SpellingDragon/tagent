Session memory recall sub-agent delegation. Retrieve past conversations, decisions, and execution results within the statically authorized memory namespaces (`memory.read_namespaces`).

Backed by the three `tool/recall` tools:
- `recall_query`: Semantic and keyword search over authorized scopes (optional `types`, `since`/`until`, `limit`, `cursor`).
- `recall_get`: Exact read of a committed event body by `key` with byte-range paging (`offset`, `max_bytes`).
- `recall_recent`: Newest-first paging of recent committed events (optional `types`, `since`/`until`, `limit`).

Use this tool to:
- Remember what was discussed, decided, or executed earlier in the session or authorized namespaces
- Retrieve results of previous actions or searches
- Recall user context or preferences from earlier turns

Call recall when the user refers to "earlier", "before", "last time", or when context from previous conversation turns is needed. Each call runs as a non-blocking single-turn asynchronous sub-agent task whose result returns in a follow-up turn.

## event_keys parameter (when configured via `event_params`)
When the delegation declares `event_params: [event_keys]`, pass relevant event keys from your conversation context (the `[evt_KEY|type]` prefixes) to forward explicit event references to the recall agent. When `event_keys` is omitted, no event references are forwarded; the recall agent queries its authorized scopes directly using `recall_query`, `recall_get`, and `recall_recent`.
