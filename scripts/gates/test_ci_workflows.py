#!/usr/bin/env python3
"""Selftests for the GitHub Actions CI workflow (.github/workflows/ci.yml).

Validates the repository's single authoritative CI workflow using pure Python
stdlib (with optional PyYAML syntax cross-check when installed) so the gate
runs identically locally and on clean CI runners without pip installs.
"""
from __future__ import annotations

import os
import re
import unittest

REPO_ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
WORKFLOWS_DIR = os.path.join(REPO_ROOT, ".github", "workflows")
CI_WORKFLOW = os.path.join(WORKFLOWS_DIR, "ci.yml")


def parse_jobs(text: str) -> dict[str, str]:
    """Slice top-level `jobs:` blocks into `{job_id: block_text}`."""
    lines = text.splitlines()
    in_jobs = False
    jobs: dict[str, list[str]] = {}
    current: str | None = None
    for line in lines:
        if not in_jobs:
            if line.strip() == "jobs:":
                in_jobs = True
            continue
        if line and not line.startswith(" ") and not line.startswith("#"):
            break
        m = re.match(r"^  ([A-Za-z0-9_-]+):\s*$", line)
        if m:
            current = m.group(1)
            jobs[current] = [line]
            continue
        if current is not None:
            jobs[current].append(line)
    return {k: "\n".join(v) for k, v in jobs.items()}


class TestCIWorkflows(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        with open(CI_WORKFLOW, "r", encoding="utf-8") as fh:
            cls.raw = fh.read()
        cls.jobs = parse_jobs(cls.raw)

    def test_single_authoritative_workflow(self) -> None:
        files = sorted(
            f for f in os.listdir(WORKFLOWS_DIR)
            if f.endswith(".yml") or f.endswith(".yaml")
        )
        self.assertEqual(
            files,
            ["ci.yml"],
            "retired legacy workflows must stay removed; ci.yml is the single workflow",
        )

    def test_valid_yaml_when_pyyaml_present(self) -> None:
        try:
            import yaml  # type: ignore
        except ImportError:
            return
        parsed = yaml.safe_load(self.raw)
        self.assertIsInstance(parsed, dict)
        self.assertEqual(parsed.get("name"), "CI")
        self.assertEqual(
            set(parsed.get("jobs", {}).keys()),
            {"lint", "test-race", "smoke-symptoms", "soak", "ci-required"},
        )

    def test_triggers_permissions_and_concurrency(self) -> None:
        self.assertIn("branches: [main, dev]", self.raw)
        self.assertIn("pull_request:", self.raw)
        self.assertIn("workflow_dispatch:", self.raw)
        self.assertIn("contents: read", self.raw)
        self.assertIn(
            "group: ${{ github.workflow }}-pr-${{ github.event.pull_request.number || github.run_id }}",
            self.raw,
        )
        self.assertIn("cancel-in-progress: true", self.raw)
        self.assertNotIn("paths:", self.raw)
        self.assertNotIn("paths-ignore:", self.raw)
        self.assertNotIn("continue-on-error", self.raw)

    def test_no_retired_legacy_references(self) -> None:
        retired_tokens = (
            "event-integrity-",
            "runtime-rebuild",
            "TestResponseCallCapFuse",
            "TestModelTerminalProtocol",
            "TestRealLLMJudgeArtifact",
            "check_runtime_plan.py",
            "check_runtime_evidence.py",
            "check_event_integrity_mutations.py",
            "run_runtime_scenarios.py",
            "gen_godoc.sh",
            "openspec strict",
        )
        for token in retired_tokens:
            self.assertNotIn(token, self.raw, f"retired token {token!r} reappeared in ci.yml")

    def test_required_jobs_exist_and_have_no_skip_hatch(self) -> None:
        self.assertEqual(
            set(self.jobs.keys()),
            {"lint", "test-race", "smoke-symptoms", "soak", "ci-required"},
        )
        for job_id in ("lint", "test-race", "smoke-symptoms"):
            block = self.jobs[job_id]
            self.assertNotRegex(
                block,
                r"(?m)^    if:",
                f"required job {job_id} must not carry a job-level if skip hatch",
            )
            self.assertIn("examples/cli-host/go.sum", block)
            self.assertIn("examples/wechat-bot/go.sum", block)

    def test_lint_job_contract(self) -> None:
        block = self.jobs["lint"]
        self.assertIn("fetch-depth: 0", block)
        self.assertIn("bash scripts/lint.sh", block)
        self.assertIn("go run ./scripts/codetools tracked-hygiene", block)
        self.assertIn("test_convert_trajectories.py", block)

    def test_race_job_contract(self) -> None:
        block = self.jobs["test-race"]
        self.assertIn("apt-get install -y tmux", block)
        self.assertIn("bash scripts/gates/race_check.sh", block)
        self.assertIn("GOMAXPROCS=1 go test ./tests/integration/execution ./assembly -count=1", block)

    def test_smoke_symptoms_job_contract(self) -> None:
        block = self.jobs["smoke-symptoms"]
        self.assertIn("apt-get install -y tmux", block)
        self.assertIn("TestLocalSmokeSymptom", block)
        self.assertIn("--- SKIP", block)
        self.assertIn("no tests to run", block)
        self.assertIn("--- PASS: TestLocalSmokeSymptom", block)

    def test_soak_is_manual_only(self) -> None:
        block = self.jobs["soak"]
        self.assertIn("github.event_name == 'workflow_dispatch'", block)
        self.assertIn("inputs.run_soak == true", block)
        self.assertIn("TestSoakContinuity", block)

    def test_ci_required_aggregates_all_producers(self) -> None:
        block = self.jobs["ci-required"]
        self.assertRegex(block, r"(?m)^    if: always\(\)\s*$")
        self.assertIn("needs: [lint, test-race, smoke-symptoms]", block)
        self.assertIn("LINT_RESULT: ${{ needs.lint.result }}", block)
        self.assertIn("RACE_RESULT: ${{ needs.test-race.result }}", block)
        self.assertIn("SMOKE_RESULT: ${{ needs.smoke-symptoms.result }}", block)


if __name__ == "__main__":
    unittest.main()
