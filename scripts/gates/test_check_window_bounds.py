#!/usr/bin/env python3
"""Selftests for check_window_bounds.py - the frozen registry and its shape gates.

Each case proves one direction of the gate: the shipped registry answers the
shipped tree; a registration outside the frozen key set is red until a raise
carries an independent need and a counterfactual; a key the registry freezes for
itself is red even beside a raise, because the freeze-time set belongs to the
checker; a new numeric field of AgentSpec or the storage tier, and a cadence
constant in a guarded file, are red until the frozen baseline states them, in
every spelling a cadence takes; a second capacity window, an unregistered knob,
a constant that tries to be a declaration key, a stale constant, a registered
key missing from the surface and a parked raise are each red by name.
"""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import pathlib
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
CHECKER = os.path.join(HERE, "check_window_bounds.py")
ROOT = os.path.dirname(os.path.dirname(HERE))

FAILURES = []
CASES = 0


def load_checker():
    spec = importlib.util.spec_from_file_location("check_window_bounds", CHECKER)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def bound(class_, name, kind=None, source=None):
    entry = {"id": name, "class": class_, "name": name, "kind": kind, "file": "x.go", "reason": "case"}
    if source is not None:
        entry["source"] = source
    return entry


WINDOW = bound("window", "context_window", "config_key", "external: the provider window")
BUDGET = bound("budget", "max_tokens", "config_key")
POLICY = bound("policy", "compress_threshold", "config_key")
CONSTANT = bound("constant", "factWindow", "const")

DECLARED_KEYS = ["context_window", "max_tokens", "compress_threshold"]
FROZEN_KEYS = ["context_window", "max_tokens", "factWindow"]


def registry(*bounds, frozen=None, raises=(), guarded=(), fields=()):
    """One registry as the checker reads it: the entries beside the frozen key set."""
    names = [entry["name"] for entry in bounds] if frozen is None else list(frozen)
    return {
        "bounds": list(bounds),
        "frozen": {"bounds": names, "numeric_fields": list(fields)},
        "guarded_files": list(guarded),
        "raises": list(raises),
    }


def expect_no_error(errors, what):
    if errors:
        raise AssertionError("%s: want no error, got %r" % (what, errors))


def expect_error(errors, needle, what):
    if not any(needle in error for error in errors):
        raise AssertionError("%s: want an error naming %r, got %r" % (what, needle, errors))


def write_tree(tmp, files):
    """Write one synthetic tree, so the scan reads a real file layout."""
    for relative, body in files.items():
        path = pathlib.Path(tmp) / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body, encoding="utf-8")


def window_tree(keys, bounds, frozen):
    """One tree the checker reads end to end: the key list, the constant and the registry."""
    return {
        "api/config/decode.go": "package config\n\nvar agentKeys = []string{\n%s}\n"
                                % "".join('\t"%s",\n' % key for key in keys),
        "api/config/config.go": "package config\n\ntype AgentSpec struct {\n\tName string\n}\n",
        "memory/ledger/config.go": "package ledger\n\ntype StorageConfig struct {\n\tRoot string\n}\n",
        "consts.go": "package x\n\nconst DefaultLimit = 20\n",
        "golden/runtime/window_bounds.json": json.dumps({
            "bounds": list(bounds),
            "frozen": {
                "bounds": list(frozen),
                "numeric_fields": [{"struct": "AgentSpec", "fields": []},
                                   {"struct": "StorageConfig", "fields": []}],
            },
            "guarded_files": [],
            "raises": [],
        }),
    }


def test_registered_items_pass():
    """The shipped registry answers the shipped tree on every scan."""
    checker = load_checker()
    shipped = checker.load_registry(os.path.join(ROOT, checker.REGISTRY))
    keys = checker.scan_config_keys(ROOT)
    errors = checker.check(shipped, keys,
                           lambda entry: checker.file_declares(ROOT, entry.get("file") or "",
                                                               entry.get("name") or ""))
    errors += checker.check_frozen_ceiling(shipped, checker.FROZEN_BOUNDS)
    errors += checker.check_registered_files(shipped, checker.scan_registered_files(ROOT, shipped))
    errors += checker.check_numeric_fields(shipped, checker.scan_numeric_fields(ROOT))
    errors += checker.check_guarded(shipped, checker.scan_guarded(ROOT, shipped))
    expect_no_error(errors, "the shipped registry")
    if len(checker.FROZEN_BOUNDS) != 16:
        raise AssertionError("the freeze-time set states %d keys, want the 16 shipped keys"
                             % len(checker.FROZEN_BOUNDS))


