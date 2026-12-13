#!/usr/bin/env python3
"""Selftests for the CI workflows: runtime-contracts.yml and ci.yml.

The workflows are validated by parsing them (PyYAML — the only non-stdlib import
in the checker selftest suite, needed to parse YAML at all) and by pinning every
gate step against its expected command keywords, so a renamed or hollowed-out
gate turns this suite red before CI drifts. The honesty- and
security-relevant invariants a YAML parse alone would not catch stay pinned as
text: branch coverage, no raw `${{ ... }}` interpolation into a quoted shell
argument, paired evidence inputs, and the opt-in gate on the real-acceptance
job.

ci.yml carries the event-integrity producer jobs (short ten independent rounds,
the six-shard long matrix, the fault mutations), the required summary, the
symptom-anchor job, the race package set and the manual soak command. The same
rule applies there: the producer jobs must run on every pull request with no
skip hatch, the summary must download every producer artifact and hand it to the
one bundle checker, the symptom anchors -- which cannot enter the v2 contract
without breaking its cross-check against the archived task graph -- must run
under their own unconditional job, and the preflight script must call the same
entry points by default.

Negative controls mutate a parsed COPY of the workflow, or a textual copy of the
preflight script (never the files themselves): removing a gate step or an event
job, adding a path filter, adding continue-on-error, replacing ten independent
short rounds with one count-amplified run, making the long shards an opt-in
preflight flag, shrinking the race set to host/history, dropping a need,
removing always(), losing a producer artifact, a matrix combination or a short
round, deleting the symptom job, narrowing its selector, or giving it a skip
hatch must each turn the check red. The cancelled/skipped/empty upstream
results and the mixed-baseline bundle are executed for real, not asserted as
text: the results step runs under bash with each upstream value, and the
checker itself runs over a bundle whose evidence files disagree on the baseline.

The stale-PR cancellation anchor (05/5.2) pins the workflow-level concurrency
of both product workflows: cancel-in-progress may only ever bite inside one
pull request's domain — same-PR runs collide, every push/merge_group proof run
lands in a per-run group no PR push can reach — and the group template stays
inside the small expression subset this suite can render for hypothetical
events, so a group nobody can evaluate cannot pass as isolated.
"""
import copy
import fnmatch
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
import uuid
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[2]
WORKFLOW = REPO / ".github" / "workflows" / "runtime-contracts.yml"
GOLDEN_ARCHITECTURE = REPO / "golden" / "runtime" / "architecture.json"

INTEGRATION_BRANCHES = ("main", "dev", "next")

# Every gate step the contracts job must carry, with the command keywords that
# make the gate real. A step that disappears or loses its command fails here.
# The root-module product gates moved to ci.yml (05/5.5); ROOT_GATE_STEPS below
# keeps the same declaration assertion for them, against the workflow that now
# owns them.
GATE_STEPS = [
    ("Checker selftests",
     ["unittest discover -s scripts/gates", "test_check_runtime_*.py"]),
    ("Plan contract",
     ["check_runtime_plan.py", "--json"]),
    ("Architecture policy",
     ["check_runtime_architecture.py --check-policy", "--json"]),
    ("Scenarios contract",
     ["check_runtime_evidence.py --check-contract", "--plan-graph"]),
    ("gofmt (product packages)",
     ["gofmt -l $PRODUCT_PACKAGES", "exit 1"]),
    ("Comment policy (product packages, measurement mode)",
     ["comment_policy -no-baseline $PRODUCT_PACKAGES", '"$count" != "0"']),
    ("Tracked hygiene",
     ["codetools tracked-hygiene"]),
    ("OpenSpec strict (main specs)",
     ["openspec validate --specs --strict", "--no-interactive"]),
]

# 05/5.5: root build/vet/short now live in ci.yml's test job. The old pin
# still checks that each gate is declared — it reads the workflow that owns it
# instead of the contracts job that no longer runs it.
ROOT_GATE_STEPS = [
    ("Build",
     ["go build ./..."]),
    ("Vet",
     ["go vet ./..."]),
    ("Test (short)",
     ["go test ./... -short", "-count=1"]),
]


def on_block(workflow):
    # PyYAML 1.1 reads the bare key `on` as boolean True; accept both spellings.
    return workflow.get("on", workflow.get(True))


def step_body(step):
    return "{}\n{}".format(step.get("name", ""), step.get("run", ""))


def _missing_steps(bodies, expected):
    missing = []
    for name, keywords in expected:
        body = next((b for b in bodies if b.split("\n", 1)[0] == name), "")
        if not body:
            missing.append(name)
            continue
        for keyword in keywords:
            if keyword not in body:
                missing.append("{} (missing {!r})".format(name, keyword))
    return missing


def assert_active_graph_targets_are_dynamic(workflow):
    """Plan/scenarios contracts must judge the ACTIVE change graph.

    With an active openspec/changes/*/task-graph.json, validating the frozen
    2026-10-18 archive is object mismatch (lint.sh:105-113). Both steps must glob
    the active graph and pass that graph/dirname to their checker. This is the
    assertion G-13 pins; the negative control mutates it back to the archive path.
    """
    bodies = [step_body(step)
              for job in (workflow.get("jobs") or {}).values()
              for step in (job.get("steps") or [])]
    plan = next((b for b in bodies if "check_runtime_plan.py" in b), "")
    scen = next((b for b in bodies if "check_runtime_evidence.py --check-contract" in b), "")
    if "openspec/changes/*/task-graph.json" not in plan:
        raise AssertionError("plan contract must glob the active task-graph.json")
    if '--change-dir "$(dirname "$graph")"' not in plan:
        raise AssertionError("plan contract must pass the active change dir")
    if "openspec/changes/*/task-graph.json" not in scen:
        raise AssertionError("scenarios contract must glob the active task-graph.json")
    if '--plan-graph "$graph"' not in scen:
        raise AssertionError("scenarios contract must pass the active graph")
    if "openspec/changes/archive/" in plan or "openspec/changes/archive/" in scen:
        raise AssertionError("a frozen archive graph must not be the contract object")


def assert_gate_steps_present(workflow):
    bodies = [step_body(step)
              for job in (workflow.get("jobs") or {}).values()
              for step in (job.get("steps") or [])]
    missing = _missing_steps(bodies, GATE_STEPS)
    if missing:
        raise AssertionError(
            "workflow is missing gate steps/commands: {}".format(missing))


def assert_root_gate_steps_present(ci_workflow):
    steps = ((ci_workflow.get("jobs") or {}).get("test") or {}).get("steps") or []
    missing = _missing_steps([step_body(step) for step in steps], ROOT_GATE_STEPS)
    if missing:
        raise AssertionError(
            "ci.yml is missing root product gate steps/commands: {}".format(missing))


def assert_push_covers_integration_branches(workflow):
    branches = ((on_block(workflow) or {}).get("push") or {}).get("branches") or []
    branches = [str(branch).strip() for branch in branches]
    missing = [branch for branch in INTEGRATION_BRANCHES if branch not in branches]
    if missing:
        raise AssertionError("push.branches is missing {}".format(missing))


class WorkflowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW.read_text(encoding="utf-8")
        cls.workflow = yaml.safe_load(cls.text)
        cls.ci_workflow = yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8"))

    def test_workflow_file_exists(self):
        self.assertTrue(WORKFLOW.is_file(), "runtime-contracts.yml is missing")

    def test_yaml_parses(self):
        self.assertIsInstance(self.workflow, dict)
        self.assertIn("jobs", self.workflow)
        contracts = self.workflow["jobs"].get("contracts")
        self.assertIsInstance(contracts, dict)
        steps = contracts.get("steps")
        self.assertIsInstance(steps, list)
        for step in steps:
            self.assertIsInstance(step, dict)
            self.assertTrue(step.get("run") or step.get("uses"),
                            "every step needs a run or a uses: {!r}".format(step))

    def test_gate_steps_present_with_expected_commands(self):
        assert_gate_steps_present(self.workflow)
        assert_root_gate_steps_present(self.ci_workflow)

    def test_negative_control_removing_any_gate_step_turns_the_check_red(self):
        # The negative control proves the gate check bites: a YAML copy with one
        # gate step deleted must fail it (the real file is never touched).
        for name, _ in GATE_STEPS:
            mutated = copy.deepcopy(self.workflow)
            steps = mutated["jobs"]["contracts"]["steps"]
            kept = [step for step in steps if step.get("name") != name]
            self.assertEqual(len(kept), len(steps) - 1,
                             "gate step {!r} must exist exactly once".format(name))
            mutated["jobs"]["contracts"]["steps"] = kept
            with self.assertRaises(AssertionError,
                                   msg="removing {!r} must fail the gate check".format(name)):
                assert_gate_steps_present(mutated)
        for name, _ in ROOT_GATE_STEPS:
            mutated = copy.deepcopy(self.ci_workflow)
            steps = mutated["jobs"]["test"]["steps"]
            kept = [step for step in steps if step.get("name") != name]
            self.assertEqual(len(kept), len(steps) - 1,
                             "root gate step {!r} must exist exactly once".format(name))
            mutated["jobs"]["test"]["steps"] = kept
            with self.assertRaises(AssertionError,
                                   msg="removing {!r} must fail the root gate check".format(name)):
                assert_root_gate_steps_present(mutated)

    def test_push_covers_all_integration_branches(self):
        assert_push_covers_integration_branches(self.workflow)

    def test_negative_control_dropping_next_branch_turns_the_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        push = on_block(mutated)["push"]
        push["branches"] = [branch for branch in push["branches"] if branch != "next"]
        with self.assertRaises(AssertionError):
            assert_push_covers_integration_branches(mutated)

    def test_product_scope_matches_golden_architecture(self):
        # PRODUCT_PACKAGES must cover exactly the first-party product packages
        # registered in golden/runtime/architecture.json (its scope excludes
        # scripts/tests/prototype/examples/docs/resources). Every registered package
        # is spelled by its own directory, the composition root included; a bare `.`
        # would recurse the whole root module, so the root names its directory too.
        # A new golden top-level package must land here and in the workflow together.
        scope = self.workflow["jobs"]["contracts"]["env"]["PRODUCT_PACKAGES"].split()
        golden = json.loads(GOLDEN_ARCHITECTURE.read_text(encoding="utf-8"))
        root = golden["root_package"]
        self.assertIn(root, scope, "the composition root must be covered by its directory")
        expected = set()
        for package in golden["packages"]:
            pattern = package["pattern"]
            expected.add(pattern if pattern == root else pattern.split("/")[0])
        self.assertEqual(set(scope), expected,
                         "PRODUCT_PACKAGES must equal the golden product packages")

    def test_no_expression_interpolated_into_quoted_shell_arg(self):
        # '${{ ... }}' inside single quotes lets a crafted input break out of the
        # shell quoting; inputs must reach the command via env instead.
        self.assertNotRegex(self.text, r"'\$\{\{[^}]*\}\}'")

    def test_evidence_inputs_are_passed_through_env(self):
        self.assertIn("EVIDENCE_JSON: ${{ inputs.evidence_json }}", self.text)
        self.assertIn("TEST_LOG: ${{ inputs.test_log }}", self.text)
        self.assertIn('--evidence "$EVIDENCE_JSON"', self.text)
        self.assertIn('--test-log "$TEST_LOG"', self.text)

    def test_partial_evidence_input_is_rejected(self):
        self.assertRegex(
            self.text,
            r"\(inputs\.evidence_json != ''\) != \(inputs\.test_log != ''\)")
        match = re.search(r"- name: Reject partial[^\n]*\n(?:.*\n)*?(?=- name:|\Z)", self.text)
        self.assertIsNotNone(match, "partial-input rejection step not found")
        self.assertIn("exit 1", match.group(0))

    def test_real_acceptance_is_dispatch_only_and_opt_in(self):
        header = self.text.split("real-acceptance:", 1)[1].split("steps:", 1)[0]
        self.assertIn("workflow_dispatch", header)
        self.assertIn("inputs.run_implementation == 'true'", header)
        self.assertIn("inputs.evidence_json != ''", header)

    def test_no_continue_on_error(self):
        # The phrase appears in prose comments; only an actual YAML key matters.
        for line in self.text.splitlines():
            stripped = line.strip()
            if stripped.startswith("#"):
                continue
            self.assertFalse(stripped.startswith("continue-on-error:"),
                             "continue-on-error key must never be set")

    def test_contract_job_runs_all_four_gates(self):
        for needle in (
            "python -m unittest discover -s scripts/gates -p 'test_check_runtime_*.py'",
            "check_runtime_plan.py",
            "check_runtime_architecture.py --check-policy",
            "check_runtime_evidence.py --check-contract",
        ):
            self.assertIn(needle, self.text)

    def test_go_version_is_floored_at_least_1_24_1(self):
        # The toolchain must be a floor >=1.24.1, never the old bare "1.24",
        # and every setup-go block must carry the same floor.
        self.assertIn('go-version: ">=1.24.1"', self.text)
        self.assertNotIn('go-version: "1.24"', self.text)
        versions = re.findall(r'go-version:\s*"([^"]+)"', self.text)
        self.assertTrue(versions, "no go-version pin found")
        for version in versions:
            self.assertEqual(version, ">=1.24.1",
                             "every setup-go must use the >=1.24.1 floor")

    def test_scenario_contract_cross_checks_task_graph(self):
        # The scenario contract must pass --plan-graph so task_ids are
        # cross-checked against the manifest, not silently accepted — and the
        # graph must be the ACTIVE change's, not a frozen archive (G-13).
        step = self.text.split("Scenarios contract", 1)[1].split("- name:", 1)[0]
        self.assertIn("--check-contract", step)
        self.assertIn("--plan-graph", step)
        assert_active_graph_targets_are_dynamic(self.workflow)

    def test_negative_control_fixed_archive_graph_turns_the_check_red(self):
        # A hardcoded archive path is object mismatch; the new assertion must bite.
        mutated = copy.deepcopy(self.workflow)
        for step in mutated["jobs"]["contracts"]["steps"]:
            if step.get("name") == "Scenarios contract":
                step["run"] = step["run"].replace(
                    '--plan-graph "$graph"',
                    '--plan-graph openspec/changes/archive/2026-10-18-runtime-rebuild/task-graph.json')
        with self.assertRaises(AssertionError,
                               msg="pinning the frozen archive graph must fail G-13 check"):
            assert_active_graph_targets_are_dynamic(mutated)

    def test_negative_control_old_shard_timeout_turns_red(self):
        # The recalibrated budget is the point: putting the pre-calibration 10800s
        # back must be rejected, or the freeze was never enforced.
        mutated = copy.deepcopy(yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8")))
        for step in mutated["jobs"]["event-integrity-long"]["steps"]:
            if "--scope event-long" in (step.get("run") or ""):
                step["run"] = step["run"].replace("--timeout 15000", "--timeout 10800")
        with self.assertRaises(AssertionError, msg="10800s must not pass the budget check"):
            assert_event_producer_jobs(mutated)

    def test_negative_control_unbounded_shards_turn_red(self):
        mutated = copy.deepcopy(yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8")))
        del mutated["jobs"]["event-integrity-long"]["strategy"]["max-parallel"]
        with self.assertRaises(AssertionError,
                               msg="six concurrent shards must fail the bound check"):
            assert_long_concurrency_bound(mutated["jobs"]["event-integrity-long"])

    def test_negative_control_serial_shards_turn_red(self):
        # The other wrong answer: max-parallel 1 serialises six multi-hour shards.
        mutated = copy.deepcopy(yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8")))
        mutated["jobs"]["event-integrity-long"]["strategy"]["max-parallel"] = 1
        with self.assertRaises(AssertionError,
                               msg="a serial long job must fail the bound check"):
            assert_long_concurrency_bound(mutated["jobs"]["event-integrity-long"])

    def test_negative_control_generation_logs_outside_upload_turn_red(self):
        # The restart counts travel with the artifact or they are not evidence.
        mutated = copy.deepcopy(yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8")))
        job = mutated["jobs"]["event-integrity-long"]
        for step in job["steps"]:
            if "--scope event-long" in (step.get("run") or ""):
                (step.get("env") or {}).pop("TAGENT_CALIBRATION_RUN_DIR", None)
                step["run"] = step["run"].replace(
                    '--generation-logs "$RUNNER_TEMP/event-long/seed-$SEED-window-$WINDOW/generations" ',
                    "")
                run = step["run"]
                env = step.get("env") or {}
        with self.assertRaises(AssertionError,
                               msg="an unjudged generation log must fail the check"):
            assert_generation_logs_inside_upload(job, run, env)


CI_WORKFLOW = REPO / ".github" / "workflows" / "ci.yml"
PREFLIGHT = REPO / "scripts" / "gates" / "preflight.sh"
RACE_SCRIPT = REPO / "scripts" / "gates" / "race_check.sh"

EVENT_CONTRACT = "golden/runtime/event_integrity_scenarios.json"
EVENT_PRODUCER_JOBS = ("event-integrity-short",
                       "event-integrity-long",
                       "event-integrity-mutations")
EVENT_JOBS = EVENT_PRODUCER_JOBS + ("event-integrity-required",)
LEGACY_JOBS = ("test", "race", "validators", "openspec", "soak")

# The symptom anchors (event-semantics-boundary 04.3) sit in the wechat-bot
# module behind the smoke build tag and stay outside the v2 event contract: they
# are absent from the archived task graph's test registry, which the contract
# cross-checks bidirectionally, so registering them would fail the contract
# itself. Their gate is this dedicated job instead.
SYMPTOM_JOB = "event-semantics-symptoms"
SYMPTOM_ARTIFACT = "event-semantics-symptoms"
SYMPTOM_EVIDENCE_DIR = "${{ runner.temp }}/symptom"
SYMPTOM_PREFIX = "TestLocalSmokeSymptom"
SYMPTOM_MODULE = "go -C examples/wechat-bot test"
SMOKE_TEST_DIR = REPO / "examples" / "wechat-bot"
# Pinned by name: a rename that drops one of these would leave the job green
# while a user-voice promise lost its witness.
SYMPTOM_PARENTS = ("TestLocalSmokeSymptomAcceptedSilent",
                   "TestLocalSmokeSymptomSettledOnce",
                   "TestLocalSmokeSymptomFailureNotice",
                   "TestLocalSmokeSymptomExecStateSilent",
                   "TestLocalSmokeSymptomNoSendTool",
                   "TestLocalSmokeSymptomDeliveryHold",
                   "TestLocalSmokeSymptomBootDeployed")

# The race set is mapped from every modified product package and every formal
# integration suite. host/history alone is the shrunken set the negative control
# puts back to prove this check bites.
RACE_PACKAGES = (
    ".",
    "./memory/...",
    "./runtime/agent/...",
    "./runtime/task/...",
    "./runtime/state/...",
    "./runtime/compress/...",
    "./runtime/delivery/...",
    "./runtime/checkpoint/...",
    "./features/...",
    "./api/event/...",
    "./tool/...",
    "./api/plugin/...",
    "./tests/integration/execution/...",
    "./tests/integration/history/...",
    "./tests/integration/host/...",
    "./tests/integration/capabilities/...",
    "./tests/integration/evolution/...",
    "./tests/integration/learning/...",
    "./tests/integration/retention/...",
)

# Each preflight event step and the keywords that make it the same entry point
# CI runs. A step that disappears or loses its command fails here.
PREFLIGHT_EVENT_STEPS = (
    ("event integrity short",
     ["--contract " + EVENT_CONTRACT, "--scope event-short", "--repeat 10"]),
    ("event integrity long",
     ["--scope event-long", '--seed "$seed"', '--window "$window"',
      "--repeat 1", "--timeout 15000", "--generation-logs",
      "TAGENT_CALIBRATION_RUN_DIR"]),
    ("event integrity mutations",
     ["check_event_integrity_mutations.py", "--all", "--json"]),
)


def ci_jobs(workflow):
    jobs = workflow.get("jobs") or {}
    if not isinstance(jobs, dict):
        raise AssertionError("ci.yml has no jobs mapping")
    return jobs


def job_steps(job):
    steps = job.get("steps") or []
    if not isinstance(steps, list):
        raise AssertionError("job steps must be a list")
    return steps


def step_with(job, needle):
    hits = [step for step in job_steps(job) if needle in (step.get("run") or "")]
    if len(hits) != 1:
        raise AssertionError(
            "expected exactly one step running {!r}, found {}".format(needle, len(hits)))
    return hits[0]


def run_with(job, needle):
    return step_with(job, needle).get("run") or ""


def assert_no_count_amplification(job_name, run):
    if re.search(r"-count[= ]", run):
        raise AssertionError(
            "{} must not amplify a single run with -count; ten rounds are ten "
            "independent runner processes".format(job_name))


def assert_single_artifact_upload(job_name, job, artifact, path):
    uploads = [step for step in job_steps(job)
               if str(step.get("uses", "")).startswith("actions/upload-artifact")]
    if len(uploads) != 1:
        raise AssertionError("{} must upload exactly one artifact, found {}".format(
            job_name, len(uploads)))
    upload = uploads[0]
    if upload.get("if") != "always()":
        raise AssertionError("{} artifact must upload with if: always()".format(job_name))
    with_block = upload.get("with") or {}
    if with_block.get("name") != artifact:
        raise AssertionError("{} artifact name must be {!r}, found {!r}".format(
            job_name, artifact, with_block.get("name")))
    if with_block.get("path") != path:
        raise AssertionError("{} artifact path must be {!r}, found {!r}".format(
            job_name, path, with_block.get("path")))


def assert_event_producer_jobs(workflow):
    jobs = ci_jobs(workflow)
    missing = [name for name in EVENT_JOBS if name not in jobs]
    if missing:
        raise AssertionError("ci.yml is missing event jobs: {}".format(missing))
    removed = [name for name in LEGACY_JOBS if name not in jobs]
    if removed:
        raise AssertionError(
            "ci.yml dropped pre-existing jobs; the event summary is not a "
            "replacement for them: {}".format(removed))

    short_job = jobs["event-integrity-short"]
    short_step = step_with(short_job, "run_runtime_scenarios.py")
    short_run = short_step.get("run") or ""
    for needle in ("--contract " + EVENT_CONTRACT, "--scope event-short",
                   '--repeat-index "$REPEAT_INDEX"',
                   '--out "$RUNNER_TEMP/event-short"'):
        if needle not in short_run:
            raise AssertionError(
                "event-integrity-short command is missing {!r}: {!r}".format(needle, short_run))
    if re.search(r"--repeat(?![-\w])", short_run):
        raise AssertionError(
            "event-integrity-short must run one round per shard via --repeat-index, "
            "not a --repeat batch")
    if "--test-id" in short_run:
        raise AssertionError(
            "event-integrity-short must run the complete scope, not a --test-id subset")
    assert_no_count_amplification("event-integrity-short", short_run)
    short_strategy = short_job.get("strategy") or {}
    if short_strategy.get("fail-fast") is not False:
        raise AssertionError("event-integrity-short must keep fail-fast: false")
    matrix = short_strategy.get("matrix") or {}
    if matrix.get("repeat-index") != list(range(1, 11)):
        raise AssertionError(
            "event-integrity-short matrix.repeat-index must be exactly 1..10, "
            "found {!r}".format(matrix.get("repeat-index")))
    short_env = short_step.get("env") or {}
    if short_env.get("REPEAT_INDEX") != "${{ matrix.repeat-index }}":
        raise AssertionError(
            "the short matrix value must reach the command through env REPEAT_INDEX")
    if short_job.get("timeout-minutes") != 15:
        raise AssertionError(
            "event-integrity-short timeout-minutes must be the per-shard budget "
            "(one 2m58s round + cold compile = 15; 45 was the ten-round bound)")
    assert_single_artifact_upload("event-integrity-short", short_job,
                                  "event-integrity-short-${{ matrix.repeat-index }}",
                                  "${{ runner.temp }}/event-short")

    long_job = jobs["event-integrity-long"]
    long_step = step_with(long_job, "--scope event-long")
    long_run = long_step.get("run") or ""
    # --timeout bounds ONE go test process, cold compile included. Per-generation
    # cost still grows with the chain, so 15000s carries the measured
    # early-generation rate of the 121-generation shard with room for that growth.
    # Each matrix entry is its own job, so the job cap is that bound plus
    # checkout/toolchain/tmux/upload (270m), never a serial total.
    for needle in ('--seed "$SEED"', '--window "$WINDOW"', "--repeat 1",
                   "--timeout 15000",
                   '--generation-logs "$RUNNER_TEMP/event-long/seed-$SEED-window-$WINDOW/generations"',
                   '--out "$RUNNER_TEMP/event-long/seed-$SEED-window-$WINDOW"'):
        if needle not in long_run:
            raise AssertionError(
                "event-integrity-long command is missing {!r}: {!r}".format(needle, long_run))
    if "--test-id" in long_run:
        raise AssertionError(
            "event-integrity-long must run the complete scope, not a --test-id subset")
    assert_no_count_amplification("event-integrity-long", long_run)
    long_env = long_step.get("env") or {}
    if long_env.get("SEED") != "${{ matrix.seed }}" or long_env.get("WINDOW") != "${{ matrix.window }}":
        raise AssertionError("matrix values must reach the long command via env")
    assert_generation_logs_inside_upload(long_job, long_run, long_env)
    assert_long_concurrency_bound(long_job)
    if long_job.get("timeout-minutes") != 270:
        raise AssertionError(
            "event-integrity-long timeout-minutes must be the long-shard budget "
            "(15000s --timeout plus setup = 270m job cap)")
    assert_single_artifact_upload(
        "event-integrity-long", long_job,
        "event-integrity-long-seed-${{ matrix.seed }}-window-${{ matrix.window }}",
        "${{ runner.temp }}/event-long/seed-${{ matrix.seed }}-window-${{ matrix.window }}")

    mutation_job = jobs["event-integrity-mutations"]
    mutation_run = run_with(mutation_job, "check_event_integrity_mutations.py")
    for needle in ("--all", "--json", '--out "$RUNNER_TEMP/event-integrity-mutations"'):
        if needle not in mutation_run:
            raise AssertionError(
                "event-integrity-mutations command is missing {!r}: {!r}".format(
                    needle, mutation_run))
    if mutation_job.get("timeout-minutes") != 30:
        raise AssertionError(
            "event-integrity-mutations timeout-minutes must stay at the 03.10 "
            "candidate (30, 待校准 until the mutation scope is measured)")
    assert_single_artifact_upload("event-integrity-mutations", mutation_job,
                                  "event-integrity-mutations",
                                  "${{ runner.temp }}/event-integrity-mutations")


def assert_long_concurrency_bound(job):
    """The shard run count is bound to the runner's cores, not to the matrix size.

    A shard is one `go test` process plus the host child it spawns, so two shards
    already occupy ubuntu-latest's four vCPUs. Running all six at once multiplied
    recovery cost on the shared slow disk; running one at a time would serialise
    six multi-hour shards. The value must therefore be present, integral, and
    strictly between 1 and the matrix size — the two ends that mean "no bound"
    and "serial" are both wrong answers here.
    """
    strategy = job.get("strategy") or {}
    bound = strategy.get("max-parallel")
    if not isinstance(bound, int) or isinstance(bound, bool):
        raise AssertionError(
            "event-integrity-long must set an integer strategy.max-parallel: without "
            "it all six shards run at once and contend for the shared disk, found "
            "{!r}".format(bound))
    matrix = strategy.get("matrix") or {}
    combos = len(matrix.get("seed") or []) * len(matrix.get("window") or [])
    if not 1 < bound < combos:
        raise AssertionError(
            "event-integrity-long max-parallel={} is not a concurrency bound over {} "
            "shards".format(bound, combos))


def assert_generation_logs_inside_upload(job, run, env):
    """The run directory the child logs into must sit inside the uploaded tree.

    The durable load scan counts (`tagent: durable load scan prefix=... keys=N`)
    are written by the host CHILD processes into <run dir>/logs/genNN.log. If the
    run directory is left at the default TMPDIR path, the uploaded artifact holds
    a verdict whose inputs stayed on the runner, and a shard's restart history is
    no longer provable from its evidence.
    """
    uploads = [step for step in job_steps(job)
               if str(step.get("uses", "")).startswith("actions/upload-artifact")]
    if len(uploads) != 1:
        raise AssertionError("event-integrity-long must upload exactly one artifact")
    upload_path = str((uploads[0].get("with") or {}).get("path") or "")
    if not upload_path:
        raise AssertionError("event-integrity-long artifact declares no path")
    out_dir = "${{ runner.temp }}/event-long/seed-${{ matrix.seed }}-window-${{ matrix.window }}"
    if upload_path.rstrip("/") != out_dir:
        raise AssertionError(
            "the long artifact path must be the shard's own out directory, found "
            "{!r}".format(upload_path))
    logs_dir = out_dir + "/generations"
    flag = '--generation-logs "$RUNNER_TEMP/event-long/seed-$SEED-window-$WINDOW/generations"'
    if flag not in run:
        raise AssertionError(
            "the long command must judge the shard's generation logs through {!r}".format(flag))
    expected_env = ("${{ runner.temp }}/event-long/seed-${{ matrix.seed }}-window-"
                    "${{ matrix.window }}/generations")
    if env.get("TAGENT_CALIBRATION_RUN_DIR") != expected_env:
        raise AssertionError(
            "TAGENT_CALIBRATION_RUN_DIR must point at the same directory the runner "
            "reads, inside the uploaded tree, found {!r}".format(
                env.get("TAGENT_CALIBRATION_RUN_DIR")))


def assert_long_matrix(workflow):
    long_job = ci_jobs(workflow)["event-integrity-long"]
    strategy = long_job.get("strategy") or {}
    if strategy.get("fail-fast") is not False:
        raise AssertionError("event-integrity-long must keep fail-fast: false")
    matrix = strategy.get("matrix") or {}
    if matrix.get("seed") != [1, 7, 42]:
        raise AssertionError(
            "long matrix seeds must be exactly [1, 7, 42], found {!r}".format(matrix.get("seed")))
    if matrix.get("window") != [256, 32768]:
        raise AssertionError(
            "long matrix windows must be exactly [256, 32768], found {!r}".format(matrix.get("window")))
    combos = {(seed, window) for seed in matrix["seed"] for window in matrix["window"]}
    if len(combos) != 6:
        raise AssertionError("the long matrix must enumerate six shards, found {}".format(len(combos)))


def assert_event_jobs_have_no_skip_hatch(workflow, text):
    jobs = ci_jobs(workflow)
    on = on_block(workflow) or {}
    pull_request = on.get("pull_request")
    if isinstance(pull_request, dict):
        for key in ("paths", "paths-ignore"):
            if key in pull_request:
                raise AssertionError(
                    "pull_request must not be narrowed by {}: an event job that can "
                    "be skipped is a silent hole".format(key))
    push = on.get("push") or {}
    if isinstance(push, dict):
        for key in ("paths", "paths-ignore"):
            if key in push:
                raise AssertionError("push must not be narrowed by {}".format(key))
        branches = [str(branch) for branch in push.get("branches") or []]
        for branch in ("main", "dev"):
            if branch not in branches:
                raise AssertionError("push.branches is missing {!r}".format(branch))
    for name in EVENT_PRODUCER_JOBS:
        job = jobs[name]
        if job.get("if"):
            raise AssertionError("{} must not carry a job-level if: {!r}".format(
                name, job.get("if")))
        if job.get("continue-on-error") not in (None, False):
            raise AssertionError("{} must not set continue-on-error".format(name))
        for step in job_steps(job):
            if step.get("continue-on-error") not in (None, False):
                raise AssertionError("{} step {!r} must not set continue-on-error".format(
                    name, step.get("name")))
        if "secrets." in json.dumps(job, ensure_ascii=False):
            raise AssertionError(
                "{} must not gate on credentials: no secrets in the event jobs".format(name))
    for line in text.splitlines():
        code = line.split("#", 1)[0].strip()
        if code.startswith("continue-on-error:"):
            raise AssertionError("ci.yml must never set continue-on-error")
    for needle in ("paths:", "paths-ignore"):
        if needle in text:
            raise AssertionError(
                "ci.yml must not carry a path filter ({!r}): the event jobs run on "
                "every pull request".format(needle))


def event_upload_steps(job):
    return [step for step in job_steps(job)
            if str(step.get("uses", "")).startswith("actions/upload-artifact")]


def assert_required_always_needs_all_three(workflow):
    required = ci_jobs(workflow).get("event-integrity-required")
    if required is None:
        raise AssertionError("ci.yml is missing the event-integrity-required job")
    if required.get("if") != "always()":
        raise AssertionError(
            "event-integrity-required must run with if: always(): with success() a "
            "failed upstream would skip the summary, and GitHub renders a skipped "
            "required check as green")
    needs = required.get("needs") or []
    if isinstance(needs, str):
        needs = [needs]
    if sorted(needs) != sorted(EVENT_PRODUCER_JOBS):
        raise AssertionError(
            "event-integrity-required needs must be exactly the three producers, "
            "found {!r}".format(needs))


def assert_ci_references_only_live_gates(workflow, text):
    """Every job and every script ci.yml names exists in this tree.

    03.302 deleted the archive process gate together with the script that carried
    it. A job put back, a `needs` left pointing at the deleted job, or a chain
    step still invoking the removed script each reads as a working gate while
    running nothing. Both halves are structural rather than name-based: they
    cannot be satisfied by renaming a job or a script, only by making every
    reference resolve.
    """
    jobs = ci_jobs(workflow)
    for name, job in jobs.items():
        needs = job.get("needs") or []
        if isinstance(needs, str):
            needs = [needs]
        waiting_on = [need for need in needs if need not in jobs]
        if waiting_on:
            raise AssertionError(
                "{} needs job(s) this workflow does not declare: {}: a dependency on "
                "a deleted gate never runs and never reports".format(name, waiting_on))
    for token in sorted(set(re.findall(r"scripts/[A-Za-z0-9_./-]+\.(?:sh|py)", text))):
        if not (REPO / token).exists():
            raise AssertionError(
                "ci.yml invokes {!r}, which this tree does not hold: a step citing a "
                "missing gate script proves nothing about the tree".format(token))


def assert_retained_gates_stay_wired(workflow, text):
    """The gates 03.302 kept are still reached from CI.

    The lint job runs the one chain script with no skip flag and no narrowing
    argument, so every retained checker inside it is reached; the event
    mutation producer it used to feed still runs the full registry, and the
    required aggregate still needs exactly the three producers.
    """
    jobs = ci_jobs(workflow)
    lint = step_with(jobs["test"], "scripts/lint.sh")
    lint_run = (lint.get("run") or "").strip()
    if lint_run != "bash scripts/lint.sh":
        raise AssertionError(
            "the lint job must run the retained gate chain unchanged, found "
            "{!r}: a skip or --only argument would drop gates this job is the "
            "only witness for".format(lint_run))
    if lint.get("env"):
        raise AssertionError(
            "the lint step must not carry an evidence directory: no retained "
            "gate reads run products, found {!r}".format(lint.get("env")))
    mutation_run = run_with(jobs["event-integrity-mutations"],
                            "check_event_integrity_mutations.py")
    for needle in ("--all", "--json",
                   '--out "$RUNNER_TEMP/event-integrity-mutations"'):
        if needle not in mutation_run:
            raise AssertionError(
                "event-integrity-mutations command is missing {!r}: {!r}".format(
                    needle, mutation_run))
    assert_required_always_needs_all_three(workflow)
    if "bash scripts/lint.sh" not in text:
        raise AssertionError("ci.yml no longer calls the lint gate chain at all")


def assert_required_download_covers_producer_artifacts(workflow):
    """Every producer artifact must land inside the summary's download glob."""
    required = ci_jobs(workflow)["event-integrity-required"]
    downloads = [step for step in job_steps(required)
                 if str(step.get("uses", "")).startswith("actions/download-artifact")]
    if len(downloads) != 1:
        raise AssertionError("event-integrity-required must download the event artifacts")
    pattern = (downloads[0].get("with") or {}).get("pattern")
    if pattern != "event-integrity-*":
        raise AssertionError("required must download by the fixed artifact pattern")
    names = []
    for job_name in EVENT_PRODUCER_JOBS:
        for step in event_upload_steps(ci_jobs(workflow)[job_name]):
            artifact = str((step.get("with") or {}).get("name", ""))
            if not fnmatch.fnmatchcase(artifact, pattern):
                raise AssertionError(
                    "{} artifact {!r} does not match the required download pattern "
                    "{!r}: the summary would silently miss it".format(
                        job_name, artifact, pattern))
            if artifact in names:
                raise AssertionError(
                    "two producers upload the same artifact {!r}".format(artifact))
            names.append(artifact)
    if not names:
        raise AssertionError("the event producers upload no evidence artifact at all")
    return downloads[0]


def assert_required_skeleton(workflow):
    """The summary job: always(), three producers, one bundle engine, one report."""
    required = ci_jobs(workflow)["event-integrity-required"]
    assert_required_always_needs_all_three(workflow)
    download = assert_required_download_covers_producer_artifacts(workflow)
    if download.get("if") != "always()":
        raise AssertionError(
            "the evidence download must run with if: always(): the summary has to "
            "report which artifact is missing when an upstream job failed")
    download_with = download.get("with") or {}
    if download_with.get("path") != "${{ runner.temp }}/bundle":
        raise AssertionError("required must download into runner.temp/bundle")
    if download_with.get("merge-multiple") is not False:
        raise AssertionError(
            "required must keep one directory per artifact (merge-multiple: false): "
            "a merge overwrites the same-named evidence.json across shards")

    checkers = [step for step in job_steps(required)
                if "check_runtime_evidence.py" in (step.get("run") or "")]
    if len(checkers) != 1:
        raise AssertionError(
            "event-integrity-required must run exactly one evidence checker, found "
            "{}".format(len(checkers)))
    checker = checkers[0]
    if checker.get("if") != "always()":
        raise AssertionError("the bundle check must run with if: always()")
    bundle_run = checker.get("run") or ""
    for needle in ('--bundle "$RUNNER_TEMP/bundle"', "--contract " + EVENT_CONTRACT, "--json"):
        if needle not in bundle_run:
            raise AssertionError(
                "required bundle check is missing {!r}: {!r}".format(needle, bundle_run))
    # One engine: the summary consumes the bundle, it never re-derives the matrix
    # or the fingerprints in shell (that would be a second parser).
    for step in job_steps(required):
        body = step.get("run") or ""
        for forbidden in ("jq ", "run_runtime_scenarios.py",
                          "check_event_integrity_mutations.py", "--evidence"):
            if forbidden in body:
                raise AssertionError(
                    "the required job must consume the bundle through the one "
                    "checker, not {!r}: a second rule set is a second parser".format(
                        forbidden))

    results = step_with(required, "SHORT_RESULT")
    results_env = results.get("env") or {}
    expected_env = {
        "SHORT_RESULT": "${{ needs.event-integrity-short.result }}",
        "LONG_RESULT": "${{ needs.event-integrity-long.result }}",
        "MUTATIONS_RESULT": "${{ needs.event-integrity-mutations.result }}",
    }
    for key, value in expected_env.items():
        if results_env.get(key) != value:
            raise AssertionError(
                "required must pass the upstream result through env ({}) instead of "
                "interpolating it into a quoted shell argument".format(key))
    results_run = results.get("run") or ""
    for key in expected_env:
        if 'test "${}" = "success"'.format(key) not in results_run:
            raise AssertionError(
                "required must fail unless {} is success (cancelled/skipped are not)".format(key))
    assert_single_artifact_upload("event-integrity-required", required,
                                  "event-gate-required-report", "${{ runner.temp }}/bundle")
    # The required report must live outside the `event-integrity-*` glob it
    # downloads: a job re-run would otherwise pull its own previous bundle back
    # in and duplicate every evidence file.
    report_name = [step for step in job_steps(required)
                   if str(step.get("uses", "")).startswith("actions/upload-artifact")][0]
    if str((report_name.get("with") or {}).get("name", "")).startswith("event-integrity-"):
        raise AssertionError(
            "the required report artifact must not match the event-integrity-* "
            "download pattern: it would feed its own bundle back on a re-run")


def assert_race_covers_affected_packages(workflow):
    race = ci_jobs(workflow)["race"]
    command = run_with(race, "race_check.sh")
    if "--shard" not in command:
        raise AssertionError("the race matrix must invoke race_check.sh with --shard")
    result = subprocess.run(
        ["bash", str(RACE_SCRIPT), "--shard-union-check"],
        cwd=REPO, text=True, capture_output=True, check=False)
    if result.returncode != 0:
        raise AssertionError("race shard union check failed: {}".format(result.stderr.strip()))
    patterns = {line.strip() for line in result.stdout.splitlines() if line.strip().startswith(".")}
    missing = [package for package in RACE_PACKAGES if package not in patterns]
    if missing:
        raise AssertionError(
            "race package set is missing {}: the set is mapped from every modified "
            "product package and formal test package, not just host/history".format(missing))


# The no-Go-files skip is pinned as script text because it is a behaviour of the
# gate ci.yml calls, not of the workflow itself: the declared set opens with `.`,
# the module root carries no Go files (the composition root is its own directory),
# and `go test -race .` answers `[setup failed]` beside "no Go files", which the
# classifier can only report as a plain failure. The needles keep the skip exactly
# as narrow as the fix made it — the exact go list answer is skipped, a misspelt
# package still fails the job, and a set that keeps no package is refused rather
# than passing vacuously.
RACE_SKIP_NEEDLES = (
    'if out=$(go list "$pattern" 2>&1); then',
    '[[ "$out" == *"no Go files in "* ]]',
    'the directory carries no Go files',
    'no package in the declared set carries Go files',
)


def assert_race_skip_is_narrow(script):
    for needle in RACE_SKIP_NEEDLES:
        if needle not in script:
            raise AssertionError(
                "race_check.sh no longer skips the no-Go-files entry ({!r} is gone): "
                "ci.yml declares `.` in the race set, so the whole job would fail with "
                "`[setup failed]`, and a blanket skip would hide a misspelt package's "
                "failure or pass a set that proves nothing".format(needle))


def assert_soak_command(workflow):
    soak = ci_jobs(workflow)["soak"]
    if soak.get("if") != "github.event_name == 'workflow_dispatch'":
        raise AssertionError("soak must stay a manual workflow_dispatch job")
    command = run_with(soak, "TestSoakContinuity")
    for needle in ("go -C . test ./tests/integration/host",
                   "-run '^TestSoakContinuity$'", "-count=1",
                   "-rounds=30", "-events-per-round=30"):
        if needle not in command:
            raise AssertionError("soak command is missing {!r}: {!r}".format(needle, command))
    if "TestSoak_Continuity" in command or re.search(r"\./tests/(\s|$)", command):
        raise AssertionError(
            "soak must not point at the non-existent ./tests package or "
            "TestSoak_Continuity: {!r}".format(command))
    names = set()
    for path in sorted((REPO / "tests" / "integration" / "host").glob("*_test.go")):
        names.update(re.findall(r"^func (Test\w+)\(", path.read_text(encoding="utf-8"),
                                re.MULTILINE))
    match = re.search(r"-run '\^(\w+)\$'", command)
    if not match:
        raise AssertionError("soak command carries no anchored -run selector: {!r}".format(command))
    if match.group(1) not in names:
        raise AssertionError(
            "soak selector {!r} matches no test in tests/integration/host".format(match.group(1)))


def go_version(job, job_name):
    setups = [step for step in job_steps(job)
              if str(step.get("uses", "")).startswith("actions/setup-go")]
    if len(setups) != 1:
        raise AssertionError(
            "{} must set up Go exactly once, found {}".format(job_name, len(setups)))
    version = (setups[0].get("with") or {}).get("go-version")
    if not version:
        raise AssertionError("{} pins no Go version".format(job_name))
    return version


def smoke_test_names():
    names = set()
    for path in sorted(SMOKE_TEST_DIR.glob("*_test.go")):
        names.update(re.findall(r"^func (Test\w+)\(",
                                path.read_text(encoding="utf-8"), re.MULTILINE))
    return names


def symptom_selector(run):
    match = re.search(r"-run '(\^[^']*)'", run)
    if not match:
        raise AssertionError(
            "the symptom command carries no anchored prefix selector: {!r}".format(run))
    return match.group(1)


def assert_symptom_job(workflow):
    """The symptom gate: unconditional, prefix-selected, evidence on failure.

    The three anchors cannot join the v2 contract (their absence from the
    archived task graph's registry is exactly what the contract cross-checks),
    so this job is their only automatic witness. Deleting it, narrowing the
    selector so one anchor silently drops out, or giving it any skip hatch must
    all fail here.
    """
    jobs = ci_jobs(workflow)
    job = jobs.get(SYMPTOM_JOB)
    if job is None:
        raise AssertionError(
            "ci.yml is missing the {} job: the symptom anchors would then "
            "have no unconditional gate".format(SYMPTOM_JOB))
    if job.get("runs-on") != "ubuntu-latest":
        raise AssertionError("{} must run on ubuntu-latest".format(SYMPTOM_JOB))
    if job.get("if"):
        raise AssertionError(
            "{} must not carry a job-level if: {!r}: a skipped symptom job is a "
            "silent hole in the user-voice proof".format(SYMPTOM_JOB, job.get("if")))
    if job.get("continue-on-error") not in (None, False):
        raise AssertionError("{} must not set continue-on-error".format(SYMPTOM_JOB))
    budget = job.get("timeout-minutes")
    if not isinstance(budget, int) or isinstance(budget, bool) or not 1 <= budget <= 30:
        raise AssertionError(
            "{} timeout-minutes must be a measured budget between 1 and 30, "
            "found {!r}".format(SYMPTOM_JOB, budget))
    if go_version(job, SYMPTOM_JOB) != go_version(jobs["test"], "test"):
        raise AssertionError(
            "{} must pin the same Go version as the pre-existing jobs: a smoke "
            "anchor proven on one toolchain is not proven on another".format(SYMPTOM_JOB))
    if "secrets." in json.dumps(job, ensure_ascii=False):
        raise AssertionError(
            "{} must not gate on credentials: the smoke suite is mocked".format(SYMPTOM_JOB))
    for step in job_steps(job):
        if step.get("continue-on-error") not in (None, False):
            raise AssertionError("{} step {!r} must not set continue-on-error".format(
                SYMPTOM_JOB, step.get("name")))
    # exec/async cases skip without tmux; the job would then be green while the
    # anchors never ran.
    if not any("install -y tmux" in (step.get("run") or "")
               for step in job_steps(job)):
        raise AssertionError(
            "{} must install tmux: without it the exec/async cases skip and the "
            "symptom anchors prove nothing".format(SYMPTOM_JOB))
    required = jobs.get("event-integrity-required") or {}
    needs = required.get("needs") or []
    if isinstance(needs, str):
        needs = [needs]
    if SYMPTOM_JOB in needs:
        raise AssertionError(
            "{} must stay a gate of its own: the event summary consumes the three "
            "producers' evidence through the bundle checker, and a smoke job's "
            "log is not part of that evidence schema".format(SYMPTOM_JOB))

    run = run_with(job, SYMPTOM_MODULE)
    for needle in ("-tags smoke", "-count=1", "-timeout 600s",
                   "-run '^" + SYMPTOM_PREFIX + "'"):
        if needle not in run:
            raise AssertionError(
                "{} command is missing {!r}: {!r}".format(SYMPTOM_JOB, needle, run))
    seconds = int(re.search(r"-timeout (\d+)s", run).group(1))
    if seconds <= 0 or seconds >= budget * 60:
        raise AssertionError(
            "{} must bound the go test process inside the job's timeout-minutes "
            "({}s vs {}m)".format(SYMPTOM_JOB, seconds, budget))
    if 'E="$RUNNER_TEMP/symptom"' not in run:
        raise AssertionError(
            "{} must write its evidence outside the repository, under "
            "$RUNNER_TEMP/symptom: {!r}".format(SYMPTOM_JOB, run))

    # The selector is a prefix, not an enumeration: prove it hits every pinned
    # anchor and nothing else, so neither a shrunken -run nor a widened one can
    # drift the job's meaning.
    selector = symptom_selector(run)
    pattern = re.compile(selector)
    names = smoke_test_names()
    parents = sorted(name for name in names if name.startswith(SYMPTOM_PREFIX))
    if parents != sorted(SYMPTOM_PARENTS):
        raise AssertionError(
            "the wechat-bot module must hold exactly the pinned symptom anchors, "
            "found {}".format(parents))
    missed = [name for name in parents if not pattern.search(name)]
    if missed:
        raise AssertionError(
            "the symptom selector {!r} misses {}".format(selector, missed))
    overtaken = sorted(name for name in names
                       if name not in parents and pattern.search(name))
    if overtaken:
        raise AssertionError(
            "the symptom selector {!r} also selects non-symptom tests {}: the job "
            "would run unrelated smoke work under a symptom name".format(
                selector, overtaken))

    assert_single_artifact_upload(SYMPTOM_JOB, job, SYMPTOM_ARTIFACT, SYMPTOM_EVIDENCE_DIR)
    upload = [step for step in job_steps(job)
              if str(step.get("uses", "")).startswith("actions/upload-artifact")][0]
    if (upload.get("with") or {}).get("if-no-files-found") != "error":
        raise AssertionError(
            "{} must fail when it produced no evidence, not pass quietly".format(
                SYMPTOM_JOB))
    if fnmatch.fnmatchcase(SYMPTOM_ARTIFACT, "event-integrity-*"):
        raise AssertionError(
            "the symptom artifact must stay outside the event-integrity-* download "
            "glob: the summary has no schema for it and would mix bundles")


def preflight_step_sections(text):
    parts = re.split(r'^step "([^"]+)"$', text, flags=re.MULTILINE)
    if len(parts) < 3:
        raise AssertionError("preflight.sh declares no step sections")
    return {name: body for name, body in zip(parts[1::2], parts[2::2])}


def assert_preflight_default_event_entry(text):
    sections = preflight_step_sections(text)
    for name, keywords in PREFLIGHT_EVENT_STEPS:
        body = sections.get(name)
        if body is None:
            raise AssertionError("preflight.sh has no {!r} step".format(name))
        for keyword in keywords:
            if keyword not in body:
                raise AssertionError(
                    "preflight step {!r} is missing {!r}: {!r}".format(name, keyword, body))
    long_body = sections["event integrity long"]
    # The preflight long scope runs the same six (seed, window) combinations the
    # CI matrix judges: a local chain that ran one seed could not make the claim
    # the shard set exists for, and the narrowing was invisible until read.
    for needle in ("for seed in 1 7 42", "for window in 256 32768"):
        if needle not in long_body:
            raise AssertionError(
                "preflight must run the six-shard matrix through {!r}".format(needle))

    # The event entry runs by default; --skip-event-long may skip long shards.
    # Opt-in switches (EVENT_LONG_OPTIN etc.) are forbidden.
    index = text.find('step "event integrity short"')
    if index < 0:
        raise AssertionError("preflight.sh has no event integrity short entry")
    # Check that event-long is not behind an opt-in condition
    long_idx = text.find('step "event integrity long"')
    if long_idx < 0:
        raise AssertionError("preflight.sh has no event integrity long entry")
    before_long = text[:long_idx]
    if "OPTIN" in before_long[-200:] or "opt_in" in before_long[-200:].lower():
        raise AssertionError("the event-long entry must not be behind an opt-in switch")

    flags = set(re.findall(r"^\s*(--[a-z0-9-]+)\)", text, re.MULTILINE))
    if not flags <= {"--skip-smoke", "--skip-event-long"}:
        raise AssertionError(
            "preflight.sh must accept only --skip-smoke and --skip-event-long, found {}: an opt-in long "
            "switch leaves the default run incomplete".format(sorted(flags)))
    if "不具备完整 MR 等价证据" not in text:
        raise AssertionError(
            "--skip-smoke must print that the run is not full MR-equivalent evidence")


class CiWorkflowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = CI_WORKFLOW.read_text(encoding="utf-8")
        cls.workflow = yaml.safe_load(cls.text)
        cls.preflight = PREFLIGHT.read_text(encoding="utf-8")

    def test_ci_workflow_parses(self):
        self.assertTrue(CI_WORKFLOW.is_file(), "ci.yml is missing")
        self.assertIsInstance(self.workflow, dict)
        self.assertIn("jobs", self.workflow)

    def test_event_producer_jobs_present_with_contract_commands(self):
        assert_event_producer_jobs(self.workflow)

    def test_long_matrix_is_three_seeds_by_two_windows(self):
        assert_long_matrix(self.workflow)

    def test_event_jobs_have_no_skip_hatch(self):
        assert_event_jobs_have_no_skip_hatch(self.workflow, self.text)

    def test_required_skeleton_needs_three_producers_and_bundle(self):
        assert_required_skeleton(self.workflow)

    def test_required_always_needs_all_three(self):
        assert_required_always_needs_all_three(self.workflow)
        required = ci_jobs(self.workflow)["event-integrity-required"]
        self.assertEqual(required.get("if"), "always()")
        self.assertEqual(sorted(required.get("needs") or []),
                         sorted(EVENT_PRODUCER_JOBS))

    def test_ci_references_only_live_gates_and_retained_gates_wired(self):
        assert_ci_references_only_live_gates(self.workflow, self.text)
        assert_retained_gates_stay_wired(self.workflow, self.text)

    def test_negative_control_dangling_gate_reference_or_narrowed_lint_turns_red(self):
        # The bite proof for the deletion: a job running the removed script, a
        # dependency left on the removed job, or a narrowed lint invocation so a
        # retained gate is skipped must each fail here.
        restored = copy.deepcopy(self.workflow)
        restored["jobs"]["deleted-process-gate"] = {
            "runs-on": "ubuntu-latest",
            "steps": [{"name": "Archive candidate check",
                       "run": "bash scripts/gates/deleted-process-gate.sh --commit HEAD"}],
        }
        with self.assertRaises(AssertionError,
                               msg="a job running a missing gate script must fail"):
            assert_ci_references_only_live_gates(restored, yaml.safe_dump(restored))
        waiting = copy.deepcopy(self.workflow)
        waiting["jobs"]["test"]["needs"] = ["deleted-process-gate"]
        with self.assertRaises(AssertionError,
                               msg="a dependency on a deleted job must fail"):
            assert_ci_references_only_live_gates(waiting, self.text)
        narrowed = copy.deepcopy(self.workflow)
        step_with(narrowed["jobs"]["test"], "scripts/lint.sh")["run"] = (
            "bash scripts/lint.sh --only policy")
        with self.assertRaises(AssertionError, msg="a narrowed lint run must fail"):
            assert_retained_gates_stay_wired(narrowed, self.text)
        skipped = copy.deepcopy(self.workflow)
        step_with(skipped["jobs"]["test"], "scripts/lint.sh")["run"] = (
            "bash scripts/lint.sh --skip-gates")
        with self.assertRaises(AssertionError, msg="a skip flag must fail"):
            assert_retained_gates_stay_wired(skipped, self.text)

    def test_required_downloads_and_uses_same_checker(self):
        download = assert_required_download_covers_producer_artifacts(self.workflow)
        download_with = download.get("with") or {}
        self.assertEqual(download_with.get("pattern"), "event-integrity-*")
        self.assertEqual(download_with.get("path"), "${{ runner.temp }}/bundle")
        self.assertIs(download_with.get("merge-multiple"), False,
                      "shard evidence must keep its own directory")
        required = ci_jobs(self.workflow)["event-integrity-required"]
        checker = run_with(required, "check_runtime_evidence.py")
        self.assertIn('--bundle "$RUNNER_TEMP/bundle"', checker)
        self.assertIn("--contract " + EVENT_CONTRACT, checker)
        self.assertIn("--json", checker)
        # The producers write evidence against the same frozen contract the
        # summary checks it against; two contracts would be two truths.
        for job_name in EVENT_PRODUCER_JOBS:
            for step in job_steps(ci_jobs(self.workflow)[job_name]):
                body = step.get("run") or ""
                if "--contract" in body:
                    self.assertIn("--contract " + EVENT_CONTRACT, body,
                                  "{} uses a different contract".format(job_name))
        # And the summary never grows a second engine of its own.
        for step in job_steps(required):
            body = step.get("run") or ""
            for forbidden in ("jq ", "run_runtime_scenarios.py", "--evidence"):
                self.assertNotIn(forbidden, body,
                                 "the summary must delegate to --bundle, not {!r}".format(
                                     forbidden))

    def test_all_artifacts_uploaded_on_failure(self):
        for job_name in EVENT_JOBS:
            uploads = event_upload_steps(ci_jobs(self.workflow)[job_name])
            self.assertTrue(uploads, "{} uploads no artifact at all".format(job_name))
            for step in uploads:
                self.assertEqual(
                    step.get("if"), "always()",
                    "{} artifact {!r} must upload with if: always(): a failed run "
                    "keeps the evidence that explains the failure".format(
                        job_name, (step.get("with") or {}).get("name")))
                path = str((step.get("with") or {}).get("path", ""))
                self.assertTrue(
                    path.startswith("${{ runner.temp }}"),
                    "{} must upload from runner.temp, never the repository: {!r}".format(
                        job_name, path))
        for job_name in EVENT_PRODUCER_JOBS:
            for step in event_upload_steps(ci_jobs(self.workflow)[job_name]):
                self.assertEqual(
                    (step.get("with") or {}).get("if-no-files-found"), "error",
                    "{} produced no evidence: that must fail, not pass quietly".format(
                        job_name))

    def test_required_is_event_summary_not_replacement_for_old_jobs(self):
        jobs = ci_jobs(self.workflow)
        for name in LEGACY_JOBS:
            self.assertIn(name, jobs,
                          "the event summary must not replace the pre-existing check {!r}"
                          .format(name))
        required = jobs["event-integrity-required"]
        needs = required.get("needs") or []
        if isinstance(needs, str):
            needs = [needs]
        self.assertEqual(sorted(needs), sorted(EVENT_PRODUCER_JOBS),
                         "required aggregates the three event producers only")
        for name in LEGACY_JOBS:
            legacy_needs = jobs[name].get("needs") or []
            if isinstance(legacy_needs, str):
                legacy_needs = [legacy_needs]
            self.assertNotIn("event-integrity-required", legacy_needs,
                             "no pre-existing job may depend on the new summary")
        # The stable names are what branch protection points at: a renamed job
        # silently drops out of the protected set.
        for name in EVENT_JOBS:
            self.assertIn(name, jobs, "the stable event job name {!r} is missing".format(name))

    def test_no_expression_interpolated_into_quoted_shell_arg(self):
        # '${{ ... }}' inside single quotes lets a crafted input break out of the
        # shell quoting; inputs must reach the command via env instead.
        self.assertNotRegex(self.text, r"'\$\{\{[^}]*\}\}'")

    def test_race_covers_all_modified_test_packages(self):
        assert_race_covers_affected_packages(self.workflow)

    def test_soak_command_matches_real_test(self):
        assert_soak_command(self.workflow)

    def test_symptom_job_runs_the_three_anchors_unconditionally(self):
        assert_symptom_job(self.workflow)
        jobs = ci_jobs(self.workflow)
        self.assertNotIn(SYMPTOM_JOB, jobs["event-integrity-required"].get("needs") or [],
                         "the symptom job stays a separate gate")

    def test_negative_control_removing_symptom_job_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        del mutated["jobs"][SYMPTOM_JOB]
        with self.assertRaises(AssertionError):
            assert_symptom_job(mutated)

    def test_negative_control_symptom_skip_hatches_turn_check_red(self):
        job_if = copy.deepcopy(self.workflow)
        job_if["jobs"][SYMPTOM_JOB]["if"] = "success()"
        step_hatch = copy.deepcopy(self.workflow)
        step_with(step_hatch["jobs"][SYMPTOM_JOB], SYMPTOM_MODULE)["continue-on-error"] = True
        job_hatch = copy.deepcopy(self.workflow)
        job_hatch["jobs"][SYMPTOM_JOB]["continue-on-error"] = True
        for label, mutated in (("job-level if", job_if),
                               ("step continue-on-error", step_hatch),
                               ("job continue-on-error", job_hatch)):
            with self.subTest(mutation=label):
                with self.assertRaises(AssertionError):
                    assert_symptom_job(mutated)

    def test_negative_control_narrowing_symptom_selector_turns_check_red(self):
        for replacement in ("-run '^TestLocalSmokeSymptomAcceptedSilent$'",
                            "-run '^TestLocalSmoke'"):
            mutated = copy.deepcopy(self.workflow)
            step = step_with(mutated["jobs"][SYMPTOM_JOB], SYMPTOM_MODULE)
            step["run"] = re.sub(r"-run '\^[^']*'", replacement, step["run"])
            with self.subTest(replacement=replacement):
                with self.assertRaises(AssertionError):
                    assert_symptom_job(mutated)

    def test_negative_control_symptom_budget_toolchain_and_evidence_drift_turns_check_red(self):
        dropped = copy.deepcopy(self.workflow)
        step = step_with(dropped["jobs"][SYMPTOM_JOB], SYMPTOM_MODULE)
        step["run"] = step["run"].replace(" -timeout 600s", "")
        with self.assertRaises(AssertionError):
            assert_symptom_job(dropped)
        bloated = copy.deepcopy(self.workflow)
        bloated["jobs"][SYMPTOM_JOB]["timeout-minutes"] = 45
        with self.assertRaises(AssertionError):
            assert_symptom_job(bloated)
        drifted = copy.deepcopy(self.workflow)
        setup = [step for step in job_steps(drifted["jobs"][SYMPTOM_JOB])
                 if str(step.get("uses", "")).startswith("actions/setup-go")][0]
        setup["with"]["go-version"] = "1.25"
        with self.assertRaises(AssertionError):
            assert_symptom_job(drifted)
        skipped = copy.deepcopy(self.workflow)
        skipped["jobs"][SYMPTOM_JOB]["steps"] = [
            step for step in job_steps(skipped["jobs"][SYMPTOM_JOB])
            if "tmux" not in (step.get("run") or "")]
        with self.assertRaises(AssertionError):
            assert_symptom_job(skipped)
        lost = copy.deepcopy(self.workflow)
        for step in job_steps(lost["jobs"][SYMPTOM_JOB]):
            if str(step.get("uses", "")).startswith("actions/upload-artifact"):
                step["if"] = "success()"
        with self.assertRaises(AssertionError):
            assert_symptom_job(lost)

    def test_preflight_runs_event_short_long_mutations_by_default(self):
        assert_preflight_default_event_entry(self.preflight)

    def test_negative_control_removing_event_job_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        del mutated["jobs"]["event-integrity-mutations"]
        with self.assertRaises(AssertionError):
            assert_event_producer_jobs(mutated)

    def test_negative_control_adding_path_filter_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        on_block(mutated)["pull_request"] = {"paths": ["docs/**"]}
        with self.assertRaises(AssertionError):
            assert_event_jobs_have_no_skip_hatch(mutated, self.text)

    def test_negative_control_continue_on_error_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        mutated["jobs"]["event-integrity-short"]["continue-on-error"] = True
        with self.assertRaises(AssertionError):
            assert_event_jobs_have_no_skip_hatch(mutated, self.text)

    def test_negative_control_single_count_amplification_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        step = step_with(mutated["jobs"]["event-integrity-short"], "run_runtime_scenarios.py")
        self.assertIn('--repeat-index "$REPEAT_INDEX"', step["run"])
        # Keep the single-round binding and add a count amplification beside it:
        # the no-count rule alone must catch the mutation.
        step["run"] = step["run"] + " -count=10"
        with self.assertRaises(AssertionError):
            assert_event_producer_jobs(mutated)

    def test_negative_control_race_set_shrunk_to_host_history_turns_check_red(self):
        mutated = copy.deepcopy(self.workflow)
        step = step_with(mutated["jobs"]["race"], "race_check.sh")
        step["run"] = ("".join(["./scripts/race_check.sh . ",
                                "./tests/integration/host/... ",
                                "./tests/integration/history/..."]))
        with self.assertRaises(AssertionError):
            assert_race_covers_affected_packages(mutated)

    def test_race_script_skips_the_no_go_files_root_entry(self):
        assert_race_skip_is_narrow(RACE_SCRIPT.read_text(encoding="utf-8"))
        # `.` stays declared in the workflow set; the script turns that entry into a
        # printed skip instead of a red job, so the detection surface is unchanged.
        self.assertIn(".", RACE_PACKAGES)

    def test_negative_control_widening_or_dropping_the_skip_turns_check_red(self):
        script = RACE_SCRIPT.read_text(encoding="utf-8")
        for needle in RACE_SKIP_NEEDLES:
            with self.subTest(needle=needle):
                mutated = script.replace(needle, "true")
                self.assertNotEqual(mutated, script)
                with self.assertRaises(AssertionError):
                    assert_race_skip_is_narrow(mutated)
        # Dropping the no-Go-files answer entirely is the original CI bug: the root
        # entry must be skippABLE, so its disappearance has to turn this red too.
        dropped = script.replace('no Go files in ', 'none')
        self.assertNotEqual(dropped, script)
        with self.assertRaises(AssertionError):
            assert_race_skip_is_narrow(dropped)

    def test_negative_control_preflight_opt_in_long_turns_check_red(self):
        guarded = self.preflight.replace(
            'step "event integrity long"',
            'if [ -n "$EVENT_LONG_OPTIN" ]; then\nstep "event integrity long"', 1)
        guarded = guarded.replace(
            'step "event integrity mutations"',
            'fi\nstep "event integrity mutations"', 1)
        self.assertNotEqual(guarded, self.preflight)
        with self.assertRaises(AssertionError):
            assert_preflight_default_event_entry(guarded)
        flagged = self.preflight.replace(
            "    --skip-smoke) skip_smoke=1; shift ;;",
            "    --skip-smoke) skip_smoke=1; shift ;;\n"
            "    --skip-long) skip_long=1; shift ;;", 1)
        self.assertNotEqual(flagged, self.preflight)
        with self.assertRaises(AssertionError):
            assert_preflight_default_event_entry(flagged)

    def test_negative_control_dropping_a_need_turns_red(self):
        mutated = copy.deepcopy(self.workflow)
        mutated["jobs"]["event-integrity-required"]["needs"] = [
            "event-integrity-short", "event-integrity-long"]
        with self.assertRaises(AssertionError):
            assert_required_skeleton(mutated)

    def test_negative_control_removing_always_turns_red(self):
        for broken in ("success()", None):
            mutated = copy.deepcopy(self.workflow)
            if broken is None:
                del mutated["jobs"]["event-integrity-required"]["if"]
            else:
                mutated["jobs"]["event-integrity-required"]["if"] = broken
            with self.subTest(broken=broken):
                with self.assertRaises(AssertionError):
                    assert_required_skeleton(mutated)

    @staticmethod
    def run_results_script(script, values):
        env = {key: value for key, value in os.environ.items()
               if key not in ("SHORT_RESULT", "LONG_RESULT", "MUTATIONS_RESULT")}
        env.update(values)
        return subprocess.run(["bash", "-c", script], env=env,
                              capture_output=True, text=True).returncode

    def test_cancelled_or_skipped_upstream_fails(self):
        # Execute the real results step instead of asserting its text: skipped,
        # cancelled, failure and an empty/missing result must all be non-zero.
        script = run_with(ci_jobs(self.workflow)["event-integrity-required"],
                          "SHORT_RESULT")
        green = {"SHORT_RESULT": "success", "LONG_RESULT": "success",
                 "MUTATIONS_RESULT": "success"}
        self.assertEqual(self.run_results_script(script, green), 0,
                         "three successful producers must pass the summary")
        for key in sorted(green):
            for value in ("skipped", "cancelled", "failure", ""):
                values = dict(green)
                values[key] = value
                with self.subTest(key=key, value=value):
                    self.assertNotEqual(self.run_results_script(script, values), 0,
                                        "{}={!r} must fail the summary".format(key, value))
            values = dict(green)
            del values[key]
            with self.subTest(key=key, value="<missing>"):
                self.assertNotEqual(self.run_results_script(script, values), 0,
                                    "a missing {} must fail the summary".format(key))

    def test_missing_artifact_or_combo_or_short_run_fails(self):
        # Artifact: a producer artifact renamed outside the download glob would
        # silently vanish from the summary.
        mutated = copy.deepcopy(self.workflow)
        upload = event_upload_steps(mutated["jobs"]["event-integrity-long"])[0]
        upload["with"]["name"] = "event-long-shard"
        with self.assertRaises(AssertionError):
            assert_required_download_covers_producer_artifacts(mutated)
        # Combination: a dropped seed shrinks the frozen six-shard matrix.
        mutated = copy.deepcopy(yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8")))
        mutated["jobs"]["event-integrity-long"]["strategy"]["matrix"]["seed"] = [1, 7]
        with self.assertRaises(AssertionError):
            assert_long_matrix(mutated)
        # Short run: one shard instead of the ten independent rounds.
        mutated = copy.deepcopy(self.workflow)
        short = mutated["jobs"]["event-integrity-short"]
        short["strategy"]["matrix"]["repeat-index"] = [1]
        with self.assertRaises(AssertionError):
            assert_event_producer_jobs(mutated)

    def test_mixed_baseline_digest_fails(self):
        # The summary carries no digest logic of its own: it hands the bundle to
        # the same checker the producers' evidence is written for. Prove that
        # engine rejects a bundle whose evidence files disagree on the baseline,
        # using the real frozen contract and a minimal evidence skeleton.
        required = ci_jobs(self.workflow)["event-integrity-required"]
        for step in job_steps(required):
            body = step.get("run") or ""
            for forbidden in ("sha256sum", "shasum", "sha256(", "jq "):
                self.assertNotIn(forbidden, body,
                                 "the summary must not recompute the baseline itself")

        contract_path = REPO / EVENT_CONTRACT
        contract = json.loads(contract_path.read_text(encoding="utf-8"))
        case = next(test for test in contract["tests"]
                    if test.get("scope") == "event-short")
        baseline = "sha256:" + hashlib.sha256(contract_path.read_bytes()).hexdigest()
        tags = sorted({tag for tag in case.get("tags") or []})
        anchors = [{"test_id": case["id"], "name": sub["name"], "status": "pass"}
                   for sub in case.get("subtests") or []
                   if isinstance(sub, dict) and sub.get("mandatory") is not False]

        def evidence(repeat_index, contract_digest):
            return {
                "schema_version": 2,
                "profile": "event-integrity",
                "run_id": str(uuid.uuid4()),
                "scope": "event-short",
                "test_ids": [case["id"]],
                "repeat_index": repeat_index,
                "repeat_total": 10,
                "contract_digest": contract_digest,
                "module_fingerprints": [{
                    "module_path": "github.com/SpellingDragon/tagent",
                    "dir": ".",
                    "revision": "0123456789abcdef0123456789abcdef01234567",
                    "content_hash": "sha256:" + "a" * 64,
                }],
                "run_config": {"seed": None, "window": None, "race": True,
                                "tags": tags},
                "go_test_exit_code": 0,
                "test_log": "test-log.jsonl",
                "test_log_sha256": "sha256:" + "b" * 64,
                "verdict": "match",
                "subtests": anchors,
            }

        with tempfile.TemporaryDirectory() as tmp:
            bundle = Path(tmp) / "bundle"
            for index, digest in enumerate((baseline, "sha256:" + "9" * 64), start=1):
                directory = bundle / "short-{}".format(index)
                directory.mkdir(parents=True)
                (directory / "evidence.json").write_text(
                    json.dumps(evidence(index, digest), ensure_ascii=False, indent=2),
                    encoding="utf-8")
            proc = subprocess.run(
                [sys.executable, str(REPO / "scripts" / "gates" / "check_runtime_evidence.py"),
                 "--bundle", str(bundle), "--contract", str(contract_path), "--json"],
                capture_output=True, text=True)
        self.assertNotEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("mixes contract digests", proc.stdout,
                      "a bundle that mixes baselines must be named, not just red")


# --- 05/5.2: stale-PR cancellation domain ----------------------------------
#
# Both product CI workflows carry exactly one workflow-level concurrency
# policy: a superseded pull_request run of the same PR is cancelled, and
# nothing else ever is. The isolation lives in the group template: the PR
# number keys the PR domain and a per-run value (github.run_id) keys every
# other event, so a push to main/dev or a merge_group proof run can never
# share a group with a PR run, let alone with another proof run.
CONTRACT_WORKFLOW_FILES = (
    ("ci.yml", CI_WORKFLOW),
    ("runtime-contracts.yml", WORKFLOW),
)

# (label, event_name, ref) for the merge-proof domain: the complete evidence a
# merge decision relies on. The simulation deliberately reuses one ref for both
# runs of each pair: the isolation must come from the group template, not from
# an assumption that GitHub happens to mint unique merge-queue refs.
PROOF_EVENT_PAIRS = (
    ("merge_group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-7-abc123"),
    ("push to main", "push", "refs/heads/main"),
    ("push to dev", "push", "refs/heads/dev"),
)


def github_event_context(workflow_name, event_name, run_id, pr_number, ref):
    # Only the context reads a group template may legally use. A property the
    # event does not carry reads as the empty string, like GitHub's context.
    event = {}
    if pr_number is not None:
        event["pull_request"] = {"number": pr_number}
    return {
        "github": {
            "workflow": workflow_name,
            "event_name": event_name,
            "event": event,
            "ref": ref,
            "run_id": run_id,
        },
    }


def render_concurrency_group(group, context, workflow_label):
    """Render the group template for a hypothetical event the way GitHub
    renders the subset the contract allows: `${{ a.b || c.d }}` over dotted
    context reads. Anything richer is rejected, not guessed: a group whose
    isolation this checker cannot evaluate is a group whose isolation nobody
    has proven."""
    def render(match):
        expr = match.group(1).strip()
        for alternative in expr.split("||"):
            alternative = alternative.strip()
            if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*",
                                alternative):
                raise AssertionError(
                    "{} concurrency group must stay a template over dotted "
                    "context reads joined by || (the subset this checker can "
                    "render), found {!r}".format(workflow_label, expr))
            value = context
            for part in alternative.split("."):
                if not isinstance(value, dict) or part not in value:
                    value = ""
                    break
                value = value[part]
            if value not in ("", None, False):
                return str(value)
        return ""
    return re.sub(r"\$\{\{([^}]*)\}\}", render, group)


def assert_pr_cancel_policy(parsed, workflow_label):
    """The structural half of the 05/5.2 contract for one workflow."""
    block = parsed.get("concurrency")
    if not isinstance(block, dict):
        raise AssertionError(
            "{} must declare a workflow-level concurrency block: without one a "
            "superseded pull-request run keeps burning runner minutes on a "
            "result nobody will read".format(workflow_label))
    cancel = block.get("cancel-in-progress")
    if cancel is not True:
        raise AssertionError(
            "{} concurrency.cancel-in-progress must be the literal true: "
            "{!r} lets stale PR runs pile up instead of being cancelled".format(
                workflow_label, cancel))
    group = block.get("group")
    if not isinstance(group, str) or "${{" not in group or "}}" not in group:
        raise AssertionError(
            "{} concurrency.group must be a template over the github context, "
            "found {!r}".format(workflow_label, group))
    for job_name, job in (parsed.get("jobs") or {}).items():
        if isinstance(job, dict) and job.get("concurrency") is not None:
            raise AssertionError(
                "{} job {!r} carries its own concurrency block: cancellation "
                "policy is workflow-level, and a per-job hatch could cancel "
                "proof work outside the checked domain".format(
                    workflow_label, job_name))


def assert_concurrency_domains_separate(parsed, workflow_label):
    """The behavioural half: render the real group for hypothetical events.

    The two runs of one PR must collide -- that collision is what makes
    cancel-in-progress kill the stale run -- while any two proof runs
    (merge_group, push to main/dev) and any PR-vs-proof pair must land in
    different groups: that is what keeps a PR push from cancelling a proof.
    """
    assert_pr_cancel_policy(parsed, workflow_label)
    group = parsed["concurrency"]["group"]
    workflow_name = str(parsed.get("name") or workflow_label)

    def domain(event_name, run_id, pr_number, ref):
        return render_concurrency_group(
            group,
            github_event_context(workflow_name, event_name, run_id,
                                 pr_number, ref),
            workflow_label)

    stale_pr_push = domain("pull_request", 101, 7, "refs/pull/7/merge")
    fresh_pr_push = domain("pull_request", 202, 7, "refs/pull/7/merge")
    other_pr = domain("pull_request", 303, 8, "refs/pull/8/merge")

    if stale_pr_push != fresh_pr_push:
        raise AssertionError(
            "{}: two runs of PR 7 must share one concurrency group -- that "
            "collision is what makes cancel-in-progress kill the stale run "
            "({!r} vs {!r})".format(workflow_label, stale_pr_push, fresh_pr_push))
    if stale_pr_push == other_pr:
        raise AssertionError(
            "{}: PR 7 and PR 8 must not share a concurrency group: "
            "cancel-in-progress would let one PR cancel another PR's runs "
            "({!r})".format(workflow_label, stale_pr_push))

    for label, event_name, ref in PROOF_EVENT_PAIRS:
        # Both runs of the pair share the ref on purpose (see
        # PROOF_EVENT_PAIRS): isolation must come from the template.
        first = domain(event_name, 404, None, ref)
        second = domain(event_name, 505, None, ref)
        if first == second:
            raise AssertionError(
                "{}: two {} runs must never share a concurrency group: "
                "cancel-in-progress would kill a complete proof run "
                "({!r})".format(workflow_label, label, first))
        for pr_domain, pr_label in ((stale_pr_push, "PR 7"),
                                    (other_pr, "PR 8")):
            if pr_domain in (first, second):
                raise AssertionError(
                    "{}: a pull_request push ({}) lands in the {} concurrency "
                    "domain ({!r}): the PR push would cancel that proof "
                    "run".format(workflow_label, pr_label, label, pr_domain))


class TestCIConcurrencySeparatesPRAndMergeProof(unittest.TestCase):
    """05/5.2: only stale pull_request work is ever cancelled.

    The class name is the anchor the plan pins. The PR domain and the
    merge-proof domain (merge_group, push to main/dev) must stay separate,
    and only the former may be cancelled in progress.
    """

    @classmethod
    def setUpClass(cls):
        cls.workflows = []
        for label, path in CONTRACT_WORKFLOW_FILES:
            text = path.read_text(encoding="utf-8")
            cls.workflows.append((label, text, yaml.safe_load(text)))

    def test_workflows_declare_pr_scoped_cancel_in_progress(self):
        # Red first: today neither workflow declares any concurrency block.
        for label, _, parsed in self.workflows:
            with self.subTest(workflow=label):
                assert_pr_cancel_policy(parsed, label)

    def test_pr_push_cannot_cancel_merge_group_or_push_proof_runs(self):
        # The domain isolation, rendered for hypothetical events: green only
        # when same-PR runs collide and every proof run stays outside.
        for label, _, parsed in self.workflows:
            with self.subTest(workflow=label):
                assert_concurrency_domains_separate(parsed, label)

    def test_negative_control_missing_pr_concurrency_turns_check_red(self):
        # The bite proof for the structural half, on parsed COPIES (the real
        # files are never touched). The precondition keeps this red until the
        # real workflows carry the policy.
        for label, _, parsed in self.workflows:
            with self.subTest(workflow=label):
                assert_pr_cancel_policy(parsed, label)
                deleted = copy.deepcopy(parsed)
                del deleted["concurrency"]
                with self.assertRaises(AssertionError, msg=label):
                    assert_pr_cancel_policy(deleted, label)
                for mutation, value in (
                        ("cancel-in-progress: false", False),
                        ("cancel-in-progress removed", "__del__"),
                        ("string cancel-in-progress", "true")):
                    mutated = copy.deepcopy(parsed)
                    if value == "__del__":
                        del mutated["concurrency"]["cancel-in-progress"]
                    else:
                        mutated["concurrency"]["cancel-in-progress"] = value
                    with self.subTest(mutation=mutation):
                        with self.assertRaises(AssertionError, msg=label):
                            assert_pr_cancel_policy(mutated, label)
                static = copy.deepcopy(parsed)
                static["concurrency"]["group"] = "one-shared-group"
                with self.assertRaises(AssertionError, msg=label):
                    assert_pr_cancel_policy(static, label)
                hatch = copy.deepcopy(parsed)
                first_job = next(iter(hatch["jobs"]))
                hatch["jobs"][first_job]["concurrency"] = {
                    "group": "per-job", "cancel-in-progress": True}
                with self.assertRaises(AssertionError, msg=label):
                    assert_pr_cancel_policy(hatch, label)

    def test_negative_control_proof_run_cancelled_turns_check_red(self):
        # Mutations that put a proof run inside a cancelled domain: the bare
        # workflow-name group lets a PR push cancel everything; the
        # github.ref-keyed group (the GitHub starter default) lets two push
        # runs of the same branch cancel each other; a group without the
        # per-run fallback parks every proof run in one shared group.
        for label, _, parsed in self.workflows:
            with self.subTest(workflow=label):
                assert_concurrency_domains_separate(parsed, label)
                for mutation, group in (
                        ("bare workflow-name group",
                         "${{ github.workflow }}"),
                        ("github.ref-keyed group",
                         "${{ github.workflow }}-${{ github.ref }}"),
                        ("no per-run fallback",
                         "${{ github.workflow }}-pr-${{ github.event.pull_request.number }}")):
                    mutated = copy.deepcopy(parsed)
                    mutated["concurrency"]["group"] = group
                    with self.subTest(mutation=mutation):
                        with self.assertRaises(AssertionError, msg=label):
                            assert_concurrency_domains_separate(mutated, label)


if __name__ == "__main__":
    unittest.main()
