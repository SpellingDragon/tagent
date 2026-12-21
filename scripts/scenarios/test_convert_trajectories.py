#!/usr/bin/env python3
"""Unit tests for the offline tagent.record.v1 RL trajectory converter.

Runs without network access or transformers by using a deterministic in-memory
FakeTokenizer fixture. Compatible with:
  - PYTHONPATH=<repo>/scripts/scenarios python3 -m unittest <repo>/scripts/scenarios/test_convert_trajectories.py
  - python3 -m unittest scripts/scenarios/test_convert_trajectories.py
  - python3 -m unittest discover -s scripts/scenarios -p 'test_convert_trajectories.py'
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

_SCENARIOS_DIR = os.path.dirname(os.path.abspath(__file__))
if _SCENARIOS_DIR not in sys.path:
    sys.path.insert(0, _SCENARIOS_DIR)

import convert_trajectories as ct


LOOKUP_TOOL = {
    "name": "lookup",
    "description": "lookup fact",
    "input_schema": {
        "type": "object",
        "properties": {"query": {"type": "string"}},
        "required": ["query"],
    },
}


class FakeTokenizer:
    """Deterministic tool-aware tokenizer fixture implementing apply_chat_template."""

    def __init__(self, mode: str = "ok") -> None:
        self.mode = mode
        self.version = "fake-v1"
        self.chat_template = "fake-chatml-tool-template"
        self.eos_token_id = 0
        self.encode_calls = 0
        self.seen_messages: list[list[dict]] = []
        self.seen_tools: list = []

    @staticmethod
    def _ids(text: str) -> list[int]:
        return [(idx * 17 + ord(ch)) % 65521 + 1 for idx, ch in enumerate(text)]

    def apply_chat_template(
        self,
        messages,
        tools=None,
        tokenize: bool = True,
        return_assistant_tokens_mask: bool = False,
        return_dict: bool = False,
        add_generation_prompt: bool = False,
    ):
        self.encode_calls += 1
        self.seen_messages.append([dict(m) for m in messages])
        self.seen_tools.append(tools)
        if self.mode == "no_kwarg" and return_assistant_tokens_mask:
            raise TypeError("return_assistant_tokens_mask not supported")

        ids: list[int] = []
        masks: list[int] = []
        for msg in messages:
            role = msg.get("role", "user")
            header = self._ids(f"<|{role}|>")
            ids.extend(header)
            masks.extend([0] * len(header))

            if role == "assistant":
                parts: list[str] = []
                if msg.get("content"):
                    parts.append(str(msg["content"]))
                for call in msg.get("tool_calls") or []:
                    fn = call.get("function") or {}
                    parts.append(f"call:{call.get('id')}:{fn.get('name')}({fn.get('arguments')})")
                body = self._ids(" ".join(parts) or "<empty>")
                ids.extend(body)
                masks.extend([0 if self.mode == "zero_mask" else 1] * len(body))
            elif role == "tool":
                body = self._ids(f"{msg.get('tool_call_id', '')}={msg.get('content', '')}")
                ids.extend(body)
                masks.extend([0] * len(body))
            else:
                body = self._ids(str(msg.get("content", "")))
                ids.extend(body)
                masks.extend([0] * len(body))

            footer = self._ids("<|end|>")
            ids.extend(footer)
            masks.extend([0] * len(footer))

        if return_dict and return_assistant_tokens_mask:
            return {"input_ids": ids, "assistant_tokens_mask": masks}
        return ids


def episode_line(
    episode_id: str,
    *,
    parent_id: str = "",
    root_id: str = "",
    ancestors: list[str] | None = None,
    sessions: list[str] | None = None,
    depends_on: list[dict] | None = None,
    lineage: str = "known",
) -> dict:
    payload: dict = {
        "schema": ct.SCHEMA_CURRENT,
        "episode_id": episode_id,
        "lineage": lineage,
        "timestamp": "2026-12-20T12:00:00Z",
    }
    if parent_id:
        payload["parent_id"] = parent_id
    if root_id:
        payload["root_id"] = root_id
    if ancestors:
        payload["ancestors"] = ancestors
    if sessions:
        payload["sessions"] = sessions
    if depends_on:
        payload["depends_on"] = depends_on
    return {"schema": ct.SCHEMA_CURRENT, "kind": "episode", "episode": payload}


def decision_line(
    decision_id: str,
    *,
    episode_id: str = "",
    session_id: str = "sess-1",
    invocation_id: str = "",
    agent_id: str = "bot",
    messages: list[dict] | None = None,
    tools: list[dict] | None = None,
    input_events: list[str] | None = None,
    model: str = "model-a",
    prompt_version: str = "pv-1",
    sampling: dict | None = None,
) -> dict:
    payload: dict = {
        "schema": ct.SCHEMA_CURRENT,
        "decision_id": decision_id,
        "invocation_id": invocation_id or f"inv-{decision_id}",
        "agent_id": agent_id,
        "session_id": session_id,
        "model": model,
        "prompt_version": prompt_version,
        "model_view": {
            "model": model,
            "prompt_version": prompt_version,
        },
        "timestamp": "2026-12-20T12:00:00Z",
    }
    if episode_id:
        payload["episode_id"] = episode_id
    if messages is not None:
        payload["messages"] = messages
    if tools is not None:
        payload["tools"] = tools
    if input_events is not None:
        payload["input_events"] = input_events
    if sampling is not None:
        payload["sampling"] = sampling
    return {"schema": ct.SCHEMA_CURRENT, "kind": "decision", "decision": payload}


def attempt_line(
    attempt_id: str,
    decision_id: str,
    *,
    episode_id: str = "",
    session_id: str = "sess-1",
    invocation_id: str = "",
    agent_id: str = "bot",
    messages: list[dict] | None = None,
    tools: list[dict] | None = None,
    input_events: list[str] | None = None,
    response: dict | None = None,
    terminal=1,
    error: str = "",
    logprobs: str = "unknown",
    logprobs_source: str = "",
    model: str = "model-a",
    model_version: str = "model-a-v1",
    prompt_version: str = "pv-1",
    sampling: dict | None = None,
    usage: dict | None = None,
    latency_ms: int = 12,
) -> dict:
    if response is None:
        response = {
            "id": f"resp-{attempt_id}",
            "object": "chat.completion",
            "created": 1,
            "model": model_version,
            "choices": [{
                "index": 0,
                "message": {"role": "assistant", "content": f"answer-{attempt_id}"},
            }],
            "done": False,
            "is_partial": False,
        }
    payload: dict = {
        "schema": ct.SCHEMA_CURRENT,
        "attempt_id": attempt_id,
        "decision_id": decision_id,
        "invocation_id": invocation_id or f"inv-{decision_id}",
        "agent_id": agent_id,
        "session_id": session_id,
        "model": model,
        "model_version": model_version,
        "prompt_version": prompt_version,
        "response": response,
        "terminal": terminal,
        "usage": usage if usage is not None else {
            "prompt_tokens": 10,
            "completion_tokens": 5,
            "total_tokens": 15,
        },
        "logprobs": logprobs,
        "latency_ms": latency_ms,
        "timestamp": "2026-12-20T12:00:01Z",
    }
    if episode_id:
        payload["episode_id"] = episode_id
    if messages is not None:
        payload["messages"] = messages
    if tools is not None:
        payload["tools"] = tools
    if input_events is not None:
        payload["input_events"] = input_events
    if sampling is not None:
        payload["sampling"] = sampling
    if error:
        payload["error"] = error
    if logprobs_source:
        payload["logprobs_source"] = logprobs_source
    return {"schema": ct.SCHEMA_CURRENT, "kind": "attempt", "attempt": payload}


def observation_line(
    decision_id: str,
    event_id: str,
    *,
    tool_order: int = 0,
    seq: int = 1,
    session_id: str = "sess-1",
    event_type: str = "agent.output",
    call_id: str = "",
    tool_name: str = "",
    payload_sha256: str = "abc123",
) -> dict:
    return {
        "schema": ct.SCHEMA_CURRENT,
        "kind": "observation",
        "observation": {
            "schema": ct.SCHEMA_CURRENT,
            "event_id": event_id,
            "seq": seq,
            "type": event_type,
            "agent_id": "bot",
            "session_id": session_id,
            "decision_id": decision_id,
            "tool_order": tool_order,
            "call_id": call_id,
            "tool_name": tool_name,
            "payload_sha256": payload_sha256,
            "timestamp": "2026-12-20T12:00:02Z",
        },
    }


def _dump(obj: dict) -> str:
    return json.dumps(obj, ensure_ascii=False)


def _read_jsonl(path: Path) -> list[dict]:
    if not path.is_file():
        return []
    text = path.read_text(encoding="utf-8")
    return [json.loads(line) for line in text.splitlines() if line.strip()]


class TestLineParsingAndSchemaRejections(unittest.TestCase):
    def test_accepts_all_four_tagent_record_v1_kinds(self):
        rows = [
            episode_line("ep-1", root_id="ep-root", sessions=["s-1"]),
            decision_line("dec-1", episode_id="ep-1", messages=[{"role": "user", "content": "hi"}]),
            attempt_line(
                "att-1",
                "dec-1",
                episode_id="ep-1",
                logprobs="unsupported",
                logprobs_source="provider:none",
            ),
            observation_line("dec-1", "evt-1", tool_order=1, call_id="c1", tool_name="lookup"),
        ]
        for row in rows:
            parsed, reason, detail = ct.parse_record_line(row)
            self.assertIsNone(reason, f"unexpected rejection {reason}: {detail}")
            self.assertIsNotNone(parsed)
            self.assertEqual(parsed["schema"], ct.SCHEMA_CURRENT)

    def test_rejects_legacy_unknown_missing_and_malformed_lines(self):
        cases = [
            ("non_object", ["not-an-object"], ct.REASON_NON_OBJECT_JSON),
            ("missing_schema", {"kind": "decision", "decision": {"decision_id": "d1"}}, ct.REASON_SCHEMA_MISSING),
            ("empty_schema", {"schema": "", "kind": "decision", "decision": {"decision_id": "d1"}}, ct.REASON_SCHEMA_UNKNOWN),
            ("int_schema", {"schema": 2, "kind": "decision", "decision": {"decision_id": "d1"}}, ct.REASON_SCHEMA_UNKNOWN),
            ("unknown_schema", {"schema": "tagent.record.v99", "kind": "decision", "decision": {}}, ct.REASON_SCHEMA_UNKNOWN),
            ("capture_v2_schema", {"schema": "capture.v2", "kind": "attempt", "attempt": {}}, ct.REASON_SCHEMA_UNKNOWN),
            ("trajectory_v1_schema", {"schema": "trajectory.v1", "kind": "attempt", "attempt": {}}, ct.REASON_SCHEMA_UNKNOWN),
            ("legacy_schema_version", {"schema_version": 2, "capture_scope": "rl"}, ct.REASON_LEGACY_SCHEMA_LINE),
            ("legacy_call_id", {"call_id": "c1", "llm_call": {}}, ct.REASON_LEGACY_SCHEMA_LINE),
            ("legacy_seal_shape", {"schema_version": 2, "run_id": "r1", "missing_reasons": []}, ct.REASON_LEGACY_SCHEMA_LINE),
            ("schema_misuse", {"schema": ct.SCHEMA_CURRENT, "call_id": "c1", "kind": "decision", "decision": {}}, ct.REASON_SCHEMA_MISUSE),
            ("kind_mismatch", {"schema": ct.SCHEMA_CURRENT, "kind": "attempt", "decision": {"decision_id": "d1"}}, ct.REASON_LINE_SHAPE),
            ("double_payload", {"schema": ct.SCHEMA_CURRENT, "kind": "decision", "decision": {}, "episode": {}}, ct.REASON_LINE_SHAPE),
            ("bad_payload_schema", {"schema": ct.SCHEMA_CURRENT, "kind": "decision", "decision": {"schema": "capture.v2"}}, ct.REASON_SCHEMA_UNKNOWN),
            ("bad_lineage", {"schema": ct.SCHEMA_CURRENT, "kind": "episode", "episode": {"episode_id": "e1", "lineage": "guessed"}}, ct.REASON_INVALID_STATE_ENUM),
            ("bad_logprobs", {"schema": ct.SCHEMA_CURRENT, "kind": "attempt", "attempt": {"attempt_id": "a1", "decision_id": "d1", "logprobs": "maybe"}}, ct.REASON_INVALID_STATE_ENUM),
            ("unsupported_logprobs_no_source", {"schema": ct.SCHEMA_CURRENT, "kind": "attempt", "attempt": {"attempt_id": "a1", "decision_id": "d1", "logprobs": "unsupported"}}, ct.REASON_LOGPROBS_SOURCE_MISSING),
            ("observation_no_decision", {"schema": ct.SCHEMA_CURRENT, "kind": "observation", "observation": {"event_id": "e1", "tool_order": 0}}, ct.REASON_OBSERVATION_DECISION_MISSING),
        ]
        for name, raw, want in cases:
            with self.subTest(name=name):
                parsed, reason, _ = ct.parse_record_line(raw)
                self.assertIsNone(parsed)
                self.assertEqual(reason, want)

    def test_normalize_terminal_matches_model_kind_wire_values(self):
        self.assertEqual(ct.normalize_terminal(0), "unknown")
        self.assertEqual(ct.normalize_terminal(1), "completed")
        self.assertEqual(ct.normalize_terminal(2), "failed")
        self.assertEqual(ct.normalize_terminal(3), "cancelled")
        self.assertEqual(ct.normalize_terminal(4), "partial-only")
        self.assertEqual(ct.normalize_terminal("completed"), "completed")
        self.assertEqual(ct.normalize_terminal("failed"), "failed")
        self.assertIsNone(ct.normalize_terminal(True))
        self.assertIsNone(ct.normalize_terminal("done"))
        self.assertIsNone(ct.normalize_terminal(99))
        self.assertIsNone(ct.normalize_terminal(None))


class TestOfflineCleaningAndCorrelation(unittest.TestCase):
    def test_skips_truncated_tail_and_midfile_corrupt_and_invalid_utf8(self):
        with tempfile.TemporaryDirectory() as tmp:
            stream = Path(tmp) / "attempts.jsonl"
            good_dec = decision_line("d1", episode_id="e1", messages=[{"role": "user", "content": "hi"}])
            good_att = attempt_line("a1", "d1", episode_id="e1")
            raw = b"\n".join([
                _dump(good_dec).encode("utf-8"),
                b"{corrupt-mid-line",
                b"\xff\xfe",
                _dump(good_att).encode("utf-8"),
                b'{"schema":"tagent.record.v1","kind":"attempt","attempt":{"att',
            ])
            stream.write_bytes(raw)

            lines, load_rej, load_stats = ct.load_record_stream(str(stream))
            self.assertEqual(len(lines), 2)
            self.assertEqual(load_stats["truncated_tail_lines"], 1)
            self.assertEqual(load_stats["lines_corrupt"], 3)
            self.assertEqual(
                [r["reason"] for r in load_rej],
                [ct.REASON_CORRUPT_JSON, ct.REASON_CORRUPT_UTF8, ct.REASON_TRUNCATED_TAIL_JSON],
            )

            with self.assertRaises(ct.ConversionError):
                ct.load_record_stream(str(stream), fail_on_corrupt=True)

    def test_correlates_out_of_order_stream_and_filters_failed_or_error_attempts(self):
        # Attempt arrives BEFORE decision and observations; decision provides messages/tools/sampling.
        sampling = {"temperature": 0.2, "max_tokens": 64}
        lines_raw = [
            observation_line("d1", "evt-2", tool_order=2, seq=9, call_id="c2", tool_name="lookup"),
            observation_line("d1", "evt-1", tool_order=1, seq=5, call_id="c1", tool_name="lookup"),
            observation_line("d-orphan", "evt-orphan", tool_order=1, seq=1),
            attempt_line(
                "a1",
                "d1",
                terminal=1,  # model.KindCompleted; response.done=False and no finish_reason allowed
            ),
            attempt_line("a1", "d1", terminal=1),  # duplicate attempt_id
            attempt_line("a-failed", "d1", terminal=2),
            attempt_line("a-cancelled", "d1", terminal=3),
            attempt_line("a-partial-kind", "d1", terminal=4),
            attempt_line("a-unknown-kind", "d1", terminal=0),
            attempt_line("a-done-str", "d1", terminal="done"),
            attempt_line("a-err", "d1", terminal=1, error="upstream timeout"),
            attempt_line(
                "a-resp-err",
                "d1",
                terminal=1,
                response={
                    "choices": [{"index": 0, "message": {"role": "assistant", "content": "x"}}],
                    "error": {"message": "rate limit"},
                },
            ),
            attempt_line(
                "a-resp-partial",
                "d1",
                terminal=1,
                response={
                    "choices": [{"index": 0, "message": {"role": "assistant", "content": "x"}}],
                    "is_partial": True,
                },
            ),
            attempt_line(
                "a-bad-finish",
                "d1",
                terminal=1,
                response={
                    "choices": [{
                        "index": 0,
                        "finish_reason": "in_progress",
                        "message": {"role": "assistant", "content": "x"},
                    }],
                },
            ),
            decision_line(
                "d1",
                episode_id="ep-1",
                messages=[{"role": "system", "content": "SYS"}, {"role": "user", "content": "Q"}],
                tools=[LOOKUP_TOOL],
                input_events=["in-1", "in-2", "in-1"],
                sampling=sampling,
            ),
            # Second decision record for d1 with fewer fields must not clobber fuller request view.
            decision_line("d1", messages=[]),
            episode_line("ep-1", root_id="ep-root"),
        ]
        parsed = [ct.parse_record_line(r)[0] for r in lines_raw]
        result = ct.convert_records(parsed, mode="sft", tokenizer=FakeTokenizer(), train_ratio=1.0)

        self.assertEqual(len(result["samples"]), 1)
        sample = result["samples"][0]
        self.assertEqual(sample["attempt_id"], "a1")
        self.assertEqual(sample["episode_id"], "ep-1")
        self.assertEqual(sample["root_id"], "ep-root")
        self.assertEqual(sample["input_events"], ["in-1", "in-2"])
        self.assertEqual(sample["sampling"], sampling)
        self.assertEqual(sample["observation_count"], 2)
        self.assertEqual([o["event_id"] for o in sample["observations"]], ["evt-1", "evt-2"])
        self.assertEqual(result["stats"]["orphan_observations"], 1)
        self.assertEqual(result["stats"]["duplicate_decisions"], 1)

        reasons = result["stats"]["rejected_by_reason"]
        self.assertEqual(reasons[ct.REASON_DUPLICATE_ATTEMPT_ID], 1)
        self.assertEqual(reasons[ct.REASON_ATTEMPT_NOT_COMPLETED], 5)
        self.assertEqual(reasons[ct.REASON_ATTEMPT_ERROR], 2)
        self.assertEqual(reasons[ct.REASON_RESPONSE_PARTIAL], 1)
        self.assertEqual(reasons[ct.REASON_NONTERMINAL_FINISH_REASON], 1)


class TestSFTMaskingAndRLPromptConversion(unittest.TestCase):
    def _tool_history(self) -> list[dict]:
        return [
            {"role": "system", "content": "Be concise."},
            {"role": "user", "content": "Find the capital of France."},
            {
                "role": "assistant",
                "content": "",
                "tool_calls": [{
                    "id": "call-1",
                    "type": "function",
                    "function": {"name": "lookup", "arguments": '{"query":"France"}'},
                }],
            },
            {
                "role": "tool",
                "tool_id": "call-1",
                "tool_name": "lookup",
                "content": '{"capital":"Paris"}',
            },
        ]

    def test_sft_tool_aware_loss_mask_covers_only_trailing_assistant_target(self):
        history = self._tool_history()
        target_resp = {
            "model": "model-a-v1",
            "choices": [{
                "index": 0,
                "finish_reason": "tool_calls",
                "message": {
                    "role": "assistant",
                    "content": "Double-checking.",
                    "tool_calls": [{
                        "id": "call-2",
                        "type": "function",
                        "function": {"name": "lookup", "arguments": '{"query":"Paris"}'},
                    }],
                },
            }],
        }
        tok = FakeTokenizer("ok")
        parsed = [
            ct.parse_record_line(
                attempt_line("att-sft", "dec-sft", messages=history, tools=[LOOKUP_TOOL], response=target_resp)
            )[0]
        ]
        result = ct.convert_records(parsed, mode="sft", tokenizer=tok, train_ratio=1.0)
        self.assertEqual(len(result["samples"]), 1)
        self.assertEqual(tok.encode_calls, 1)

        sample = result["samples"][0]
        self.assertEqual(sample["encoding"], "tokenized")
        self.assertEqual(sample["messages"][3]["tool_call_id"], "call-1")
        self.assertEqual(sample["messages"][3]["name"], "lookup")
        self.assertEqual(sample["tools"][0]["function"]["name"], "lookup")
        self.assertEqual(sample["tools"][0]["function"]["parameters"], LOOKUP_TOOL["input_schema"])

        input_ids = sample["input_ids"]
        loss_mask = sample["loss_mask"]
        labels = sample["labels"]
        self.assertEqual(len(input_ids), len(loss_mask))
        self.assertEqual(len(input_ids), len(labels))
        self.assertEqual(len(input_ids), len(sample["attention_mask"]))
        self.assertTrue(any(m == 1 for m in loss_mask))

        # Verify labels match input_ids iff loss_mask == 1.
        for iid, m, lbl in zip(input_ids, loss_mask, labels):
            self.assertEqual(lbl, iid if m == 1 else ct.LOSS_IGNORE_INDEX)

        # Verify loss_mask has exactly one contiguous 1-run matching ONLY the trailing assistant body.
        ones = [idx for idx, m in enumerate(loss_mask) if m == 1]
        self.assertEqual(ones, list(range(ones[0], ones[-1] + 1)))
        expected_target_body = tok._ids('Double-checking. call:call-2:lookup({"query":"Paris"})')
        self.assertEqual(input_ids[ones[0]:ones[-1] + 1], expected_target_body)

    def test_sft_rejects_broken_tools_multimodal_and_unsupported_tokenizer(self):
        cases = [
            (
                "unbound_target_tool",
                [{"role": "user", "content": "hi"}],
                [],
                {"choices": [{"index": 0, "message": {"role": "assistant", "tool_calls": [
                    {"id": "c1", "type": "function", "function": {"name": "ghost", "arguments": "{}"}}
                ]}}]},
                ct.REASON_UNBOUND_CALL,
            ),
            (
                "invalid_target_args_json",
                [{"role": "user", "content": "hi"}],
                [LOOKUP_TOOL],
                {"choices": [{"index": 0, "message": {"role": "assistant", "tool_calls": [
                    {"id": "c1", "type": "function", "function": {"name": "lookup", "arguments": "{bad"}}
                ]}}]},
                ct.REASON_INVALID_ARGS_JSON,
            ),
            (
                "orphan_tool_result",
                [{"role": "user", "content": "hi"}, {"role": "tool", "tool_id": "missing", "content": "ok"}],
                [LOOKUP_TOOL],
                None,
                ct.REASON_ORPHAN_RESULT,
            ),
            (
                "unpaired_history_call",
                [
                    {"role": "user", "content": "hi"},
                    {"role": "assistant", "tool_calls": [
                        {"id": "c1", "type": "function", "function": {"name": "lookup", "arguments": "{}"}}
                    ]},
                    {"role": "user", "content": "interrupt"},
                ],
                [LOOKUP_TOOL],
                None,
                ct.REASON_BROKEN_PAIRING,
            ),
            (
                "duplicate_history_call_id",
                [
                    {"role": "user", "content": "hi"},
                    {"role": "assistant", "tool_calls": [
                        {"id": "c1", "type": "function", "function": {"name": "lookup", "arguments": "{}"}}
                    ]},
                    {"role": "tool", "tool_id": "c1", "content": "ok"},
                    {"role": "assistant", "tool_calls": [
                        {"id": "c1", "type": "function", "function": {"name": "lookup", "arguments": "{}"}}
                    ]},
                    {"role": "tool", "tool_id": "c1", "content": "ok2"},
                ],
                [LOOKUP_TOOL],
                None,
                ct.REASON_AMBIGUOUS_TOOL_CALL_ID,
            ),
            (
                "multimodal_history",
                [{"role": "user", "content_parts": [{"type": "image_url", "image_url": {"url": "x"}}]}],
                [LOOKUP_TOOL],
                None,
                ct.REASON_MULTIMODAL,
            ),
            (
                "empty_target",
                [{"role": "user", "content": "hi"}],
                [LOOKUP_TOOL],
                {"choices": [{"index": 0, "message": {"role": "assistant", "content": "   "}}]},
                ct.REASON_EMPTY_TARGET,
            ),
        ]
        for name, msgs, tools, resp, want in cases:
            with self.subTest(name=name):
                parsed = [ct.parse_record_line(attempt_line(f"a-{name}", f"d-{name}", messages=msgs, tools=tools, response=resp))[0]]
                res = ct.convert_records(parsed, mode="sft", tokenizer=FakeTokenizer("ok"))
                self.assertEqual(len(res["samples"]), 0)
                self.assertEqual([r["reason"] for r in res["rejections"]], [want])

        valid_parsed = [ct.parse_record_line(attempt_line("a-ok", "d-ok", messages=[{"role": "user", "content": "hi"}], tools=[LOOKUP_TOOL]))[0]]
        res_no_kwarg = ct.convert_records(valid_parsed, mode="sft", tokenizer=FakeTokenizer("no_kwarg"))
        self.assertEqual([r["reason"] for r in res_no_kwarg["rejections"]], [ct.REASON_MASK_UNSUPPORTED])
        res_zero = ct.convert_records(valid_parsed, mode="sft", tokenizer=FakeTokenizer("zero_mask"))
        self.assertEqual([r["reason"] for r in res_zero["rejections"]], [ct.REASON_TARGET_MASK_EMPTY])
        res_req_tools = ct.convert_records(
            [ct.parse_record_line(attempt_line("a-notool", "d-notool", messages=[{"role": "user", "content": "hi"}]))[0]],
            mode="sft",
            require_tools=True,
        )
        self.assertEqual([r["reason"] for r in res_req_tools["rejections"]], [ct.REASON_MISSING_TOOLS])

    def test_rl_mode_emits_prompt_only_messages(self):
        history = self._tool_history()
        parsed = [
            ct.parse_record_line(
                attempt_line("a-rl", "d-rl", episode_id="ep-rl", messages=history, tools=[LOOKUP_TOOL])
            )[0],
            ct.parse_record_line(observation_line("d-rl", "evt-rl", tool_order=1, seq=4))[0],
        ]
        result = ct.convert_records(parsed, mode="rl", train_ratio=1.0)
        self.assertEqual(len(result["samples"]), 1)
        sample = result["samples"][0]
        self.assertEqual(len(sample["messages"]), len(history))
        self.assertEqual(sample["messages"][-1]["role"], "tool")
        self.assertNotIn("input_ids", sample)
        self.assertNotIn("loss_mask", sample)
        self.assertEqual(sample["observation_count"], 1)
        self.assertEqual(sample["tools"][0]["function"]["name"], "lookup")


class TestConnectedGroupSplitAndCLI(unittest.TestCase):
    def test_connected_closure_prevents_leakage_and_is_order_independent(self):
        raw_lines = [
            # Component A: ep-a1 -> ep-a2 (parent), ep-a2 -> ep-a3 (unknown-lineage handoff),
            # ep-a3 shares sess-shared with ep-a4 (no explicit dependency edge between a1 and a4).
            episode_line("ep-a1", root_id="ep-a1"),
            episode_line("ep-a2", parent_id="ep-a1", root_id="ep-a1"),
            episode_line(
                "ep-a3",
                depends_on=[{
                    "episode_id": "ep-a3",
                    "depends_on": "ep-a2",
                    "kind": "handoff",
                    "lineage": "unknown",
                }],
                sessions=["sess-shared"],
                lineage="unknown",
            ),
            episode_line("ep-a4", sessions=["sess-shared"]),
            attempt_line("att-a1", "d-a1", episode_id="ep-a1", session_id="s-a1", messages=[{"role": "user", "content": "a1"}]),
            attempt_line("att-a2", "d-a2", episode_id="ep-a2", session_id="s-a2", messages=[{"role": "user", "content": "a2"}]),
            attempt_line("att-a3", "d-a3", episode_id="ep-a3", session_id="s-a3", messages=[{"role": "user", "content": "a3"}]),
            attempt_line("att-a4", "d-a4", episode_id="ep-a4", session_id="s-a4", messages=[{"role": "user", "content": "a4"}]),
            # Unlinked attempt that shares sess-shared via observation must also stay in Component A.
            attempt_line("att-a5", "d-a5", episode_id="ep-a5", session_id="s-a5", messages=[{"role": "user", "content": "a5"}]),
            observation_line("d-a5", "evt-a5", session_id="sess-shared"),
        ]
        for idx in range(20):
            ep = f"ep-ind-{idx:02d}"
            raw_lines.append(attempt_line(f"att-ind-{idx:02d}", f"d-ind-{idx:02d}", episode_id=ep, session_id=f"s-ind-{idx:02d}", messages=[{"role": "user", "content": ep}]))

        parsed_fwd = [ct.parse_record_line(r)[0] for r in raw_lines]
        parsed_rev = list(reversed(parsed_fwd))

        res_fwd = ct.convert_records(parsed_fwd, mode="rl", train_ratio=0.5, split_seed=7)
        res_rev = ct.convert_records(parsed_rev, mode="rl", train_ratio=0.5, split_seed=7)

        map_fwd = {s["attempt_id"]: (s["group_id"], s["split"]) for s in res_fwd["samples"]}
        map_rev = {s["attempt_id"]: (s["group_id"], s["split"]) for s in res_rev["samples"]}
        self.assertEqual(map_fwd, map_rev)

        comp_a = {map_fwd[f"att-a{i}"] for i in range(1, 6)}
        self.assertEqual(len(comp_a), 1, f"Component A split leaked: {comp_a}")

        splits_seen = {v[1] for v in map_fwd.values()}
        self.assertEqual(splits_seen, {"train", "val"})

        # Verify extreme split ratios.
        all_train = ct.convert_records(parsed_fwd, mode="rl", train_ratio=1.0, split_seed=7)
        self.assertTrue(all(s["split"] == "train" for s in all_train["samples"]))
        all_val = ct.convert_records(parsed_fwd, mode="rl", train_ratio=0.0, split_seed=7)
        self.assertTrue(all(s["split"] == "val" for s in all_val["samples"]))

    def test_cli_single_file_dir_messages_only_and_legacy_flag_rejection(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            stream_dir = root / "rl_stream"
            stream_dir.mkdir()
            f1 = stream_dir / "attempts.jsonl"
            f2 = stream_dir / "attempts_part2.jsonl"
            f1.write_bytes(
                b"\n".join([
                    _dump(episode_line("ep-1", root_id="ep-1")).encode("utf-8"),
                    _dump(attempt_line("a1", "d1", episode_id="ep-1", messages=[{"role": "user", "content": "one"}])).encode("utf-8"),
                    _dump({"schema_version": 2, "call_id": "old"}).encode("utf-8"),
                    b'{"schema":"tagent.record.v1","kind":"attempt","trunc',
                ])
            )
            f2.write_bytes(
                b"\n".join([
                    _dump(attempt_line("a2", "d2", episode_id="ep-2", session_id="s-2", messages=[{"role": "user", "content": "two"}])).encode("utf-8"),
                    b'{"schema":"tagent.record.v1","kind":"decision","trunc',
                ])
            )

            out_sft = root / "out_sft"
            rc = ct.main([
                "--input", str(stream_dir),
                "--output", str(out_sft),
                "--mode", "sft",
                "--train-ratio", "1.0",
            ])
            self.assertEqual(rc, 0)
            sft_train = _read_jsonl(out_sft / "sft_train.jsonl")
            self.assertEqual(len(sft_train), 2)
            for sample in sft_train:
                self.assertEqual(sample["encoding"], "messages_only")
                self.assertNotIn("input_ids", sample)
                self.assertNotIn("loss_mask", sample)
            rejected = _read_jsonl(out_sft / "rejected.jsonl")
            self.assertEqual(
                sorted(r["reason"] for r in rejected),
                sorted([
                    ct.REASON_LEGACY_SCHEMA_LINE,
                    ct.REASON_TRUNCATED_TAIL_JSON,
                    ct.REASON_TRUNCATED_TAIL_JSON,
                ]),
            )
            manifest = json.loads((out_sft / "conversion_manifest.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["schema"], ct.SCHEMA_CURRENT)
            self.assertEqual(manifest["stats"]["truncated_tail_lines"], 2)
            self.assertEqual(manifest["split_counts"], {"train": 2, "val": 0})

            # Refuses to overwrite non-empty output directory.
            stderr = io.StringIO()
            with contextlib.redirect_stderr(stderr):
                rc_overwrite = ct.main([
                    "--input", str(f1),
                    "--output", str(out_sft),
                    "--mode", "rl",
                ])
            self.assertEqual(rc_overwrite, 1)

            # Single-file RL conversion works with zero seal.json/manifest.
            out_rl = root / "out_rl"
            rc_rl = ct.main([
                "--input", str(f1),
                "--output", str(out_rl),
                "--mode", "rl",
                "--train-ratio", "1.0",
            ])
            self.assertEqual(rc_rl, 0)
            self.assertEqual(len(_read_jsonl(out_rl / "rl_train.jsonl")), 1)

            # --fail-on-corrupt rejects crash-truncated tail lines loudly.
            out_strict = root / "out_strict"
            with contextlib.redirect_stderr(io.StringIO()):
                rc_fail = ct.main([
                    "--input", str(f1),
                    "--output", str(out_strict),
                    "--mode", "rl",
                    "--fail-on-corrupt",
                ])
            self.assertEqual(rc_fail, 1)

            # Non-.jsonl input (e.g. seal.json) is refused.
            seal = root / "seal.json"
            seal.write_text('{"runs":{}}', encoding="utf-8")
            with contextlib.redirect_stderr(io.StringIO()):
                rc_seal = ct.main([
                    "--input", str(seal),
                    "--output", str(root / "out_seal"),
                    "--mode", "rl",
                ])
            self.assertEqual(rc_seal, 1)

            # Stream containing only legacy capture.v2 lines produces exit code 1.
            legacy_only = root / "legacy.jsonl"
            legacy_only.write_text(_dump({"schema_version": 2, "call_id": "legacy-1"}) + "\n", encoding="utf-8")
            out_legacy = root / "out_legacy"
            with contextlib.redirect_stderr(io.StringIO()):
                rc_legacy = ct.main([
                    "--input", str(legacy_only),
                    "--output", str(out_legacy),
                    "--mode", "sft",
                ])
            self.assertEqual(rc_legacy, 1)
            self.assertEqual(
                [r["reason"] for r in _read_jsonl(out_legacy / "rejected.jsonl")],
                [ct.REASON_LEGACY_SCHEMA_LINE],
            )

            # Out-of-range train_ratio fails loudly.
            with contextlib.redirect_stderr(io.StringIO()):
                rc_ratio = ct.main([
                    "--input", str(f2),
                    "--output", str(root / "out_ratio"),
                    "--mode", "rl",
                    "--train-ratio", "1.5",
                ])
            self.assertEqual(rc_ratio, 1)

            # Retired CLI flags (--manifest, --events, --strict) are rejected by argparse.
            for flag in ("--manifest", "--events", "--strict"):
                args = ["--input", str(f1), "--output", str(root / "out_flag"), "--mode", "rl", flag]
                if flag != "--strict":
                    args.append("ignored")
                with self.subTest(flag=flag), contextlib.redirect_stderr(io.StringIO()):
                    with self.assertRaises(SystemExit) as ctx:
                        ct.main(args)
                    self.assertEqual(ctx.exception.code, 2)


if __name__ == "__main__":
    unittest.main(verbosity=2)