def test_new_registration_without_raises_is_red():
    """A key registered after the freeze is red until a raise states the same name."""
    checker = load_checker()
    errors = checker.check(
        registry(WINDOW, BUDGET, POLICY, CONSTANT, frozen=FROZEN_KEYS),
        set(DECLARED_KEYS), lambda entry: True)
    expect_error(errors, "compress_threshold: a key outside the frozen set needs a raise",
                 "a registration outside the frozen set")
    raised = registry(
        WINDOW, BUDGET, POLICY, CONSTANT, frozen=FROZEN_KEYS,
        raises=[{"name": "compress_threshold",
                 "independent_need": "the fold has to start before the capacity window overflows",
                 "counterfactual": "deleting the share folds the whole chain at once"}])
    expect_no_error(checker.check(raised, set(DECLARED_KEYS), lambda entry: True),
                    "a registration beside its raise")


def test_registration_without_counterfactual_is_red():
    """A raise is not a permit: both fields must state something."""
    checker = load_checker()
    cases = (
        ({"name": "compress_threshold",
          "independent_need": "the fold has to start before the capacity window overflows"},
         "the raise states no counterfactual"),
        ({"name": "compress_threshold",
          "independent_need": "the fold has to start before the capacity window overflows",
          "counterfactual": "   "},
         "the raise states no counterfactual"),
        ({"name": "compress_threshold",
          "counterfactual": "deleting the share folds the whole chain at once"},
         "the raise states no independent need"),
    )
    for raise_entry, want in cases:
        errors = checker.check(
            registry(WINDOW, BUDGET, POLICY, CONSTANT, frozen=FROZEN_KEYS, raises=[raise_entry]),
            set(DECLARED_KEYS), lambda entry: True)
        expect_error(errors, want, "a raise missing %r" % want)


def test_unregistered_numeric_budget_field_is_red():
    """A new top-level number of AgentSpec or the storage tier is red until frozen."""
    checker = load_checker()
    fields = [{"struct": "AgentSpec", "fields": ["ContextWindow"]},
              {"struct": "StorageConfig", "fields": []}]
    storage = "package ledger\n\ntype StorageConfig struct {\n\tRoot string\n}\n"
    cases = (
        ("package config\n\ntype AgentSpec struct {\n\tContextWindow int\n\tHotLogMaxBytes int\n}\n",
         storage, "AgentSpec.HotLogMaxBytes"),
        ("package config\n\ntype AgentSpec struct {\n\tContextWindow int\n\tTemperature *float64\n}\n",
         storage, "AgentSpec.Temperature"),
        ("package config\n\ntype AgentSpec struct {\n\tContextWindow int\n\tCompressThreshold float64\n}\n",
         storage, "AgentSpec.CompressThreshold"),
        ("package config\n\ntype AgentSpec struct {\n\tContextWindow int\n}\n",
         "package ledger\n\ntype StorageConfig struct {\n\tRoot string\n\tHotLogMaxBytes int\n}\n",
         "StorageConfig.HotLogMaxBytes"),
        ("package config\n\ntype AgentSpec struct {\n\tContextWindow int\n}\n", storage, None),
    )
    for body, storage_body, want in cases:
        with tempfile.TemporaryDirectory() as tmp:
            write_tree(tmp, {"api/config/config.go": body, "memory/ledger/config.go": storage_body})
            declarations = checker.scan_numeric_fields(tmp)
        errors = checker.check_numeric_fields(
            registry(WINDOW, BUDGET, POLICY, CONSTANT, fields=fields), declarations)
        if want is None:
            expect_no_error(errors, "a numeric field the baseline states")
            continue
        expect_error(errors, want, "an unregistered numeric field")


