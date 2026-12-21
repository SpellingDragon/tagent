#!/usr/bin/env python3
"""Offline converter for tagent's thin streaming RL JSONL log (tagent.record.v1).

Consumes a single append-only JSONL stream file (such as ``attempts.jsonl``) or a
directory containing ``.jsonl`` stream files emitted by ``features/rl`` without
depending on any online seal, lock, manifest, or generation directory.

Pipeline:
  1. Parse ``tagent.record.v1`` lines (``episode``, ``decision``, ``attempt``,
     ``observation``), rejecting legacy or malformed schemas by named reason and
     handling crash-truncated trailing JSON lines honestly.
  2. Correlate ``attempt``, ``decision``, ``episode``, and ``observation`` records
     offline by ``decision_id``, ``attempt_id``, ``episode_id``, and ``session_id``.
  3. Build leakage-free connected episode groups via union-find over
     ``episode_id``, ``parent_id``, ``root_id``, ``ancestors``, ``depends_on``,
     and ``session_id`` so related records never split across ``train`` and ``val``.
  4. Convert completed, error-free attempts to either:
       - ``sft``: tool-aware chat messages (plus ``input_ids``, ``attention_mask``,
         ``loss_mask``, and ``labels`` when a local tokenizer is supplied);
       - ``rl``: prompt-only ``{messages, tools, ...}`` records without leaking the
         assistant response into ``messages``.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import sys
from pathlib import Path
from typing import Any

SCHEMA_CURRENT = "tagent.record.v1"

KIND_EPISODE = "episode"
KIND_DECISION = "decision"
KIND_ATTEMPT = "attempt"
KIND_OBSERVATION = "observation"
RECORD_KINDS = (KIND_EPISODE, KIND_DECISION, KIND_ATTEMPT, KIND_OBSERVATION)

# Matches legacyMarkerFields in features/rl/line.go.
LEGACY_MARKER_FIELDS = (
    "schema_version",
    "capture_scope",
    "run_id",
    "call_id",
    "llm_call",
    "tool_calls",
    "tool_results",
    "missing_reasons",
    "binding_status",
)

# Matches api/model/terminal.go Kind enum (serialized as int unless overridden).
TERMINAL_INT_TO_NAME = {
    0: "unknown",
    1: "completed",
    2: "failed",
    3: "cancelled",
    4: "partial-only",
}
VALID_TERMINAL_NAMES = frozenset(TERMINAL_INT_TO_NAME.values())
TERMINAL_COMPLETED = "completed"

VALID_SDK_ROLES = frozenset(("system", "user", "assistant", "tool"))
TERMINAL_FINISH_REASONS = frozenset(("stop", "length", "tool_calls", "content_filter"))
VALID_LINEAGE = frozenset(("unknown", "known"))
VALID_LOGPROBS_STATES = frozenset(("unknown", "present", "unsupported"))
LOSS_IGNORE_INDEX = -100

# Named rejection reasons recorded in rejected.jsonl and stats.
REASON_CORRUPT_UTF8 = "corrupt_utf8"
REASON_TRUNCATED_TAIL_JSON = "truncated_tail_json"
REASON_CORRUPT_JSON = "corrupt_json"
REASON_NON_OBJECT_JSON = "non_object_json"
REASON_SCHEMA_MISSING = "schema_missing"
REASON_SCHEMA_UNKNOWN = "schema_unknown"
REASON_LEGACY_SCHEMA_LINE = "legacy_schema_line"
REASON_SCHEMA_MISUSE = "schema_misuse"
REASON_LINE_SHAPE = "line_shape"
REASON_LOGPROBS_SOURCE_MISSING = "logprobs_source_missing"
REASON_OBSERVATION_DECISION_MISSING = "observation_decision_missing"
REASON_INVALID_STATE_ENUM = "invalid_state_enum"

REASON_MISSING_ATTEMPT_ID = "missing_attempt_id"
REASON_MISSING_DECISION_ID = "missing_decision_id"
REASON_DUPLICATE_ATTEMPT_ID = "duplicate_attempt_id"
REASON_ATTEMPT_NOT_COMPLETED = "attempt_not_completed"
REASON_ATTEMPT_ERROR = "attempt_error"
REASON_RESPONSE_PARTIAL = "response_partial"
REASON_NONTERMINAL_FINISH_REASON = "nonterminal_finish_reason"
REASON_MISSING_MESSAGES = "missing_messages"
REASON_MISSING_TOOLS = "missing_tools"
REASON_NO_CHOICE = "response_missing_choice"
REASON_BAD_CHOICE_ROLE = "choice_role_not_assistant"
REASON_UNKNOWN_ROLE = "unknown_message_role"
REASON_MULTIMODAL = "multimodal_unsupported"
REASON_UNBOUND_CALL = "unbound_tool_call"
REASON_BROKEN_PAIRING = "history_tool_pairing_broken"
REASON_ORPHAN_RESULT = "orphan_tool_result"
REASON_AMBIGUOUS_TOOL_CALL_ID = "ambiguous_tool_call_id"
REASON_INVALID_ARGS_JSON = "invalid_tool_arguments_json"
REASON_EMPTY_TARGET = "empty_assistant_target"
REASON_MASK_UNSUPPORTED = "template_mask_unsupported"
REASON_TARGET_MASK_EMPTY = "template_mask_unsupported:empty_target_span"

CORRUPT_LINE_REASONS = frozenset((
    REASON_CORRUPT_UTF8,
    REASON_TRUNCATED_TAIL_JSON,
    REASON_CORRUPT_JSON,
    REASON_NON_OBJECT_JSON,
    REASON_SCHEMA_MISSING,
    REASON_SCHEMA_UNKNOWN,
    REASON_LEGACY_SCHEMA_LINE,
    REASON_SCHEMA_MISUSE,
    REASON_LINE_SHAPE,
    REASON_LOGPROBS_SOURCE_MISSING,
    REASON_OBSERVATION_DECISION_MISSING,
    REASON_INVALID_STATE_ENUM,
))


class ConversionError(Exception):
    """Raised when offline conversion cannot proceed honestly."""


class _MaskUnsupported(Exception):
    def __init__(self, reason: str):
        super().__init__(reason)
        self.reason = reason


def _sha256_text(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def _make_rejection(
    reason: str,
    *,
    source: str = "",
    line: int | None = None,
    attempt_id: str = "",
    decision_id: str = "",
    episode_id: str = "",
    detail: str = "",
) -> dict[str, Any]:
    item: dict[str, Any] = {"reason": reason}
    if source:
        item["source"] = source
    if line is not None:
        item["line"] = line
    if attempt_id:
        item["attempt_id"] = attempt_id
    if decision_id:
        item["decision_id"] = decision_id
    if episode_id:
        item["episode_id"] = episode_id
    if detail:
        item["detail"] = detail
    return item


def discover_jsonl_files(input_path: str) -> list[Path]:
    """Return sorted .jsonl files from a file path or directory."""
    path = Path(input_path)
    if not path.exists():
        raise ConversionError(f"input path does not exist: {input_path}")
    if path.is_file():
        if path.suffix != ".jsonl":
            raise ConversionError(f"input file is not a .jsonl file: {input_path}")
        return [path]
    if not path.is_dir():
        raise ConversionError(f"input path is not a file or directory: {input_path}")
    files = sorted(p for p in path.iterdir() if p.is_file() and p.suffix == ".jsonl")
    if not files:
        raise ConversionError(f"no .jsonl files found in directory: {input_path}")
    return files


def normalize_terminal(raw: Any) -> str | None:
    """Decode model.Kind wire representation (int 0..4 or string name)."""
    if isinstance(raw, bool) or raw is None:
        return None
    if isinstance(raw, int):
        return TERMINAL_INT_TO_NAME.get(raw)
    if isinstance(raw, str):
        name = raw.strip()
        return name if name in VALID_TERMINAL_NAMES else None
    return None


def _check_legacy_marker(obj: dict[str, Any]) -> str:
    for field in LEGACY_MARKER_FIELDS:
        if field in obj:
            return field
    return ""


def parse_record_line(obj: Any) -> tuple[dict[str, Any] | None, str | None, str]:
    """Validate one decoded JSON value against the tagent.record.v1 line contract.

    Returns ``(parsed_line_dict, rejection_reason, detail)``.
    """
    if not isinstance(obj, dict):
        return None, REASON_NON_OBJECT_JSON, f"expected JSON object, got {type(obj).__name__}"

    has_schema = "schema" in obj
    marker = _check_legacy_marker(obj)
    if marker:
        if has_schema:
            return None, REASON_SCHEMA_MISUSE, f"declares schema with legacy field {marker!r}"
        return None, REASON_LEGACY_SCHEMA_LINE, f"carries legacy capture field {marker!r}"

    if not has_schema:
        return None, REASON_SCHEMA_MISSING, "missing top-level schema field"

    schema = obj.get("schema")
    if not isinstance(schema, str) or not schema:
        return None, REASON_SCHEMA_UNKNOWN, f"invalid schema value: {schema!r}"
    if schema != SCHEMA_CURRENT:
        return None, REASON_SCHEMA_UNKNOWN, f"unsupported schema {schema!r}"

    kind = obj.get("kind")
    if kind not in RECORD_KINDS:
        return None, REASON_LINE_SHAPE, f"unknown or missing kind {kind!r}"

    present = [k for k in RECORD_KINDS if obj.get(k) is not None]
    if len(present) != 1 or present[0] != kind:
        return (
            None,
            REASON_LINE_SHAPE,
            f"kind {kind!r} does not match present payloads {present!r}",
        )

    payload = obj[kind]
    if not isinstance(payload, dict):
        return None, REASON_LINE_SHAPE, f"payload {kind!r} must be a JSON object"

    payload_schema = payload.get("schema")
    if payload_schema is not None and payload_schema != SCHEMA_CURRENT:
        return (
            None,
            REASON_SCHEMA_UNKNOWN,
            f"payload schema {payload_schema!r} does not match {SCHEMA_CURRENT!r}",
        )

    if kind == KIND_EPISODE:
        lineage = payload.get("lineage", "unknown")
        if lineage not in VALID_LINEAGE:
            return None, REASON_INVALID_STATE_ENUM, f"unknown episode lineage {lineage!r}"
        for dep in payload.get("depends_on") or []:
            if not isinstance(dep, dict):
                return None, REASON_LINE_SHAPE, "episode depends_on entry must be an object"
            dep_lineage = dep.get("lineage", "unknown")
            if dep_lineage not in VALID_LINEAGE:
                return (
                    None,
                    REASON_INVALID_STATE_ENUM,
                    f"unknown dependency lineage {dep_lineage!r}",
                )
    elif kind == KIND_ATTEMPT:
        logprobs = payload.get("logprobs", "unknown")
        if logprobs not in VALID_LOGPROBS_STATES:
            return None, REASON_INVALID_STATE_ENUM, f"unknown logprobs state {logprobs!r}"
        if logprobs == "unsupported" and not str(payload.get("logprobs_source") or "").strip():
            return (
                None,
                REASON_LOGPROBS_SOURCE_MISSING,
                "logprobs='unsupported' requires non-empty logprobs_source",
            )
    elif kind == KIND_OBSERVATION:
        if not str(payload.get("decision_id") or "").strip():
            return (
                None,
                REASON_OBSERVATION_DECISION_MISSING,
                "observation record missing decision_id",
            )

    return {"schema": schema, "kind": kind, "payload": payload}, None, ""


def load_record_stream(
    input_path: str,
    *,
    fail_on_corrupt: bool = False,
) -> tuple[list[dict[str, Any]], list[dict[str, Any]], dict[str, int]]:
    """Read one JSONL file or directory of JSONL files into validated lines and rejections."""
    files = discover_jsonl_files(input_path)
    lines_out: list[dict[str, Any]] = []
    rejections: list[dict[str, Any]] = []
    stats = {
        "files_read": len(files),
        "lines_total": 0,
        "lines_parsed": 0,
        "lines_corrupt": 0,
        "truncated_tail_lines": 0,
    }

    for path in files:
        source = str(path)
        raw_lines = path.read_bytes().splitlines()
        last_nonempty_lineno = 0
        for lineno, raw in enumerate(raw_lines, 1):
            if raw.strip():
                last_nonempty_lineno = lineno

        for lineno, raw in enumerate(raw_lines, 1):
            if not raw.strip():
                continue
            stats["lines_total"] += 1
            try:
                text = raw.decode("utf-8")
            except UnicodeDecodeError as exc:
                stats["lines_corrupt"] += 1
                rej = _make_rejection(
                    REASON_CORRUPT_UTF8, source=source, line=lineno, detail=str(exc)
                )
                rejections.append(rej)
                if fail_on_corrupt:
                    raise ConversionError(f"{source}:{lineno}: {REASON_CORRUPT_UTF8}: {exc}")
                continue

            try:
                obj = json.loads(text)
            except json.JSONDecodeError as exc:
                is_tail = lineno == last_nonempty_lineno
                reason = REASON_TRUNCATED_TAIL_JSON if is_tail else REASON_CORRUPT_JSON
                stats["lines_corrupt"] += 1
                if is_tail:
                    stats["truncated_tail_lines"] += 1
                rej = _make_rejection(reason, source=source, line=lineno, detail=str(exc))
                rejections.append(rej)
                if fail_on_corrupt:
                    raise ConversionError(f"{source}:{lineno}: {reason}: {exc}")
                continue

            parsed, reason, detail = parse_record_line(obj)
            if reason is not None or parsed is None:
                stats["lines_corrupt"] += 1
                rej = _make_rejection(
                    reason or REASON_LINE_SHAPE, source=source, line=lineno, detail=detail
                )
                rejections.append(rej)
                if fail_on_corrupt:
                    raise ConversionError(f"{source}:{lineno}: {reason}: {detail}")
                continue

            parsed["_source"] = source
            parsed["_line"] = lineno
            lines_out.append(parsed)
            stats["lines_parsed"] += 1

    return lines_out, rejections, stats


def _ordered_unique_strings(values: list[Any] | None) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for val in values or []:
        if not isinstance(val, str):
            continue
        item = val.strip()
        if not item or item in seen:
            continue
        seen.add(item)
        out.append(item)
    return out


def _merge_episode(existing: dict[str, Any], incoming: dict[str, Any]) -> dict[str, Any]:
    merged = dict(existing)
    for field in ("parent_id", "root_id"):
        if not merged.get(field) and incoming.get(field):
            merged[field] = incoming[field]
    merged["ancestors"] = _ordered_unique_strings(
        list(existing.get("ancestors") or []) + list(incoming.get("ancestors") or [])
    )
    merged["sessions"] = _ordered_unique_strings(
        list(existing.get("sessions") or []) + list(incoming.get("sessions") or [])
    )
    seen_deps: set[tuple[str, str, str, str]] = set()
    deps_out: list[dict[str, Any]] = []
    for dep in list(existing.get("depends_on") or []) + list(incoming.get("depends_on") or []):
        key = (
            str(dep.get("episode_id") or ""),
            str(dep.get("depends_on") or ""),
            str(dep.get("kind") or ""),
            str(dep.get("lineage") or "unknown"),
        )
        if key in seen_deps:
            continue
        seen_deps.add(key)
        deps_out.append(dict(dep))
    merged["depends_on"] = deps_out
    if incoming.get("lineage") == "known":
        merged["lineage"] = "known"
    return merged


def _merge_decision(existing: dict[str, Any], incoming: dict[str, Any]) -> dict[str, Any]:
    # Prefer the record carrying fuller request context (messages/tools/sampling).
    merged = dict(existing)
    if not merged.get("messages") and incoming.get("messages"):
        merged["messages"] = incoming["messages"]
    if not merged.get("tools") and incoming.get("tools"):
        merged["tools"] = incoming["tools"]
    if not merged.get("sampling") and incoming.get("sampling"):
        merged["sampling"] = incoming["sampling"]
    for field in ("invocation_id", "episode_id", "agent_id", "session_id", "model",
                  "model_version", "prompt_version"):
        if not merged.get(field) and incoming.get(field):
            merged[field] = incoming[field]
    merged["input_events"] = _ordered_unique_strings(
        list(existing.get("input_events") or []) + list(incoming.get("input_events") or [])
    )
    if not merged.get("model_view") and incoming.get("model_view"):
        merged["model_view"] = incoming["model_view"]
    return merged


def correlate_stream(lines: list[dict[str, Any]]) -> dict[str, Any]:
    """Index episodes, decisions, attempts, and observations regardless of line order."""
    episodes: dict[str, dict[str, Any]] = {}
    decisions: dict[str, dict[str, Any]] = {}
    attempts: list[dict[str, Any]] = []
    observations_by_decision: dict[str, list[dict[str, Any]]] = {}
    duplicate_decisions = 0

    for entry in lines:
        kind = entry["kind"]
        payload = entry["payload"]
        source = entry.get("_source", "")
        lineno = entry.get("_line")

        if kind == KIND_EPISODE:
            ep_id = str(payload.get("episode_id") or "").strip()
            if not ep_id:
                continue
            if ep_id in episodes:
                episodes[ep_id] = _merge_episode(episodes[ep_id], payload)
            else:
                episodes[ep_id] = dict(payload)
        elif kind == KIND_DECISION:
            dec_id = str(payload.get("decision_id") or "").strip()
            if not dec_id:
                continue
            if dec_id in decisions:
                duplicate_decisions += 1
                decisions[dec_id] = _merge_decision(decisions[dec_id], payload)
            else:
                decisions[dec_id] = dict(payload)
        elif kind == KIND_ATTEMPT:
            rec = dict(payload)
            rec["_source"] = source
            rec["_line"] = lineno
            attempts.append(rec)
        elif kind == KIND_OBSERVATION:
            dec_id = str(payload.get("decision_id") or "").strip()
            if not dec_id:
                continue
            observations_by_decision.setdefault(dec_id, []).append(dict(payload))

    for dec_id, obs_list in observations_by_decision.items():
        obs_list.sort(
            key=lambda o: (
                int(o.get("tool_order") or 0),
                int(o.get("seq") or 0),
                str(o.get("event_id") or ""),
                str(o.get("call_id") or ""),
            )
        )

    return {
        "episodes": episodes,
        "decisions": decisions,
        "attempts": attempts,
        "observations_by_decision": observations_by_decision,
        "duplicate_decisions": duplicate_decisions,
    }


class _UnionFind:
    def __init__(self) -> None:
        self._parent: dict[str, str] = {}

    def add(self, node: str) -> None:
        if node not in self._parent:
            self._parent[node] = node

    def find(self, node: str) -> str:
        self.add(node)
        root = node
        while self._parent[root] != root:
            root = self._parent[root]
        while self._parent[node] != root:
            nxt = self._parent[node]
            self._parent[node] = root
            node = nxt
        return root

    def union(self, a: str, b: str) -> None:
        ra, rb = self.find(a), self.find(b)
        if ra == rb:
            return
        if ra < rb:
            self._parent[rb] = ra
        else:
            self._parent[ra] = rb

    def components(self) -> dict[str, list[str]]:
        groups: dict[str, list[str]] = {}
        for node in sorted(self._parent):
            root = self.find(node)
            groups.setdefault(root, []).append(node)
        return groups


def _ep_node(ep_id: str) -> str:
    return f"ep:{ep_id}"


def _sess_node(session_id: str) -> str:
    return f"sess:{session_id}"


def _attempt_primary_node(
    episode_id: str,
    session_id: str,
    decision_id: str,
    attempt_id: str,
) -> str:
    if episode_id:
        return _ep_node(episode_id)
    if session_id:
        return _sess_node(session_id)
    if decision_id:
        return f"dec:{decision_id}"
    return f"att:{attempt_id}"


def build_episode_groups(
    correlated: dict[str, Any],
    enriched_attempts: list[dict[str, Any]],
) -> tuple[dict[str, str], dict[str, str]]:
    """Build deterministic connected components for leakage-free train/val splitting.

    Unions over ``episode_id``, ``parent_id``, ``root_id``, ``ancestors``,
    ``depends_on`` (including ``unknown`` lineage), and ``session_id`` (from
    episodes, decisions, attempts, and observations attached to decisions).

    Returns ``(node_to_group_id, node_to_root_id)``.
    """
    uf = _UnionFind()
    episodes: dict[str, dict[str, Any]] = correlated["episodes"]
    observations_by_decision: dict[str, list[dict[str, Any]]] = correlated[
        "observations_by_decision"
    ]
    explicit_roots: dict[str, str] = {}

    for ep_id, ep in episodes.items():
        node = _ep_node(ep_id)
        uf.add(node)
        parent_id = str(ep.get("parent_id") or "").strip()
        if parent_id:
            uf.union(node, _ep_node(parent_id))
        root_id = str(ep.get("root_id") or "").strip()
        if root_id:
            uf.union(node, _ep_node(root_id))
            explicit_roots[ep_id] = root_id
        for anc in ep.get("ancestors") or []:
            anc_id = str(anc or "").strip()
            if anc_id:
                uf.union(node, _ep_node(anc_id))
        for dep in ep.get("depends_on") or []:
            src = str(dep.get("episode_id") or "").strip()
            dst = str(dep.get("depends_on") or "").strip()
            if src:
                uf.union(node, _ep_node(src))
            if dst:
                uf.union(node, _ep_node(dst))
        for sid in ep.get("sessions") or []:
            sess_id = str(sid or "").strip()
            if sess_id:
                uf.union(node, _sess_node(sess_id))

    for item in enriched_attempts:
        ep_id = item["episode_id"]
        sess_id = item["session_id"]
        dec_id = item["decision_id"]
        att_id = item["attempt_id"]
        primary = _attempt_primary_node(ep_id, sess_id, dec_id, att_id)
        uf.add(primary)
        if ep_id and sess_id:
            uf.union(primary, _sess_node(sess_id))
        for obs in observations_by_decision.get(dec_id, []):
            obs_sess = str(obs.get("session_id") or "").strip()
            if obs_sess:
                uf.union(primary, _sess_node(obs_sess))

    node_to_group: dict[str, str] = {}
    node_to_root: dict[str, str] = {}
    for members in uf.components().values():
        ep_members = [m for m in members if m.startswith("ep:")]
        group_id = ep_members[0] if ep_members else members[0]
        comp_roots = sorted({
            explicit_roots[m[3:]]
            for m in ep_members
            if m[3:] in explicit_roots and explicit_roots[m[3:]]
        })
        root_id = comp_roots[0] if comp_roots else ""
        for member in members:
            node_to_group[member] = group_id
            node_to_root[member] = root_id

    return node_to_group, node_to_root


def assign_split(group_id: str, train_ratio: float, split_seed: int) -> str:
    """Deterministically assign one connected group to ``train`` or ``val``."""
    ratio = float(train_ratio)
    if ratio < 0.0 or ratio > 1.0:
        raise ConversionError(f"train_ratio must be within [0.0, 1.0], got {train_ratio}")
    if ratio == 0.0:
        return "val"
    if ratio == 1.0:
        return "train"
    digest = hashlib.sha256(f"{split_seed}\x1f{group_id}".encode("utf-8")).hexdigest()
    bucket = int(digest[:8], 16) / float(0x100000000)
    return "train" if bucket < ratio else "val"


def _message_text(content: Any) -> str | None:
    if content is None:
        return ""
    if isinstance(content, str):
        return content
    return None


def _call_arguments(raw: Any) -> str:
    if raw is None:
        return ""
    if isinstance(raw, str):
        return raw
    if isinstance(raw, (dict, list)):
        return json.dumps(raw, ensure_ascii=False, sort_keys=True)
    return str(raw)


def _tool_result_id(msg: dict[str, Any]) -> str:
    for key in ("tool_call_id", "tool_id", "id"):
        val = msg.get(key)
        if val:
            return str(val).strip()
    return ""


def normalize_tools(raw_tools: Any) -> list[dict[str, Any]]:
    """Convert rl.ToolSummary declarations into OpenAI/HF function tool definitions."""
    out: list[dict[str, Any]] = []
    seen: set[str] = set()
    for tool in raw_tools or []:
        if not isinstance(tool, dict):
            continue
        if tool.get("type") == "function" and isinstance(tool.get("function"), dict):
            fn = tool["function"]
            name = str(fn.get("name") or "").strip()
            desc = str(fn.get("description") or "")
            params = fn.get("parameters")
        else:
            name = str(tool.get("name") or "").strip()
            desc = str(tool.get("description") or "")
            params = tool.get("input_schema")
        if not name or name in seen:
            continue
        seen.add(name)
        if not isinstance(params, dict):
            params = {"type": "object"}
        out.append({
            "type": "function",
            "function": {
                "name": name,
                "description": desc,
                "parameters": params,
            },
        })
    return out


def _normalize_tool_call(call: dict[str, Any]) -> dict[str, Any]:
    fn = call.get("function") or {}
    norm: dict[str, Any] = {
        "id": str(call.get("id") or "").strip(),
        "type": str(call.get("type") or "function"),
        "function": {
            "name": str(fn.get("name") or "").strip(),
            "arguments": _call_arguments(fn.get("arguments")),
        },
    }
    return norm


def normalize_messages(raw_messages: Any) -> tuple[list[dict[str, Any]] | None, str | None]:
    """Normalize model.Message entries to chat-template format without altering text."""
    if not raw_messages:
        return [], None
    if not isinstance(raw_messages, list):
        return None, REASON_LINE_SHAPE
    out: list[dict[str, Any]] = []
    for raw in raw_messages:
        if not isinstance(raw, dict):
            return None, REASON_LINE_SHAPE
        role = raw.get("role")
        if role not in VALID_SDK_ROLES:
            return None, REASON_UNKNOWN_ROLE
        if raw.get("content_parts"):
            return None, REASON_MULTIMODAL
        text = _message_text(raw.get("content"))
        if text is None:
            return None, REASON_MULTIMODAL

        msg: dict[str, Any] = {"role": role, "content": text}
        if role == "tool":
            call_id = _tool_result_id(raw)
            if call_id:
                msg["tool_call_id"] = call_id
            tool_name = str(raw.get("tool_name") or raw.get("name") or "").strip()
            if tool_name:
                msg["name"] = tool_name
        elif role == "assistant":
            calls = raw.get("tool_calls") or []
            if calls:
                if not isinstance(calls, list) or not all(isinstance(c, dict) for c in calls):
                    return None, REASON_LINE_SHAPE
                msg["tool_calls"] = [_normalize_tool_call(c) for c in calls]
            if raw.get("reasoning_content"):
                msg["reasoning_content"] = str(raw["reasoning_content"])
        out.append(msg)
    return out, None


def _validate_history(messages: list[dict[str, Any]], declared_names: set[str]) -> str | None:
    pending: list[str] = []
    seen_ids: set[str] = set()
    for msg in messages:
        role = msg.get("role")
        if role not in VALID_SDK_ROLES:
            return REASON_UNKNOWN_ROLE
        if role == "assistant":
            for call in msg.get("tool_calls") or []:
                fn = call.get("function") or {}
                if str(fn.get("name") or "") not in declared_names:
                    return REASON_UNBOUND_CALL
                call_id = str(call.get("id") or "")
                if not call_id:
                    return REASON_BROKEN_PAIRING
                if call_id in seen_ids:
                    return REASON_AMBIGUOUS_TOOL_CALL_ID
                seen_ids.add(call_id)
                pending.append(call_id)
            continue
        if role == "tool":
            call_id = str(msg.get("tool_call_id") or "")
            if not call_id:
                return REASON_BROKEN_PAIRING
            if call_id not in pending:
                return REASON_ORPHAN_RESULT
            pending.remove(call_id)
            continue
        if pending:
            return REASON_BROKEN_PAIRING
    if pending:
        return REASON_BROKEN_PAIRING
    return None


def _extract_target_message(response: Any) -> tuple[dict[str, Any] | None, str | None]:
    if not isinstance(response, dict):
        return None, REASON_NO_CHOICE
    if response.get("is_partial") is True:
        return None, REASON_RESPONSE_PARTIAL
    choices = response.get("choices") or []
    if not isinstance(choices, list) or not choices:
        return None, REASON_NO_CHOICE
    chosen = next(
        (c for c in choices if isinstance(c, dict) and c.get("index") == 0),
        choices[0],
    )
    if not isinstance(chosen, dict):
        return None, REASON_NO_CHOICE
    finish_reason = chosen.get("finish_reason")
    if finish_reason is not None and str(finish_reason).strip():
        if str(finish_reason).strip() not in TERMINAL_FINISH_REASONS:
            return None, REASON_NONTERMINAL_FINISH_REASON
    raw_msg = chosen.get("message")
    if not isinstance(raw_msg, dict):
        return None, REASON_NO_CHOICE
    role = raw_msg.get("role")
    if role not in (None, "", "assistant"):
        return None, REASON_BAD_CHOICE_ROLE
    if raw_msg.get("content_parts"):
        return None, REASON_MULTIMODAL
    text = _message_text(raw_msg.get("content"))
    if text is None:
        return None, REASON_MULTIMODAL
    msg: dict[str, Any] = {"role": "assistant", "content": text}
    raw_calls = raw_msg.get("tool_calls") or []
    if raw_calls:
        if not isinstance(raw_calls, list) or not all(isinstance(c, dict) for c in raw_calls):
            return None, REASON_LINE_SHAPE
        msg["tool_calls"] = [_normalize_tool_call(c) for c in raw_calls]
    if raw_msg.get("reasoning_content"):
        msg["reasoning_content"] = str(raw_msg["reasoning_content"])
    return msg, None


def _validate_target(target: dict[str, Any], declared_names: set[str]) -> str | None:
    text = (target.get("content") or "").strip()
    calls = target.get("tool_calls") or []
    if not text and not calls:
        return REASON_EMPTY_TARGET
    for call in calls:
        fn = call.get("function") or {}
        if str(fn.get("name") or "") not in declared_names:
            return REASON_UNBOUND_CALL
        if not str(call.get("id") or ""):
            return REASON_BROKEN_PAIRING
        args = _call_arguments(fn.get("arguments"))
        if args.strip():
            try:
                parsed = json.loads(args)
            except json.JSONDecodeError:
                return REASON_INVALID_ARGS_JSON
            if not isinstance(parsed, (dict, list)):
                return REASON_INVALID_ARGS_JSON
    return None


def _target_loss_mask(messages: list[dict[str, Any]], assistant_masks: list[int]) -> list[int]:
    """Keep loss_mask=1 only on the trailing assistant span (the predicted action)."""
    loss_mask = [0] * len(assistant_masks)
    if not any(m.get("role") == "assistant" for m in messages):
        return loss_mask
    idx = len(assistant_masks) - 1
    while idx >= 0 and assistant_masks[idx] == 0:
        idx -= 1
    if idx < 0:
        return loss_mask
    end = idx + 1
    start = idx
    while start - 1 >= 0 and assistant_masks[start - 1] == 1:
        start -= 1
    for i in range(start, end):
        loss_mask[i] = 1
    return loss_mask


class TemplateEncoder:
    """Encode one full conversation in a single chat-template call and derive loss_mask."""

    def __init__(self, tokenizer: Any) -> None:
        self.tokenizer = tokenizer

    def encode(self, messages: list[dict[str, Any]], tools: list[dict[str, Any]]) -> dict[str, Any]:
        try:
            out = self.tokenizer.apply_chat_template(
                messages,
                tools=tools or None,
                tokenize=True,
                return_assistant_tokens_mask=True,
                return_dict=True,
                add_generation_prompt=False,
            )
        except TypeError as exc:
            raise _MaskUnsupported(REASON_MASK_UNSUPPORTED) from exc
        if not isinstance(out, dict):
            raise _MaskUnsupported(REASON_MASK_UNSUPPORTED)
        input_ids = out.get("input_ids")
        assistant_masks = out.get("assistant_tokens_mask")
        if assistant_masks is None:
            assistant_masks = out.get("assistant_masks")
        if input_ids is None or assistant_masks is None:
            raise _MaskUnsupported(REASON_MASK_UNSUPPORTED)
        input_ids = list(input_ids)
        assistant_masks = list(assistant_masks)
        if not input_ids or len(input_ids) != len(assistant_masks):
            raise _MaskUnsupported(REASON_MASK_UNSUPPORTED)
        loss_mask = _target_loss_mask(messages, assistant_masks)
        if not any(loss_mask):
            raise _MaskUnsupported(REASON_TARGET_MASK_EMPTY)
        labels = [iid if m == 1 else LOSS_IGNORE_INDEX for iid, m in zip(input_ids, loss_mask)]
        return {
            "input_ids": input_ids,
            "attention_mask": [1] * len(input_ids),
            "loss_mask": loss_mask,
            "labels": labels,
        }


def _observation_summary(obs: dict[str, Any]) -> dict[str, Any]:
    return {
        "event_id": str(obs.get("event_id") or ""),
        "seq": int(obs.get("seq") or 0),
        "type": str(obs.get("type") or ""),
        "tool_order": int(obs.get("tool_order") or 0),
        "call_id": str(obs.get("call_id") or ""),
        "tool_name": str(obs.get("tool_name") or ""),
        "payload_sha256": str(obs.get("payload_sha256") or ""),
    }


def _has_error(attempt: dict[str, Any]) -> tuple[bool, str]:
    err = str(attempt.get("error") or "").strip()
    if err:
        return True, err
    resp = attempt.get("response")
    if isinstance(resp, dict) and resp.get("error"):
        return True, str(resp["error"])
    return False, ""


def _tokenizer_meta(tokenizer: Any) -> tuple[str, str]:
    template = getattr(tokenizer, "chat_template", None)
    if template is None:
        template_hash = "unknown"
    elif isinstance(template, (dict, list)):
        template_hash = _sha256_text(json.dumps(template, sort_keys=True, ensure_ascii=False))
    else:
        template_hash = _sha256_text(str(template))
    explicit = getattr(tokenizer, "version", None)
    version = str(explicit) if explicit else f"injected:{type(tokenizer).__name__}"
    return version, template_hash


def convert_records(
    lines: list[dict[str, Any]],
    *,
    mode: str = "sft",
    tokenizer: Any = None,
    train_ratio: float = 0.9,
    split_seed: int = 0,
    require_tools: bool = False,
    load_rejections: list[dict[str, Any]] | None = None,
    load_stats: dict[str, int] | None = None,
) -> dict[str, Any]:
    """Correlate, clean, group, split, and convert tagent.record.v1 stream lines."""
    if mode not in ("sft", "rl"):
        raise ConversionError(f"unsupported mode {mode!r}; expected 'sft' or 'rl'")
    if train_ratio < 0.0 or train_ratio > 1.0:
        raise ConversionError(f"train_ratio must be within [0.0, 1.0], got {train_ratio}")

    correlated = correlate_stream(lines)
    decisions: dict[str, dict[str, Any]] = correlated["decisions"]
    observations_by_decision: dict[str, list[dict[str, Any]]] = correlated[
        "observations_by_decision"
    ]

    rejections: list[dict[str, Any]] = list(load_rejections or [])
    stats: dict[str, Any] = dict(load_stats or {})
    stats.update({
        "episodes_seen": len(correlated["episodes"]),
        "decisions_seen": len(decisions),
        "duplicate_decisions": correlated["duplicate_decisions"],
        "attempts_seen": len(correlated["attempts"]),
        "observations_seen": sum(len(v) for v in observations_by_decision.values()),
        "accepted": 0,
        "rejected_attempts": 0,
        "orphan_observations": 0,
        "rejected_by_reason": {},
    })

    seen_attempt_ids: set[str] = set()
    attempted_decision_ids: set[str] = set()
    enriched: list[dict[str, Any]] = []

    for att in correlated["attempts"]:
        source = att.get("_source", "")
        lineno = att.get("_line")
        att_id = str(att.get("attempt_id") or "").strip()
        dec_id = str(att.get("decision_id") or "").strip()
        ep_id_raw = str(att.get("episode_id") or "").strip()

        if not att_id:
            rejections.append(_make_rejection(
                REASON_MISSING_ATTEMPT_ID, source=source, line=lineno,
                decision_id=dec_id, episode_id=ep_id_raw,
            ))
            stats["rejected_attempts"] += 1
            continue
        if not dec_id:
            rejections.append(_make_rejection(
                REASON_MISSING_DECISION_ID, source=source, line=lineno,
                attempt_id=att_id, episode_id=ep_id_raw,
            ))
            stats["rejected_attempts"] += 1
            continue
        if att_id in seen_attempt_ids:
            rejections.append(_make_rejection(
                REASON_DUPLICATE_ATTEMPT_ID, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id_raw,
            ))
            stats["rejected_attempts"] += 1
            continue
        seen_attempt_ids.add(att_id)
        attempted_decision_ids.add(dec_id)

        dec = decisions.get(dec_id) or {}
        ep_id = ep_id_raw or str(dec.get("episode_id") or "").strip()
        sess_id = str(att.get("session_id") or dec.get("session_id") or "").strip()

        has_err, err_detail = _has_error(att)
        if has_err:
            rejections.append(_make_rejection(
                REASON_ATTEMPT_ERROR, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id, detail=err_detail,
            ))
            stats["rejected_attempts"] += 1
            continue

        terminal = normalize_terminal(att.get("terminal"))
        if terminal != TERMINAL_COMPLETED:
            rejections.append(_make_rejection(
                REASON_ATTEMPT_NOT_COMPLETED, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
                detail=f"terminal={att.get('terminal')!r}",
            ))
            stats["rejected_attempts"] += 1
            continue

        raw_messages = att.get("messages") if att.get("messages") else dec.get("messages")
        if not raw_messages:
            rejections.append(_make_rejection(
                REASON_MISSING_MESSAGES, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
            ))
            stats["rejected_attempts"] += 1
            continue

        history, msg_err = normalize_messages(raw_messages)
        if msg_err is not None or history is None:
            rejections.append(_make_rejection(
                msg_err or REASON_LINE_SHAPE, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
            ))
            stats["rejected_attempts"] += 1
            continue

        raw_tools = att.get("tools") if att.get("tools") else dec.get("tools")
        tools = normalize_tools(raw_tools)
        if require_tools and not tools:
            rejections.append(_make_rejection(
                REASON_MISSING_TOOLS, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
            ))
            stats["rejected_attempts"] += 1
            continue
        declared_names = {t["function"]["name"] for t in tools}

        hist_err = _validate_history(history, declared_names)
        if hist_err is not None:
            rejections.append(_make_rejection(
                hist_err, source=source, line=lineno,
                attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
            ))
            stats["rejected_attempts"] += 1
            continue

        target: dict[str, Any] | None = None
        if mode == "sft":
            target, target_err = _extract_target_message(att.get("response"))
            if target_err is not None or target is None:
                rejections.append(_make_rejection(
                    target_err or REASON_NO_CHOICE, source=source, line=lineno,
                    attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
                ))
                stats["rejected_attempts"] += 1
                continue
            val_err = _validate_target(target, declared_names)
            if val_err is not None:
                rejections.append(_make_rejection(
                    val_err, source=source, line=lineno,
                    attempt_id=att_id, decision_id=dec_id, episode_id=ep_id,
                ))
                stats["rejected_attempts"] += 1
                continue

        model_view = dec.get("model_view") if isinstance(dec.get("model_view"), dict) else {}
        resp = att.get("response") if isinstance(att.get("response"), dict) else {}
        input_events = _ordered_unique_strings(
            att.get("input_events") if att.get("input_events") else dec.get("input_events")
        )
        enriched.append({
            "source": source,
            "line": lineno,
            "attempt_id": att_id,
            "decision_id": dec_id,
            "invocation_id": str(att.get("invocation_id") or dec.get("invocation_id") or ""),
            "episode_id": ep_id,
            "agent_id": str(att.get("agent_id") or dec.get("agent_id") or ""),
            "session_id": sess_id,
            "input_events": input_events,
            "model": str(att.get("model") or dec.get("model") or model_view.get("model") or ""),
            "model_version": str(
                att.get("model_version")
                or dec.get("model_version")
                or model_view.get("model_version")
                or resp.get("model")
                or ""
            ),
            "prompt_version": str(
                att.get("prompt_version")
                or dec.get("prompt_version")
                or model_view.get("prompt_version")
                or ""
            ),
            "sampling": att.get("sampling") if att.get("sampling") is not None else dec.get("sampling"),
            "logprobs": str(att.get("logprobs") or "unknown"),
            "logprobs_source": str(att.get("logprobs_source") or ""),
            "usage": att.get("usage") if isinstance(att.get("usage"), dict) else {},
            "latency_ms": int(att.get("latency_ms") or 0),
            "terminal": terminal,
            "history": history,
            "target": target,
            "tools": tools,
            "observations": [
                _observation_summary(o) for o in observations_by_decision.get(dec_id, [])
            ],
        })

    stats["orphan_observations"] = sum(
        len(obs_list)
        for dec_id, obs_list in observations_by_decision.items()
        if dec_id not in attempted_decision_ids
    )

    node_to_group, node_to_root = build_episode_groups(correlated, enriched)
    encoder = TemplateEncoder(tokenizer) if (mode == "sft" and tokenizer is not None) else None
    tok_version, tok_hash = _tokenizer_meta(tokenizer) if encoder is not None else ("", "")

    samples: list[dict[str, Any]] = []
    groups_map: dict[str, set[str]] = {}
    for item in enriched:
        primary = _attempt_primary_node(
            item["episode_id"], item["session_id"], item["decision_id"], item["attempt_id"]
        )
        group_id = node_to_group[primary]
        root_id = node_to_root[primary]
        split = assign_split(group_id, train_ratio, split_seed)

        common: dict[str, Any] = {
            "schema": SCHEMA_CURRENT,
            "attempt_id": item["attempt_id"],
            "decision_id": item["decision_id"],
            "invocation_id": item["invocation_id"],
            "episode_id": item["episode_id"],
            "root_id": root_id,
            "group_id": group_id,
            "split": split,
            "agent_id": item["agent_id"],
            "session_id": item["session_id"],
            "input_events": item["input_events"],
            "model": item["model"],
            "model_version": item["model_version"],
            "prompt_version": item["prompt_version"],
            "tools": item["tools"],
            "sampling": item["sampling"],
            "terminal": item["terminal"],
            "logprobs": item["logprobs"],
            "logprobs_source": item["logprobs_source"],
            "usage": item["usage"],
            "latency_ms": item["latency_ms"],
            "observation_count": len(item["observations"]),
            "observations": item["observations"],
        }

        if mode == "sft":
            full_messages = item["history"] + [item["target"]]
            common["messages"] = full_messages
            if encoder is not None:
                try:
                    encoded = encoder.encode(full_messages, item["tools"])
                except _MaskUnsupported as exc:
                    rejections.append(_make_rejection(
                        exc.reason, source=item["source"], line=item["line"],
                        attempt_id=item["attempt_id"], decision_id=item["decision_id"],
                        episode_id=item["episode_id"],
                    ))
                    stats["rejected_attempts"] += 1
                    continue
                common["encoding"] = "tokenized"
                common["tokenizer_version"] = tok_version
                common["template_hash"] = tok_hash
                common.update(encoded)
            else:
                common["encoding"] = "messages_only"
        else:
            common["messages"] = item["history"]

        samples.append(common)
        stats["accepted"] += 1
        member_label = (
            item["episode_id"]
            or (f"session:{item['session_id']}" if item["session_id"] else item["attempt_id"])
        )
        groups_map.setdefault(group_id, set()).add(member_label)

    by_reason: dict[str, int] = {}
    for rej in rejections:
        reason = rej["reason"]
        by_reason[reason] = by_reason.get(reason, 0) + 1
    stats["rejected_by_reason"] = dict(sorted(by_reason.items()))

    return {
        "samples": samples,
        "rejections": rejections,
        "groups": {gid: sorted(members) for gid, members in sorted(groups_map.items())},
        "stats": stats,
    }


def split_samples(samples: list[dict[str, Any]]) -> dict[str, list[dict[str, Any]]]:
    out: dict[str, list[dict[str, Any]]] = {"train": [], "val": []}
    for sample in samples:
        out.setdefault(sample.get("split", "train"), []).append(sample)
    return out


def build_tokenizer(tokenizer_id: str) -> Any:
    """Load a local tokenizer without network downloads or remote code execution."""
    try:
        from transformers import AutoTokenizer
    except ImportError as exc:
        raise ConversionError(
            "tokenized SFT requires transformers.AutoTokenizer; omit --tokenizer for messages-only output"
        ) from exc
    try:
        return AutoTokenizer.from_pretrained(
            tokenizer_id, local_files_only=True, trust_remote_code=False
        )
    except TypeError:
        return AutoTokenizer.from_pretrained(tokenizer_id)


def build_hf_dataset(samples: list[dict[str, Any]]) -> Any:
    try:
        from datasets import Dataset
    except ImportError as exc:
        raise ConversionError(f"--format hf requires the datasets package: {exc}") from exc
    return Dataset.from_list(samples)


def check_output_dir(output_path: str) -> None:
    path = Path(output_path)
    if not path.exists():
        return
    if not path.is_dir():
        raise ConversionError(f"output path is a file, refusing to overwrite: {output_path}")
    if any(path.iterdir()):
        raise ConversionError(f"output directory is not empty, refusing to overwrite: {output_path}")


def write_outputs(
    result: dict[str, Any],
    output_path: str,
    *,
    mode: str,
    fmt: str,
    options: dict[str, Any],
) -> dict[str, Any]:
    path = Path(output_path)
    path.mkdir(parents=True, exist_ok=True)
    splits = split_samples(result["samples"])

    if fmt == "jsonl":
        for split_name, items in splits.items():
            target = path / f"{mode}_{split_name}.jsonl"
            with open(target, "w", encoding="utf-8") as fh:
                for sample in items:
                    fh.write(json.dumps(sample, ensure_ascii=False) + "\n")
    elif fmt == "hf":
        parts = {k: build_hf_dataset(v) for k, v in splits.items() if v}
        if len(parts) == 1:
            next(iter(parts.values())).save_to_disk(str(path))
        elif len(parts) > 1:
            try:
                from datasets import DatasetDict
                DatasetDict(parts).save_to_disk(str(path))
            except ImportError:
                for split_name, ds in parts.items():
                    ds.save_to_disk(str(path / split_name))
    else:
        raise ConversionError(f"unsupported output format {fmt!r}")

    with open(path / "rejected.jsonl", "w", encoding="utf-8") as fh:
        for rej in result["rejections"]:
            fh.write(json.dumps(rej, ensure_ascii=False) + "\n")

    summary = {
        "schema": SCHEMA_CURRENT,
        "mode": mode,
        "format": fmt,
        "tokenizer_id": options.get("tokenizer_id"),
        "train_ratio": options.get("train_ratio"),
        "split_seed": options.get("split_seed"),
        "require_tools": bool(options.get("require_tools", False)),
        "fail_on_corrupt": bool(options.get("fail_on_corrupt", False)),
        "stats": result["stats"],
        "split_counts": {k: len(v) for k, v in splits.items()},
        "groups": result["groups"],
        "rejections": len(result["rejections"]),
    }
    with open(path / "conversion_manifest.json", "w", encoding="utf-8") as fh:
        json.dump(summary, fh, ensure_ascii=False, sort_keys=True, indent=2)
        fh.write("\n")
    return summary


def run_conversion(args: argparse.Namespace, tokenizer: Any = None) -> int:
    check_output_dir(args.output)
    if args.train_ratio < 0.0 or args.train_ratio > 1.0:
        raise ConversionError(f"train_ratio must be within [0.0, 1.0], got {args.train_ratio}")
    lines, load_rejections, load_stats = load_record_stream(
        args.input, fail_on_corrupt=args.fail_on_corrupt
    )
    if args.mode == "sft" and tokenizer is None and args.tokenizer:
        tokenizer = build_tokenizer(args.tokenizer)
    result = convert_records(
        lines,
        mode=args.mode,
        tokenizer=tokenizer,
        train_ratio=args.train_ratio,
        split_seed=args.split_seed,
        require_tools=args.require_tools,
        load_rejections=load_rejections,
        load_stats=load_stats,
    )
    write_outputs(
        result,
        args.output,
        mode=args.mode,
        fmt=args.format,
        options={
            "tokenizer_id": args.tokenizer,
            "train_ratio": args.train_ratio,
            "split_seed": args.split_seed,
            "require_tools": args.require_tools,
            "fail_on_corrupt": args.fail_on_corrupt,
        },
    )
    if not result["samples"]:
        print("Error: no valid samples produced from input stream", file=sys.stderr)
        return 1
    return 0


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Convert tagent.record.v1 thin JSONL streams to SFT or RL datasets"
    )
    parser.add_argument(
        "--input", required=True, help="Single .jsonl stream file (e.g. attempts.jsonl) or directory"
    )
    parser.add_argument(
        "--output", required=True, help="Empty or non-existent output directory"
    )
    parser.add_argument(
        "--mode", choices=["sft", "rl"], required=True, help="Dataset conversion mode"
    )
    parser.add_argument(
        "--tokenizer",
        default=None,
        help="Optional local HuggingFace tokenizer path for tokenized SFT output",
    )
    parser.add_argument(
        "--format",
        choices=["jsonl", "hf"],
        default="jsonl",
        help="Output format ('hf' requires the datasets package)",
    )
    parser.add_argument(
        "--train-ratio",
        dest="train_ratio",
        type=float,
        default=0.9,
        help="Fraction of connected episode groups assigned to train (remainder goes to val)",
    )
    parser.add_argument(
        "--split-seed",
        dest="split_seed",
        type=int,
        default=0,
        help="Seed for deterministic connected-group train/val splitting",
    )
    parser.add_argument(
        "--require-tools",
        dest="require_tools",
        action="store_true",
        help="Reject attempts that declare no tools",
    )
    parser.add_argument(
        "--fail-on-corrupt",
        dest="fail_on_corrupt",
        action="store_true",
        help="Fail immediately on truncated tail JSON, corrupt JSON, or invalid schema lines",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    try:
        return run_conversion(args)
    except ConversionError as exc:
        print(f"Error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
