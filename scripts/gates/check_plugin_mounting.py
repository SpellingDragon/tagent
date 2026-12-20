#!/usr/bin/env python3
"""check_plugin_mounting.py - ADR 0006 R5: features mount through the parameterized module registry.

R5a module collection sourcing. A module collection is any assembly/ declaration
whose type is a slice of plugin.Module ([]plugin.Module). The set is derived from
the source, never registered: an empty derivation is red because the type anchor
this rule reads has gone away. Every declaration shape is derived: a struct field,
a local initialised from one, a long declaration and a parameter group. Members
may be listed only in the registry implementation file named by
mounting.registry_implementation in golden/runtime/architecture.json; outside
those files an append carrying a concrete member or a module literal is red, and
a direct Register call is red because it bypasses BuildAll parameter resolution.
An append into a collection may forward a spread of a collection resolved
elsewhere: a range element in the registry file, or a spread in any file; a name
this file binds from a []plugin.Module literal holds local constructions and is
never a resolution. A registered exception that names no matching mount is stale
and rejected.

R5b declaration liveness. The plugins declaration is live only when all four
hold over the single declaration source (api/config): C1 the declaration surface
accepts the key (api/config/decode.go agentKeys); C2 api/config/config.go
AgentSpec declares Plugins []PluginMount; C3 api/config/decode.go assigns the
decoded pluginsField result into AgentSpec.Plugins; C4 api/config/plugin_mount.go
declares MergePluginMounts and production code in assembly/ consumes and
iterates the declared names (range <expr>.Plugins resolving to PluginMount,
never []plugin.Module), calls MergePluginMounts, and feeds the merged result
into BuildAll. The config package's own encode/decode, clone and fingerprint
mapping and a change note carrying reflect.DeepEqual are not consumers.

Registration. golden/runtime/architecture.json carries the mounting invariant:
three SHALL clauses, the gate entry, and the declaration key anchored to the
decoder vocabulary and the config AgentSpec field. golden/runtime/plugin_mounts.json
is reviewed, not a learned baseline; exceptions require reason, ADR, user ruling
and review deadline, and a stale exception is red.

Scope: production Go sources of the product packages, tests excluded. Comments
and strings are masked before the R5a scan; the host dialect keeps strings because
its keys are yaml tags.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys

import guard_checklib as lib

DEFAULT_REGISTRY = "golden/runtime/plugin_mounts.json"
REGISTRY_LABEL = "plugin mounts registry"
GOLDEN_FILE = "golden/runtime/architecture.json"
GOLDEN_LABEL = "golden/runtime/architecture.json"
SCOPE_DIR = "assembly"
DECLARATION_FILE = "api/config/decode.go"
SPEC_FILE = "api/config/config.go"
PLUGIN_MOUNT_FILE = "api/config/plugin_mount.go"
DECLARATION_KEY = "plugins"
INVARIANT_COUNT = 3
PRODUCT_DIRS = (
    "api",
    "assembly",
    "runtime",
    "memory",
    "features",
    "tool",
    "cli",
    "internal",
    "bench",
)

ANCHOR = r"\[\]plugin\.Module"
PIPELINE_FIELD_RE = re.compile(
    r"^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]+" + ANCHOR + r"[ \t]*$", re.M
)
PIPELINE_LOCAL_RE = re.compile(
    r"^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]:?=[ \t]*(?:"
    r"append\([ \t]*\[\]plugin\.Module\(nil\)|make\([ \t]*\[\]plugin\.Module,"
    r"|\[\]plugin\.Module[ \t]*\{|\[\]plugin\.Module\(nil\))",
    re.M,
)
PIPELINE_VAR_RE = re.compile(
    r"^[ \t]*var[ \t]+([A-Za-z_][A-Za-z0-9_]*)[ \t]+" + ANCHOR + r"[ \t]*(?:=|$)",
    re.M,
)
PIPELINE_PARAM_RE = re.compile(
    r"[(\[,][ \t]*([A-Za-z_][A-Za-z0-9_]*"
    r"(?:[ \t\r\n]*,[ \t\r\n]*[A-Za-z_][A-Za-z0-9_]*)*)[ \t]+" + ANCHOR + r"\b"
)
PIPELINE_DECLARATIONS = (
    PIPELINE_FIELD_RE,
    PIPELINE_LOCAL_RE,
    PIPELINE_VAR_RE,
    PIPELINE_PARAM_RE,
)
PIPELINE_LITERAL_RE = re.compile(
    r"^[ \t]*(?:var[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*"
    r"(?:append\([ \t]*)?\[\]plugin\.Module[ \t]*\{",
    re.M,
)
PIPELINE_ALIAS_RE = re.compile(
    r"^[ \t]*(?:var[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*"
    r"([A-Za-z_][A-Za-z0-9_]*)[ \t]*$",
    re.M,
)
SPREAD_BASE_RE = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)[ \t]*\[")
APPEND_RE = re.compile(r"\bappend\(")
LITERAL_TARGET_RE = re.compile(r"^\[\]plugin\.Module\(")
TAIL_IDENT_RE = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)$")
COMPOSITE_RE = re.compile(r"[A-Za-z0-9_\]]\s*\{")
IDENT_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
IDENT_PREFIX_RE = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
FOR_RANGE_RE = re.compile(r"\bfor[ \t]+([^;{}\n]*?)\brange[ \t]+([^;{}\n]+)")
RANGE_AGENTS_RE = re.compile(r"\bfor[ \t]+_[ \t]*,[ \t]*([a-z][A-Za-z0-9_]*)[ \t]*:=[ \t]*range[ \t]+([a-z][A-Za-z0-9_]*)\.Agents\b")
REGISTER_RE = re.compile(r"\b(?:[A-Za-z_][A-Za-z0-9_]*[Rr]egistry|registry)\.Register\(")
INSTANCE_TYPES = frozenset({"plugin.Module", "Module"})
STRUCT_DECL_RE = re.compile(r"^type[ \t]+([A-Za-z_][A-Za-z0-9_]*)[ \t]+struct[ \t]*\{", re.M)
SLICE_FIELD_RE = re.compile(r"^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]+\[\]([A-Za-z_][A-Za-z0-9_.]*)", re.M)
FUNC_DECL_RE = re.compile(r"\bfunc\b")
TYPE_TOKEN_RE = re.compile(r"^[*\[\]]*[A-Za-z_][A-Za-z0-9_.]*$")
VAR_DECL_RE = re.compile(
    r"^[ \t]*(?:var[ \t]+)?([a-z][A-Za-z0-9_]*)[ \t]+(\*?[A-Za-z_][A-Za-z0-9_.]*)[ \t]*(?:`[^`]*`)?[ \t]*$",
    re.M,
)
LITERAL_ASSIGN_RE = re.compile(
    r"\b([a-z][A-Za-z0-9_]*)[ \t]*:?=[ \t]*&?([A-Za-z_][A-Za-z0-9_.]*)[ \t]*\{"
)
AGENT_KEYS_BLOCK = re.compile(r"var agentKeys = \[\]string\{(.*?)\n\}", re.S)
QUOTED_KEY = re.compile(r'"([A-Za-z_][A-Za-z0-9_]*)"')
AGENT_SPEC_BLOCK = re.compile(r"^type AgentSpec struct \{(.*?)^\}", re.S | re.M)
PLUGINS_FIELD_RE = re.compile(r"\bPlugins\s+\[\](?:config\.)?PluginMount\b")
DECODE_PLUGINS_ASSIGN_RE = re.compile(
    r"\.Plugins(?:\s*,\s*[A-Za-z_][A-Za-z0-9_]*)?\s*=\s*pluginsField\("
)
MERGE_DECL_RE = re.compile(r"\bfunc\s+MergePluginMounts\s*\(")
MERGE_CALL_RE = re.compile(r"\bMergePluginMounts\s*\(")
BUILD_ALL_CALL_RE = re.compile(r"\.BuildAll\s*\(")
CALL_ASSIGN_RE = re.compile(
    r"^[ \t]*([A-Za-z_][A-Za-z0-9_]*(?:[ \t]*,[ \t]*[A-Za-z_][A-Za-z0-9_]*)*)"
    r"[ \t]*:?=[ \t]*(?:[A-Za-z_][A-Za-z0-9_]*\.)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*\(",
    re.M,
)
RANGE_PLUGINS_RE = re.compile(
    r"\brange[ \t]+([A-Za-z_][A-Za-z0-9_.]*)[ \t]*\.Plugins\b"
)
CHANGE_NOTE_MARKER = "reflect.DeepEqual"


def normalize(text):
    return " ".join(text.split())


def matching_close(text, start):
    depth = 0
    for index in range(start, len(text)):
        char = text[index]
        if char in "([{":
            depth += 1
        elif char in ")]}":
            depth -= 1
            if depth == 0:
                return index
    return None


def split_top_level(text):
    parts, current, depth = [], [], 0
    for char in text:
        if char in "([{":
            depth += 1
        elif char in ")]}":
            depth -= 1
        if char == "," and depth == 0:
            parts.append("".join(current))
            current = []
            continue
        current.append(char)
    parts.append("".join(current))
    return [part.strip() for part in parts if part.strip()]


def unqualified(type_name):
    return type_name.lstrip("*[]").rsplit(".", 1)[-1]


def literal_sources(code):
    names = {match.group(1) for match in PIPELINE_LITERAL_RE.finditer(code)}
    pending = True
    while pending:
        pending = False
        for match in PIPELINE_ALIAS_RE.finditer(code):
            target, source = match.group(1), match.group(2)
            if source in names and target not in names:
                names.add(target)
                pending = True
    return names


def forwards_resolved(code, offset, element, literal_names, exempt):
    if element.endswith("..."):
        operand = element[:-3].strip()
        base = SPREAD_BASE_RE.match(operand)
        if base is not None:
            operand = base.group(1)
        if operand in literal_names:
            return False, operand
        return not COMPOSITE_RE.search(element[:-3].strip()), None
    if not exempt or not IDENT_RE.match(element):
        return False, None
    body_start = code.rfind("\nfunc", 0, offset)
    body = code[body_start if body_start >= 0 else 0:offset]
    bound, laundered = False, None
    for match in FOR_RANGE_RE.finditer(body):
        names = [name.strip() for name in match.group(1).replace(":=", " ").split(",")]
        if element not in names:
            continue
        bound = True
        source = match.group(2).strip()
        if source in literal_names:
            laundered = source
    if bound and laundered is None:
        return True, None
    return False, laundered


def struct_field_elements(code):
    fields = {}
    for match in STRUCT_DECL_RE.finditer(code):
        open_at = code.find("{", match.end() - 1)
        close_at = matching_close(code, open_at) if open_at >= 0 else None
        if close_at is None:
            continue
        entry = fields.setdefault(match.group(1), {})
        for field in SLICE_FIELD_RE.finditer(code[open_at + 1:close_at]):
            entry[field.group(1)] = field.group(2)
    return fields


def parameter_pairs(code):
    pairs = []
    for match in FUNC_DECL_RE.finditer(code):
        position = match.end()
        while position < len(code) and code[position] in " \t\n":
            position += 1
        if position < len(code) and code[position] == "(":
            close_at = matching_close(code, position)
            if close_at is not None:
                pairs.extend(pairs_of_group(code[position + 1:close_at]))
                position = close_at + 1
                while position < len(code) and code[position] in " \t\n":
                    position += 1
        name = IDENT_PREFIX_RE.match(code, position)
        if name is not None:
            position = name.end()
        while True:
            while position < len(code) and code[position] in " \t\n":
                position += 1
            if position >= len(code) or code[position] != "(":
                break
            close_at = matching_close(code, position)
            if close_at is None:
                break
            pairs.extend(pairs_of_group(code[position + 1:close_at]))
            position = close_at + 1
    return pairs


def pairs_of_group(group):
    pairs = []
    for part in split_top_level(group):
        tokens = part.split()
        if len(tokens) < 2 or not TYPE_TOKEN_RE.match(tokens[-1]):
            continue
        for name in tokens[:-1]:
            if IDENT_RE.match(name):
                pairs.append((name, tokens[-1]))
    return pairs


def func_return_types(code):
    results = {}
    for match in FUNC_DECL_RE.finditer(code):
        position = match.end()
        while position < len(code) and code[position] in " \t\n":
            position += 1
        if position < len(code) and code[position] == "(":
            close_at = matching_close(code, position)
            if close_at is None:
                continue
            position = close_at + 1
            while position < len(code) and code[position] in " \t\n":
                position += 1
        name = IDENT_PREFIX_RE.match(code, position)
        if name is None:
            continue
        fn_name = name.group(0)
        position = name.end()
        while position < len(code) and code[position] in " \t\n":
            position += 1
        if position >= len(code) or code[position] != "(":
            continue
        close_at = matching_close(code, position)
        if close_at is None:
            continue
        position = close_at + 1
        while position < len(code) and code[position] in " \t":
            position += 1
        if position >= len(code) or code[position] in "{\n":
            continue
        if code[position] == "(":
            ret_close = matching_close(code, position)
            if ret_close is None:
                continue
            raw_rets = split_top_level(code[position + 1:ret_close])
            parsed = []
            for part in raw_rets:
                tokens = part.split()
                if tokens:
                    parsed.append(unqualified(tokens[-1]))
            if parsed:
                results.setdefault(fn_name, parsed)
        else:
            brace_at = code.find("{", position)
            newline_at = code.find("\n", position)
            end_at = brace_at if brace_at >= 0 and (newline_at < 0 or brace_at < newline_at) else newline_at
            if end_at is None or end_at < 0:
                continue
            tokens = code[position:end_at].split()
            if tokens:
                results.setdefault(fn_name, [unqualified(tokens[-1])])
    return results


def declared_types(code, func_returns=None):
    types = {}
    for name, type_name in parameter_pairs(code):
        types.setdefault(name, set()).add(unqualified(type_name))
    for match in VAR_DECL_RE.finditer(code):
        types.setdefault(match.group(1), set()).add(unqualified(match.group(2)))
    for match in LITERAL_ASSIGN_RE.finditer(code):
        types.setdefault(match.group(1), set()).add(unqualified(match.group(2)))
    if func_returns:
        for match in CALL_ASSIGN_RE.finditer(code):
            lhs = [part.strip() for part in match.group(1).split(",")]
            rets = func_returns.get(match.group(2))
            if not rets:
                continue
            for name, ret_type in zip(lhs, rets):
                if name != "_" and IDENT_RE.match(name) and ret_type:
                    types.setdefault(name, set()).add(ret_type)
    for match in RANGE_AGENTS_RE.finditer(code):
        var_name, base = match.group(1), match.group(2)
        candidates = types.get(base)
        if candidates and len(candidates) == 1:
            types.setdefault(var_name, set()).add("AgentSpec")
    return types


def declared_name_element(parts, types, fields):
    if len(parts) != 2:
        return None
    candidates = types.get(parts[0])
    if not candidates or len(candidates) != 1:
        return None
    return fields.get(next(iter(candidates)), {}).get(parts[1])


def load_registry(root, path):
    errors = []
    try:
        data = lib.load_json(path)
    except ValueError as exc:
        return None, [str(exc)]
    lib.validate_guard_metadata(data, root, REGISTRY_LABEL, errors)
    exceptions = data.get("exceptions") if isinstance(data, dict) else None
    if not isinstance(exceptions, list):
        errors.append("{}: 'exceptions' must be a list".format(REGISTRY_LABEL))
        exceptions = []
    registered = {}
    for index, entry in enumerate(exceptions):
        label = "{} exception[{}]".format(REGISTRY_LABEL, index)
        if not isinstance(entry, dict):
            errors.append("{}: must be an object".format(label))
            continue
        file_value = lib.require_field(entry, "file", label, errors, str)
        element = lib.require_field(entry, "element", label, errors, str)
        lib.validate_exception_metadata(entry, root, label, errors)
        if file_value is None or element is None:
            continue
        if not file_value.startswith(SCOPE_DIR + "/"):
            errors.append("{}: {!r} is outside the {}/ scope".format(label, file_value, SCOPE_DIR))
        if not os.path.isfile(os.path.join(root, file_value)):
            errors.append("{}: file {!r} does not exist".format(label, file_value))
        key = (file_value, normalize(element))
        if key in registered:
            errors.append("{}: duplicate registration of {!r} in {}".format(REGISTRY_LABEL, element, file_value))
            continue
        registered[key] = entry
    return registered, errors


def mounting_entry(root):
    try:
        golden = lib.load_json(os.path.join(root, GOLDEN_FILE))
    except ValueError as exc:
        return None, [str(exc)]
    if not isinstance(golden, dict):
        return None, ["{}: must be a JSON object".format(GOLDEN_LABEL)]
    mounting = golden.get("mounting")
    if not isinstance(mounting, dict):
        return None, ["{}: mounting is not registered: no invariant records that features mount through the module registry".format(GOLDEN_LABEL)]
    return mounting, []


def registration_errors(root, mounting, agent_keys):
    errors = []
    invariants = mounting.get("invariant")
    if not isinstance(invariants, list) or len(invariants) != INVARIANT_COUNT:
        errors.append("{}: mounting.invariant must carry the {} invariants, got {!r}".format(GOLDEN_LABEL, INVARIANT_COUNT, invariants))
        invariants = []
    for index, statement in enumerate(invariants):
        if not isinstance(statement, str) or "SHALL" not in statement:
            errors.append("{}: mounting.invariant[{}] must state its SHALL clause".format(GOLDEN_LABEL, index))
    gate = mounting.get("gate")
    if not isinstance(gate, str) or not gate.strip():
        errors.append("{}: mounting.gate must name the checking entry".format(GOLDEN_LABEL))
    elif not os.path.isfile(os.path.join(root, gate)):
        errors.append("{}: mounting.gate {!r} does not exist".format(GOLDEN_LABEL, gate))
    declaration = mounting.get("declaration")
    key = declaration.get("key") if isinstance(declaration, dict) else None
    if key != DECLARATION_KEY:
        errors.append("{}: mounting.declaration.key must be {!r}, got {!r}".format(GOLDEN_LABEL, DECLARATION_KEY, key))
    else:
        if agent_keys and key not in agent_keys:
            errors.append("{}: mounting.declaration.key {!r} is not accepted by {}".format(GOLDEN_LABEL, key, DECLARATION_FILE))
        field = key.capitalize()
        block = None
        spec_source = os.path.join(root, SPEC_FILE)
        if os.path.isfile(spec_source):
            block = AGENT_SPEC_BLOCK.search(lib.strip_go_comments(lib.read_text(spec_source)))
        if block is None:
            errors.append("{}: {} carries no AgentSpec block to anchor {!r}".format(GOLDEN_LABEL, SPEC_FILE, key))
        elif not re.search(r"\b" + field + r"\b", block.group(1)):
            errors.append("{}: mounting.declaration.key {!r} names no {} field of {}".format(GOLDEN_LABEL, key, field, SPEC_FILE))
    return errors


def registry_implementation(root, mounting):
    entries = mounting.get("registry_implementation")
    if not isinstance(entries, list):
        return [], ["{}: mounting.registry_implementation must be a list of the module registry implementation files".format(GOLDEN_LABEL)]
    errors, paths = [], []
    for index, entry in enumerate(entries):
        if not isinstance(entry, str) or not entry.startswith(SCOPE_DIR + "/"):
            errors.append("{}: mounting.registry_implementation[{}] must name a {} file".format(GOLDEN_LABEL, index, SCOPE_DIR))
            continue
        if not entry.endswith(".go"):
            errors.append("{}: mounting.registry_implementation[{}] {!r} is not a Go source".format(GOLDEN_LABEL, index, entry))
            continue
        if not os.path.isfile(os.path.join(root, entry)):
            errors.append("{}: mounting.registry_implementation[{}] {!r} does not exist".format(GOLDEN_LABEL, index, entry))
            continue
        paths.append(entry)
    return paths, errors


def pipeline_containers(root):
    containers, files = set(), []
    for path in lib.go_files(root, [SCOPE_DIR]):
        rel = lib.rel_path(root, path)
        files.append(rel)
        code = lib.scan_go_strings(lib.strip_go_comments(lib.read_text(path)))
        for pattern in PIPELINE_DECLARATIONS:
            for match in pattern.finditer(code):
                for name in match.group(1).split(","):
                    containers.add(name.strip())
    return containers, files


def mount_violations(root, containers, files, forwarded):
    found = []
    for rel in files:
        code = lib.scan_go_strings(lib.strip_go_comments(lib.read_text(os.path.join(root, rel))))
        literal_names = literal_sources(code)
        for match in APPEND_RE.finditer(code):
            open_at = match.end() - 1
            close_at = matching_close(code, open_at)
            if close_at is None:
                continue
            args = split_top_level(code[open_at + 1:close_at])
            if len(args) < 2:
                continue
            target = args[0]
            if not LITERAL_TARGET_RE.match(target):
                tail = TAIL_IDENT_RE.search(target)
                if tail is None or tail.group(1) not in containers:
                    continue
            for element in args[1:]:
                forwarded_ok, laundered = forwards_resolved(code, match.start(), element, literal_names, rel in forwarded)
                if forwarded_ok:
                    continue
                if element.endswith("..."):
                    form = "spread"
                    note = ", a name this file binds from a []plugin.Module literal" if laundered else ""
                else:
                    form = "composite literal" if COMPOSITE_RE.search(element) else "concrete member"
                    note = ", forwarded from {!r}, which this file binds from a []plugin.Module literal".format(laundered) if laundered else ""
                found.append((rel, lib.line_of(code, match.start()), form, normalize(element), note))
        if rel not in forwarded:
            for match in PIPELINE_LITERAL_RE.finditer(code):
                found.append((rel, lib.line_of(code, match.start()), "composite literal", normalize(match.group(0)), ", a module literal outside the registry implementation"))
            for match in REGISTER_RE.finditer(code):
                found.append((rel, lib.line_of(code, match.start()), "registry call", ".Register(", ", a direct registration outside the registry implementation"))
    return found


def declaration_liveness(root):
    errors, agent_keys = [], []

    decode_path = os.path.join(root, DECLARATION_FILE)
    decode_source = ""
    if not os.path.isfile(decode_path):
        errors.append("R5b C1 {}: does not exist".format(DECLARATION_FILE))
    else:
        decode_source = lib.strip_go_comments(lib.read_text(decode_path))
        block = AGENT_KEYS_BLOCK.search(decode_source)
        if block is None:
            errors.append("R5b C1 {}: the agentKeys block is missing".format(DECLARATION_FILE))
        else:
            agent_keys = QUOTED_KEY.findall(block.group(1))
            if DECLARATION_KEY not in agent_keys:
                errors.append("R5b C1 {}: agentKeys does not accept {!r}, so the declaration has no key".format(DECLARATION_FILE, DECLARATION_KEY))
        if not DECODE_PLUGINS_ASSIGN_RE.search(decode_source):
            errors.append("R5b C3 {}: decodeAgent does not assign pluginsField(...) into AgentSpec.Plugins".format(DECLARATION_FILE))

    spec_path = os.path.join(root, SPEC_FILE)
    if not os.path.isfile(spec_path):
        errors.append("R5b C2 {}: does not exist".format(SPEC_FILE))
    else:
        spec_source = lib.strip_go_comments(lib.read_text(spec_path))
        spec_block = AGENT_SPEC_BLOCK.search(spec_source)
        if spec_block is None:
            errors.append("R5b C2 {}: the AgentSpec struct is missing".format(SPEC_FILE))
        elif not PLUGINS_FIELD_RE.search(spec_block.group(1)):
            errors.append("R5b C2 {}: AgentSpec does not declare Plugins []PluginMount".format(SPEC_FILE))

    merge_path = os.path.join(root, PLUGIN_MOUNT_FILE)
    if not os.path.isfile(merge_path):
        errors.append("R5b C4 {}: does not exist".format(PLUGIN_MOUNT_FILE))
    else:
        merge_source = lib.strip_go_comments(lib.read_text(merge_path))
        if not MERGE_DECL_RE.search(merge_source):
            errors.append("R5b C4 {}: MergePluginMounts is not declared".format(PLUGIN_MOUNT_FILE))

    consumers, rejected = [], []
    fields, sources, func_returns = {}, [], {}
    for path in lib.go_files(root, list(PRODUCT_DIRS)):
        code = lib.strip_go_comments(lib.read_text(path))
        sources.append((lib.rel_path(root, path), code))
        for type_name, mapping in struct_field_elements(code).items():
            fields.setdefault(type_name, {}).update(mapping)
        for fn_name, rets in func_return_types(code).items():
            func_returns.setdefault(fn_name, rets)
    assembly_merges = False
    assembly_builds = False
    field = DECLARATION_KEY.capitalize()
    for rel, code in sources:
        if rel.startswith(SCOPE_DIR + "/"):
            if MERGE_CALL_RE.search(code):
                assembly_merges = True
            if BUILD_ALL_CALL_RE.search(code):
                assembly_builds = True
        if rel.startswith("api/config/"):
            continue
        types = declared_types(code, func_returns)
        for number, line in enumerate(code.splitlines(), 1):
            if CHANGE_NOTE_MARKER in line:
                continue
            match = RANGE_PLUGINS_RE.search(line)
            if match is None:
                continue
            subject = "{}.{}".format(match.group(1), field)
            element = declared_name_element(subject.split("."), types, fields)
            where = "{}:{}".format(rel, number)
            if element is None:
                rejected.append((where, subject, "resolves to no type that declares it"))
            elif element in INSTANCE_TYPES:
                rejected.append((where, subject, "reads a {} field, a module instance collection".format(element)))
            else:
                consumers.append(where)
    if not assembly_merges:
        errors.append("R5b C4 {}/: no production code calls MergePluginMounts".format(SCOPE_DIR))
    if not assembly_builds:
        errors.append("R5b C4 {}/: no production code calls registry.BuildAll".format(SCOPE_DIR))
    if not consumers:
        errors.append("R5b C4: no production code iterates the declared names (range <expr>.Plugins); the declaration is a dead field")
    for where, subject, why in rejected:
        errors.append("R5b C4 {}: range {} {} - the declared name set is not what it reads; the declaration stays a dead field".format(where, subject, why))
    return errors, agent_keys, consumers


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=".")
    parser.add_argument("--registry", default=DEFAULT_REGISTRY)
    args = parser.parse_args(argv)

    root = os.path.abspath(args.root)
    registry_path = args.registry if os.path.isabs(args.registry) else os.path.join(root, args.registry)
    registered, errors = load_registry(root, registry_path)
    if registered is None:
        for error in errors:
            print("ERROR: " + error)
        print("check_plugin_mounting: registry unusable")
        return 1

    consumers, containers, files, skipped, violations = [], set(), [], [], []
    mounting, mounting_errors = mounting_entry(root)
    errors.extend(mounting_errors)
    if not mounting_errors:
        mounting = mounting or {}
        liveness_errors, agent_keys, consumers = declaration_liveness(root)
        errors.extend(liveness_errors)
        errors.extend(registration_errors(root, mounting, agent_keys))
        skipped, impl_errors = registry_implementation(root, mounting)
        errors.extend(impl_errors)
        containers, files = pipeline_containers(root)
        if not containers:
            errors.append("R5a {}/: no []plugin.Module pipeline collection was derived; the type anchor this rule reads is gone".format(SCOPE_DIR))
        seen = set()
        violations = mount_violations(root, containers, files, set(skipped))
        for rel, lineno, form, element, note in violations:
            key = (rel, element)
            if key in registered:
                seen.add(key)
                continue
            errors.append("{}:{}: R5a module collection takes a {} {!r}{}; forward a resolved collection or register the breakthrough in {}".format(rel, lineno, form, element, note, DEFAULT_REGISTRY))
        for key in sorted(registered):
            if key not in seen:
                errors.append("R5a registered exception for {!r} in {} no longer matches a mount; remove the stale exception".format(key[1], key[0]))

    for error in errors:
        print("ERROR: " + error)
    print(
        "check_plugin_mounting: go_files={} containers={} mounts={} consumers={} exceptions={} registry_impl={} present={} errors={}".format(
            len(files), len(containers), len(violations), len(consumers),
            len(registered), len(skipped),
            sum(1 for entry in skipped if os.path.isfile(os.path.join(root, entry))),
            len(errors),
        )
    )
    if errors:
        print("check_plugin_mounting: {} error(s)".format(len(errors)))
        return 1
    print("check_plugin_mounting: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