def test_cadence_constant_is_red():
    """A timing constant in a guarded file is red until that file's baseline states it.

    A cadence has more than one spelling a scan has to read: a bare number, a
    declared time.Duration assigned a number, an untyped value that is a
    time.Duration expression, a value converted to a numeric type, and a const
    block member that inherits the preceding type and value. The middle forms
    are the ones a literal scan read as nothing. A string and a bool beside them
    state no cadence and stay out.
    """
    checker = load_checker()
    unstated = [{"file": "assembly/checkpoint.go", "numeric": []}]
    stated = [{"file": "assembly/checkpoint.go", "numeric": ["checkpointEvery"]}]
    repeated_stated = [{"file": "assembly/checkpoint.go",
                        "numeric": ["checkpointEvery", "checkpointGrace"]}]
    plain = "package assembly\n\nconst checkpointEvery = 64\n"
    typed = "package assembly\n\nconst checkpointEvery time.Duration = 5 * time.Second\n"
    duration = "package assembly\n\nconst checkpointEvery = time.Second\n"
    converted = "package assembly\n\nconst checkpointEvery = int64(64)\n"
    parenthesized = "package assembly\n\nconst checkpointEvery = (5 * time.Second)\n"
    block = ("package assembly\n\nconst (\n\tcheckpointEvery = time.Second\n"
             "\tcheckpointLabel = \"time.Second\"\n)\n")
    repeated_typed = ("package assembly\n\nconst (\n"
                      "\tcheckpointEvery time.Duration = 5 * time.Second\n"
                      "\tcheckpointGrace // inherited\n)\n")
    repeated_value = ("package assembly\n\nconst (\n\tcheckpointEvery = 64\n"
                      "\tcheckpointGrace\n)\n")
    repeated_string = ("package assembly\n\nconst (\n\tcheckpointLabel = \"time.Second\"\n"
                       "\tcheckpointQuiet\n)\n")
    continued = ("package assembly\n\nconst (\n\tcheckpointEvery = 64 *\n"
                 "\t\toffset\n)\n")
    named = ("package assembly\n\nconst checkpointLabel = \"time.Second\"\n"
             "const checkpointQuiet = true\nconst checkpointEvery = 64\n")
    both = plain + "\nconst maintenanceDelay time.Duration = 5 * time.Second\n"
    cases = (
        (plain, unstated, "checkpointEvery"),
        (typed, unstated, "checkpointEvery"),
        (duration, unstated, "checkpointEvery"),
        (converted, unstated, "checkpointEvery"),
        (parenthesized, unstated, "checkpointEvery"),
        (block, unstated, "checkpointEvery"),
        (repeated_typed, unstated, "checkpointGrace"),
        (repeated_value, unstated, "checkpointGrace"),
        (repeated_string, unstated, None),
        (repeated_typed, repeated_stated, None),
        (continued, stated, None),
        (named, stated, None),
        (both, stated, "maintenanceDelay"),
        (both, [{"file": "assembly/checkpoint.go",
                 "numeric": ["checkpointEvery", "maintenanceDelay"]}], None),
    )
    for body, guarded, want in cases:
        with tempfile.TemporaryDirectory() as tmp:
            write_tree(tmp, {"assembly/checkpoint.go": body})
            declarations = checker.scan_guarded(tmp, registry(guarded=guarded))
        errors = checker.check_guarded(registry(guarded=guarded), declarations)
        if want is None:
            expect_no_error(errors, "a guarded constant the baseline states")
            continue
        expect_error(errors, want, "an unregistered cadence constant")


def test_window_source_must_be_external():
    """The one capacity window names an external source, never a derived knob."""
    checker = load_checker()
    errors = checker.check(
        registry(bound("window", "context_window", "config_key", "declared from the fold share"),
                 BUDGET, POLICY, CONSTANT),
        set(DECLARED_KEYS), lambda entry: True)
    expect_error(errors, "must name the external source", "a window off a derived source")


def test_parked_raise_is_red():
    """A raise that names no entry is red: a permit cannot wait for a later commit."""
    checker = load_checker()
    errors = checker.check(
        registry(WINDOW, BUDGET, POLICY, CONSTANT, frozen=FROZEN_KEYS + ["compress_threshold"],
                 raises=[{"name": "hot_log_max_bytes",
                          "independent_need": "a need stated before the knob exists",
                          "counterfactual": "nobody, which is the point"}]),
        set(DECLARED_KEYS), lambda entry: True)
    expect_error(errors, "the raise names no registered entry", "a parked raise")


