#!/usr/bin/env python3
"""check_window_bounds.py - the registered window, budget, policy and constant surface, frozen to shrink only.

Rule: the declaration surface and the product sources may name a window, an
output budget, a compression policy or a mechanism constant, but each one must
be registered in golden/runtime/window_bounds.json with its class:

  window     the one capacity window (context_window): the provider input
             capacity the deployment declares. Exactly one, and its source is
             external, so no knob of this tree derives it from another knob
  budget     output face: the output limit (max_tokens, undeclared = 0 = no
             reserve). It is a budget quantity of its own, never a window
  policy     adjustable compression/retention policy
  constant   mechanism constant (conversion, page bound, algorithm, memory cap);
             never a declaration key

The registry only shrinks. frozen.bounds is the key set at freeze time: an entry
outside it is refused unless raises states the same name with a non-empty
independent_need (the need that exists beside the knob) and counterfactual (who
breaks when the knob is deleted), and a raise that names no entry is refused, so
a permit cannot be parked ahead of a later commit. The freeze-time set itself is
FROZEN_BOUNDS in this file and frozen.bounds may only narrow it: the registry
states both the baseline and the entries judged against it, so a baseline the
registry widened for itself refuses nothing, and freezing a key is an edit a
reviewer reads here. The baseline lives in this file and in the registry, never
in the previous commit.

Beside the classes, three shapes are refused on sight:

  - a top-level numeric field of AgentSpec or StorageConfig outside
    frozen.numeric_fields; the nested sections keep numeric knobs of their own
    and stay outside this gate;
  - a numeric constant in a guarded_files entry (the files that decide when a
    checkpoint is due, which interval a cut seals, and what moves into the
    archive) outside that file's frozen numeric list; a const counts as numeric
    when it declares a numeric type or states a number, a conversion to a
    numeric type, or a time.Duration expression, so a cadence spelled time.Second
    reaches the frozen list the same way a bare 64 does;
  - a declaration key naming a window, output budget or policy that carries no
    registration.

Classes are not interchangeable. A constant must never be a declaration key; a
registered constant must still be declared in its file; and a file that already
holds a registered family constant must not grow an unregistered one. That last
scan is file-scoped: a family constant introduced in a file the registry does not
name is outside this gate and relies on review. The registry has no auto-write
mode, so a new knob cannot appear silently.

Exit 0 when every side is registered and consistent, 1 on violations or
unusable input.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys

REGISTRY = os.path.join("golden", "runtime", "window_bounds.json")
CLASSES = ("window", "budget", "policy", "constant")
DECLARED_CLASSES = ("window", "budget", "policy")

# The freeze-time key set: the names registered when the registry froze. It
# lives here and not in the registry, because the registry states both the key
# set and the entries judged against it: a key one commit froze and registered
# in the same file would never be asked for the raise. The registry may narrow
# this set, which only asks for more raises, and may never widen it.
FROZEN_BOUNDS = frozenset((
    "BudgetCharsPerToken",
    "DefaultAgeKeepRecent",
    "DefaultAgeVolumeThreshold",
    "DefaultCaptureBudgetBytes",
    "DefaultCompressThreshold",
    "DefaultKeepRecentTasks",
    "DefaultLimit",
    "MinCaptureBudgetBytes",
    "RRFRankConstant",
    "budgetCharsPerToken",
    "compress_threshold",
    "context_window",
    "keep_recent_tasks",
    "max_tokens",
    "noWindowResidentFacts",
    "segmentCacheBudgetBytes",
))

# A declaration key matching this asks to tune how much context the system
# carries; it must be registered under one of the declared classes.
KNOB = re.compile(r"(max_tokens|window|tokens|compress_threshold|keep_recent|reserve|top_k|rrf_k|budget_(?!seconds))", re.I)

DECODE = os.path.join("api", "config", "decode.go")
HOST_DOCUMENT = os.path.join("assembly", "host_document.go")

AGENT_KEYS = re.compile(r"var agentKeys = \[\]string\{(.*?)\n\}", re.S)
SECTION_KEYS = re.compile(r"sectionFields\([^)]*\)", re.S)
YAML_TAG = re.compile(r'yaml:"([a-z_]+)"')
QUOTED = re.compile(r'"([A-Za-z_][A-Za-z0-9_]*)"')
CONST_ONE = re.compile(r'^\s*const\s+([A-Za-z_][A-Za-z0-9_]*)\s+(?:[A-Za-z_][A-Za-z0-9_.\[\]]*\s*)?=\s*[0-9]', re.M)
CONST_BLOCK = re.compile(r'^\s*const\s*\((.*?)^\s*\)', re.S | re.M)
CONST_MEMBER = re.compile(r'^\s*([A-Za-z_][A-Za-z0-9_]*)\s+(?:[A-Za-z_][A-Za-z0-9_.\[\]]*\s*)?=\s*[0-9]', re.M)
# The roots a conversion, page or framing constant is named under. Both numbers
# and both spellings of the counted unit belong here: a second copy of the
# packing ratio is typically called <unit>PerToken or tokensPer<Unit>, so a root
# list holding only the plural would pass the singular restatement it exists to
# catch (runtime/agent/fuse.go carried exactly that copy).
FAMILY = re.compile(r"(window|budget|reserve|tokens|token|threshold|limit|topk|rrf)", re.I)
# The numeric types a top-level declaration field or a guarded constant counts
# under. A pointer to one of them is the same number behind a declared-absent
# state, so the pointer spelling belongs here too.
NUMERIC = frozenset((
    "int", "int8", "int16", "int32", "int64",
    "uint", "uint8", "uint16", "uint32", "uint64",
    "float32", "float64", "time.Duration",
))
# One const spec: the name, the optional declared type, and the stated value.
# Both spellings of a const are read, the `const Name ...` form and a member of
# a `const (...)` block.
CONST_ONE_SPEC = re.compile(
    r'^\s*const\s+([A-Za-z_][A-Za-z0-9_]*)\s+(?:([A-Za-z_][A-Za-z0-9_.\[\]]*)\s+)?=(.*)$', re.M)
CONST_MEMBER_SPEC = re.compile(
    r'^\s*([A-Za-z_][A-Za-z0-9_]*)\s+(?:([A-Za-z_][A-Za-z0-9_.\[\]]*)\s+)?=(.*)$', re.M)
CONST_MEMBER_REPEAT = re.compile(r'^(\s*)([A-Za-z_][A-Za-z0-9_]*)\s*(?://.*)?$')
# A stated value that carries a number: a literal (signed, or opening on its
# decimal point), a time.Duration expression, or a conversion to one of the
# numeric types. A string, a bool, nil and a bare state name such as iota carry
# none of them.
NUMERIC_VALUE = re.compile(
    r'^\s*[-+]?\s*(?:[0-9.]|time\.[A-Za-z_]|(?:%s)\s*\()'
    % "|".join(sorted(map(re.escape, NUMERIC))))
FIELD = re.compile(r'^\s*([A-Za-z_][A-Za-z0-9_]*)\s+([^\s`]+)')

# The declaration structs whose top-level numbers are frozen: the agent budget
# section and the storage tier. Their nested sections carry knobs of their own
# and are deliberately outside this scan.
AGENT_SPEC = ("AgentSpec", os.path.join("api", "config", "config.go"))
STORAGE_TIER = ("StorageConfig", os.path.join("memory", "ledger", "config.go"))
STRUCTS = (AGENT_SPEC, STORAGE_TIER)


def load_registry(path):
    """Read the registry and refuse a shape this checker cannot judge."""
    with open(path, encoding="utf-8") as handle:
        registry = json.load(handle)
    if not isinstance(registry.get("bounds"), list):
        raise ValueError("registry carries no bounds list")
    frozen = registry.get("frozen")
    if not isinstance(frozen, dict) or not isinstance(frozen.get("bounds"), list):
        raise ValueError("registry carries no frozen key set")
    if not all(isinstance(name, str) for name in frozen["bounds"]):
        raise ValueError("registry states a frozen key that is not a name")
    if not isinstance(frozen.get("numeric_fields"), list):
        raise ValueError("registry carries no frozen numeric fields")
    if not isinstance(registry.get("guarded_files"), list):
        raise ValueError("registry carries no guarded_files list")
    if registry.get("raises") is not None and not isinstance(registry.get("raises"), list):
        raise ValueError("registry states a raises value that is not a list")
    return registry


def scan_config_keys(root):
    """Answer every declaration key the agent surface names."""
    keys = set()
    decode = os.path.join(root, DECODE)
    if os.path.exists(decode):
        text = open(decode, encoding="utf-8").read()
        for block in AGENT_KEYS.findall(text):
            keys.update(QUOTED.findall(block))
        for call in SECTION_KEYS.findall(text):
            keys.update(QUOTED.findall(call))
    document = os.path.join(root, HOST_DOCUMENT)
    if os.path.exists(document):
        keys.update(YAML_TAG.findall(open(document, encoding="utf-8").read()))
    return keys


def file_declares(root, relative, name):
    """Answer whether the named file still spells the constant."""
    path = os.path.join(root, relative)
    if not os.path.exists(path):
        return False
    return re.search(r"\b%s\b" % re.escape(name), open(path, encoding="utf-8").read()) is not None


def scan_registered_files(root, registry):
    """Answer every family constant declared in the files the registry owns.

    The reverse direction of the registration rule: a file that already holds a
    registered window/budget/policy constant must not grow a new one silently.
    Constants elsewhere in the tree are outside this scan; the docstring says so.
    """
    found = {}
    for bound in registry.get("bounds") or []:
        relative = bound.get("file") or ""
        if not relative or relative in found:
            continue
        path = os.path.join(root, relative)
        if not os.path.exists(path):
            found[relative] = set()
            continue
        text = open(path, encoding="utf-8").read()
        names = set(CONST_ONE.findall(text))
        for block in CONST_BLOCK.findall(text):
            names.update(CONST_MEMBER.findall(block))
        found[relative] = {name for name in names if FAMILY.search(name)}
    return found


def check_registered_files(registry, declarations):
    """Judge the reverse direction: every family constant beside a registered one is registered."""
    errors = []
    registered = {bound.get("name") for bound in registry.get("bounds") or []}
    for relative, names in sorted(declarations.items()):
        for name in sorted(names):
            if name not in registered:
                errors.append(
                    "%s: the %s constant lives beside a registered one but is not registered"
                    % (name, relative))
    return errors


def numeric_fields(text, struct):
    """Answer the numeric fields one struct declares at its own level."""
    match = re.search(r"^type\s+%s\s+struct\s*\{(.*?)^\}" % re.escape(struct), text, re.S | re.M)
    if match is None:
        return None
    names = set()
    for line in match.group(1).splitlines():
        line = line.strip()
        if not line or line.startswith("//"):
            continue
        field = FIELD.match(line)
        if field is not None and field.group(2).lstrip("*") in NUMERIC:
            names.add(field.group(1))
    return names


def scan_numeric_fields(root, structs=STRUCTS):
    """Answer the numeric top-level fields of every guarded declaration struct."""
    found = {}
    for struct, relative in structs:
        path = os.path.join(root, relative)
        if not os.path.exists(path):
            found[struct] = None
            continue
        found[struct] = numeric_fields(open(path, encoding="utf-8").read(), struct)
    return found


def check_numeric_fields(registry, declarations, structs=STRUCTS):
    """Judge the numeric-field shape: a number outside the frozen baseline is red."""
    errors = []
    paths = dict(structs)
    frozen = {entry.get("struct"): set(entry.get("fields") or [])
              for entry in (registry.get("frozen") or {}).get("numeric_fields") or []}
    for struct, names in sorted(declarations.items()):
        if names is None:
            errors.append("%s: the declaration struct is absent from %s" % (struct, paths.get(struct)))
            continue
        if struct not in frozen:
            errors.append("%s: the frozen baseline states no fields for this struct" % struct)
            continue
        for name in sorted(names):
            if name not in frozen[struct]:
                errors.append(
                    "%s.%s: a numeric field of %s is outside the frozen baseline"
                    % (struct, name, paths.get(struct)))
    return errors


def numeric_constant(type_, value):
    """Answer whether one const spec states a number."""
    if type_ and type_ in NUMERIC:
        return True
    value = value.lstrip()
    while value.startswith("("):
        value = value[1:].lstrip()
    return NUMERIC_VALUE.match(value) is not None


def scan_constants(text):
    """Answer every numeric constant one file declares, of either const form.

    The declared type and the stated value each decide: a spec typed
    time.Duration states a number whatever its value, and an untyped spec states
    one when its value is a number or a time.Duration expression. A string, a
    bool and a bare iota state neither, so the slice names and key prefixes a
    guarded file also declares stay outside its frozen list.
    """
    specs = [match.groups() for match in CONST_ONE_SPEC.finditer(text)]
    for block in CONST_BLOCK.findall(text):
        previous = None
        previous_indent = None
        for line in block.splitlines():
            match = CONST_MEMBER_SPEC.match(line)
            if match is not None:
                previous = match.groups()
                previous_indent = len(line) - len(line.lstrip())
                specs.append(previous)
                continue
            repeated = CONST_MEMBER_REPEAT.match(line)
            if (repeated is not None and previous is not None
                    and len(repeated.group(1)) == previous_indent):
                specs.append((repeated.group(2), previous[1], previous[2]))
    return {name for name, type_, value in specs if numeric_constant(type_, value)}


def scan_guarded(root, registry):
    """Answer every numeric constant declared in the guarded files.

    The number is read by scan_constants, so a cadence typed time.Duration or
    spelled time.Second reaches the frozen list the same way a bare 64 does.
    """
    found = {}
    for entry in registry.get("guarded_files") or []:
        relative = entry.get("file") or ""
        if not relative:
            continue
        path = os.path.join(root, relative)
        if not os.path.exists(path):
            found[relative] = None
            continue
        found[relative] = scan_constants(open(path, encoding="utf-8").read())
    return found


def check_guarded(registry, declarations):
    """Judge the guarded files: a timing, sealing or relocation number is frozen or red."""
    errors = []
    frozen = {}
    for entry in registry.get("guarded_files") or []:
        relative = entry.get("file") or ""
        if not relative:
            errors.append("a guarded entry names no file")
            continue
        frozen[relative] = set(entry.get("numeric") or [])
    for relative, names in sorted(declarations.items()):
        if names is None:
            errors.append("%s: the guarded file is missing" % relative)
            continue
        for name in sorted(names):
            if name not in frozen.get(relative, set()):
                errors.append(
                    "%s: the %s numeric constant decides a checkpoint, a seal or a relocation"
                    " and is outside the frozen baseline" % (name, relative))
    return errors


def check(registry, keys, declares):
    """Judge one registry against one declaration surface."""
    errors = []
    bounds = registry.get("bounds") or []
    frozen = set((registry.get("frozen") or {}).get("bounds") or [])
    raises = {}
    for entry in registry.get("raises") or []:
        name = entry.get("name") or ""
        if not name:
            errors.append("a raise names nothing")
            continue
        if name in raises:
            errors.append("%s: raised twice" % name)
        raises[name] = entry
    seen = set()
    windows = 0
    registered = set()
    for bound in bounds:
        name = bound.get("name") or ""
        if not name:
            errors.append("an entry names nothing")
            continue
        if name in seen:
            errors.append("%s: registered twice" % name)
        seen.add(name)
        class_ = bound.get("class")
        if class_ not in CLASSES:
            errors.append("%s: class %r is not one of %s" % (name, class_, ", ".join(CLASSES)))
            continue
        if not (bound.get("reason") or "").strip():
            errors.append("%s: entry carries no reason" % name)
        if name not in frozen:
            raise_entry = raises.get(name)
            if raise_entry is None:
                errors.append(
                    "%s: a key outside the frozen set needs a raise with an independent need and a counterfactual in %s"
                    % (name, REGISTRY))
            else:
                if not (raise_entry.get("independent_need") or "").strip():
                    errors.append("%s: the raise states no independent need" % name)
                if not (raise_entry.get("counterfactual") or "").strip():
                    errors.append("%s: the raise states no counterfactual" % name)
        kind = bound.get("kind")
        if class_ == "constant":
            if kind != "const":
                errors.append("%s: a mechanism constant must be a const entry" % name)
            if name in keys:
                errors.append("%s: a mechanism constant must not be a declaration key" % name)
            if not declares(bound):
                errors.append("%s: the declared constant is gone from %s" % (name, bound.get("file")))
            continue
        registered.add(name)
        if class_ == "window":
            windows += 1
            if not (bound.get("source") or "").startswith("external:"):
                errors.append("%s: the capacity window must name the external source" % name)
        if kind != "config_key":
            errors.append("%s: a %s entry must be a declaration key" % (name, class_))
        if name not in keys:
            errors.append("%s: registered as %s but absent from the declaration surface" % (name, class_))
    for name in sorted(raises):
        if name not in seen:
            errors.append("%s: the raise names no registered entry" % name)
    if windows != 1:
        errors.append("the registry names %d capacity windows, want exactly one" % windows)
    for key in sorted(keys):
        if KNOB.search(key) and key not in registered:
            errors.append(
                "%s: a window/budget/policy key is not registered; add it to %s with its class"
                % (key, REGISTRY))
    return errors


def check_frozen_ceiling(registry, ceiling):
    """Judge the freeze-time set: the registry may narrow the ceiling, never widen it.

    The registry states both the frozen key set and the entries judged against
    it, so a set the registry writes for itself refuses nothing: the same edit
    that registers a key can freeze it and skip the raise. frozen.bounds must
    therefore stay a subset of the ceiling the checker states. A key added to
    frozen.bounds alone is red here, a key deleted from it only tightens, which
    leaves every remaining entry owing its raise.
    """
    errors = []
    for name in sorted(set((registry.get("frozen") or {}).get("bounds") or [])):
        if name not in ceiling:
            errors.append(
                "%s: the registry froze a key beyond the freeze-time set this checker states;"
                " a key that was not frozen then registers through a raise" % name)
    return errors


def main(argv):
    parser = argparse.ArgumentParser(description="check the window/budget/policy registry")
    parser.add_argument("--root", default=".", help="tree to scan")
    parser.add_argument("--registry", default=None, help="registry path override")
    args = parser.parse_args(argv)
    root = os.path.abspath(args.root)
    registry_path = args.registry or os.path.join(root, REGISTRY)
    try:
        registry = load_registry(registry_path)
    except (OSError, ValueError, json.JSONDecodeError) as error:
        print("check_window_bounds: unusable registry %s: %s" % (registry_path, error))
        return 1
    keys = scan_config_keys(root)
    errors = check(registry, keys,
                   lambda bound: file_declares(root, bound.get("file") or "", bound.get("name") or ""))
    errors += check_frozen_ceiling(registry, FROZEN_BOUNDS)
    errors += check_registered_files(registry, scan_registered_files(root, registry))
    errors += check_numeric_fields(registry, scan_numeric_fields(root))
    errors += check_guarded(registry, scan_guarded(root, registry))
    for error in errors:
        print("check_window_bounds: %s" % error)
    if errors:
        return 1
    declared = sum(1 for bound in registry["bounds"] if bound.get("class") in DECLARED_CLASSES)
    constants = len(registry["bounds"]) - declared
    frozen = len((registry.get("frozen") or {}).get("bounds") or [])
    print("check_window_bounds: %d classes, %d declared, %d constants, %d frozen keys, %d raises"
          % (len(CLASSES), declared, constants, frozen, len(registry.get("raises") or [])))
    print("check_window_bounds: %d declaration keys, %d guarded files, %d numeric structs scanned"
          % (len(keys), len(registry.get("guarded_files") or []), len(STRUCTS)))
    print("check_window_bounds: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