def test_frozen_ceiling_cannot_be_widened_by_the_registry():
    """A key the registry freezes for itself is red even beside a raise.

    frozen.bounds and the entries judged against it live in one file, so a name
    added to the frozen set silences the raise its entry owes. The ceiling the
    checker states is what refuses it, a raise beside it changes nothing, and a
    frozen set narrower than the ceiling stays green.
    """
    checker = load_checker()
    ceiling = frozenset(["context_window", "max_tokens", "factWindow"])
    frozen_by_registry = FROZEN_KEYS + ["compress_threshold"]
    stated = {"name": "compress_threshold",
              "independent_need": "the fold has to start before the capacity window overflows",
              "counterfactual": "deleting the share folds the whole chain at once"}
    for raised in ([], [stated]):
        declared = registry(WINDOW, BUDGET, POLICY, CONSTANT, frozen=frozen_by_registry,
                            raises=raised)
        expect_no_error(checker.check(declared, set(DECLARED_KEYS), lambda entry: True),
                        "a registry that froze the key it registered")
        errors = checker.check_frozen_ceiling(declared, ceiling)
        expect_error(errors, "compress_threshold", "a frozen key beyond the ceiling")
    narrowed = registry(WINDOW, BUDGET, POLICY, CONSTANT, frozen=["context_window"])
    expect_no_error(checker.check_frozen_ceiling(narrowed, ceiling),
                    "a frozen set narrower than the ceiling")


def test_main_refuses_a_frozen_key_the_registry_added():
    """The gate itself is red on the one-file tamper: an entry registered beside a frozen set.

    A key the same file both freezes and registers owes no raise, so the entry
    check passes and the ceiling is the only side that speaks. The same tree
    with the freeze-time keys alone exits 0, so the red case fails for that
    reason and not for the fixture.
    """
    checker = load_checker()
    window = bound("window", "context_window", "config_key", "external: the provider window")
    constant = dict(bound("constant", "DefaultLimit", "const"), file="consts.go")
    policy = bound("policy", "reserve_tokens", "config_key")
    cases = (
        ((window, constant), ["context_window"],
         ["context_window", "DefaultLimit"], 0, None),
        ((window, constant, policy), ["context_window", "reserve_tokens"],
         ["context_window", "DefaultLimit", "reserve_tokens"], 1,
         "reserve_tokens: the registry froze a key beyond the freeze-time set"),
    )
    for bounds, declared, frozen, want, needle in cases:
        with tempfile.TemporaryDirectory() as tmp:
            write_tree(tmp, window_tree(declared, bounds, frozen))
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                status = checker.main(["--root", tmp])
        printed = out.getvalue()
        if status != want:
            raise AssertionError("want exit %d, got %d: %s" % (want, status, printed))
        if needle is not None and needle not in printed:
            raise AssertionError("want an error naming %r, got %r" % (needle, printed))


def test_second_window_is_red():
    """Exactly one capacity window may be registered."""
    checker = load_checker()
    second = dict(WINDOW, id="window2", name="second_window")
    errors = checker.check(
        registry(WINDOW, second, BUDGET, POLICY, CONSTANT),
        set(DECLARED_KEYS + ["second_window"]), lambda entry: True)
    expect_error(errors, "want exactly one", "a second capacity window")


def test_unregistered_knob_is_red():
    """A declaration key naming a window, budget or policy must be registered."""
    checker = load_checker()
    errors = checker.check(
        registry(WINDOW, BUDGET, POLICY, CONSTANT),
        set(DECLARED_KEYS + ["new_context_window"]), lambda entry: True)
    expect_error(errors, "new_context_window", "an unregistered knob")


def test_constant_declaration_key_is_red():
    """A mechanism constant is never a declaration key."""
    checker = load_checker()
    errors = checker.check(
        registry(WINDOW, BUDGET, POLICY, CONSTANT),
        set(DECLARED_KEYS + ["factWindow"]), lambda entry: True)
    expect_error(errors, "must not be a declaration key", "a constant as a declaration key")


def test_stale_constant_is_red():
    """A registered constant gone from its file is red."""
    checker = load_checker()
    errors = checker.check(registry(WINDOW, BUDGET, POLICY, CONSTANT),
                           set(DECLARED_KEYS), lambda entry: False)
    expect_error(errors, "gone from x.go", "a stale constant")


def test_absent_registered_key_is_red():
    """A registered key gone from the declaration surface is red."""
    checker = load_checker()
    errors = checker.check(registry(WINDOW, BUDGET, POLICY, CONSTANT),
                           set(["max_tokens", "context_window"]), lambda entry: True)
    expect_error(errors, "absent from the declaration surface", "an absent registered key")


def test_unknown_class_is_red():
    """A class outside the four is red."""
    checker = load_checker()
    errors = checker.check(registry(WINDOW, {**POLICY, "class": "knob"}, CONSTANT),
                           set(DECLARED_KEYS), lambda entry: True)
    expect_error(errors, "is not one of", "an unknown class")


def test_camel_case_key_is_scanned_and_refused():
    """A camelCase declaration key is scanned and then refused by the constant rule."""
    checker = load_checker()
    with tempfile.TemporaryDirectory() as tmp:
        write_tree(tmp, {"api/config/decode.go": "package config\n\nvar agentKeys = []string{\n\t\"factWindow\",\n}\n"})
        keys = checker.scan_config_keys(tmp)
    if "factWindow" not in keys:
        raise AssertionError("the camelCase declaration key never reached the key set")
    errors = checker.check(registry(WINDOW, BUDGET, POLICY, CONSTANT), keys, lambda entry: True)
    expect_error(errors, "must not be a declaration key", "the scanned camelCase key")


def test_restated_family_constant_is_red():
    """A second copy of a registered constant's value is red beside it.

    Two directions: the file that already holds a registered constant and a
    singular-root sibling is refused by name, and the same file with the sibling
    gone is green. The singular root is the point: a packing ratio restated as
    <unit>PerToken is exactly the copy the reverse scan exists to catch.
    """
    checker = load_checker()
    cases = (
        ("const factWindow = 4096\nconst bytesPerToken = 4\n", "bytesPerToken"),
        ("const factWindow = 4096\n", None),
    )
    for body, want in cases:
        with tempfile.TemporaryDirectory() as tmp:
            write_tree(tmp, {"x.go": "package x\n\n" + body})
            errors = checker.check_registered_files(
                registry(WINDOW, BUDGET, POLICY, CONSTANT),
                checker.scan_registered_files(tmp, registry(WINDOW, BUDGET, POLICY, CONSTANT)),
            )
        if want is None:
            expect_no_error(errors, "a lone registered constant")
            continue
        expect_error(errors, want, "a restated singular-root constant")


TESTS = (
    test_registered_items_pass,
    test_new_registration_without_raises_is_red,
    test_registration_without_counterfactual_is_red,
    test_unregistered_numeric_budget_field_is_red,
    test_cadence_constant_is_red,
    test_window_source_must_be_external,
    test_parked_raise_is_red,
    test_frozen_ceiling_cannot_be_widened_by_the_registry,
    test_main_refuses_a_frozen_key_the_registry_added,
    test_second_window_is_red,
    test_unregistered_knob_is_red,
    test_constant_declaration_key_is_red,
    test_stale_constant_is_red,
    test_absent_registered_key_is_red,
    test_unknown_class_is_red,
    test_camel_case_key_is_scanned_and_refused,
    test_restated_family_constant_is_red,
)


def main():
    global CASES
    for test in TESTS:
        CASES += 1
        before = len(FAILURES)
        try:
            test()
        except AssertionError as error:
            FAILURES.append("%s: %s" % (test.__name__, error))
        if len(FAILURES) == before:
            print("PASS", test.__name__)
    if FAILURES:
        for failure in FAILURES:
            print("FAIL", failure)
        print("%d/%d tests failed" % (len(FAILURES), CASES))
        return 1
    print("%d/%d tests passed" % (CASES, CASES))
    return 0


if __name__ == "__main__":
    sys.exit(main())
