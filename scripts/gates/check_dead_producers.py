#!/usr/bin/env python3
"""check_dead_producers.py — no production function or method stands without a consumer.

Every scanned package directory owns only the non-test production Go files placed
directly inside that directory (never subdirectories). Unexported functions and
methods must be reachable in pure same-package production code from live package
roots (init/main, file-level references, live interface implementations, and
consumed exported declarations); no *_test.go file or foreign same-name token may
keep an unexported symbol alive.

Exported functions and methods accept consumers only from non-test production Go
files in another directory that import the target package's full module path
(from go.mod when present, or exact package directory path otherwise), excluding
blank (`_`) imports and skeleton_assert* files. No *_test.go file (whether same
package or external `<pkg>_test`) may keep a production symbol alive.

Methods are tracked per `(receiver_type, method_name)` rather than by bare name.
A receiver type must itself be reachable in production code (or imported
externally if exported) before any of its methods—including built-in implicit
standard/framework interface methods—can be live. Same-package methods sharing a
name are disambiguated by receiver liveness, interface satisfaction / compile-time
interface assertions, and lightweight receiver type inference.
"""
from __future__ import annotations

import argparse
import collections
import json
import os
import re
import subprocess
import sys

import guard_checklib as lib

GOLDEN_FILE = "golden/runtime/dead_producers.json"
SCHEMA_VERSION = 1
TOKEN = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
BARE_IDENT = re.compile(r"(?<![.\w])([A-Za-z_][A-Za-z0-9_]*)")
FUNC = re.compile(
    r"^func[ \t]+(?:\(([^)]*)\)[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]*\(",
    re.M,
)
PACKAGE_RE = re.compile(r"^package[ \t]+([A-Za-z_][A-Za-z0-9_]*)", re.M)
GO_MOD_RE = re.compile(r"^module[ \t]+(\S+)", re.M)
IMPORT_BLOCK_RE = re.compile(r"\bimport[ \t]*\((.*?)\)", re.S)
IMPORT_SINGLE_RE = re.compile(r'^import[ \t]+(?:([A-Za-z_][A-Za-z0-9_]*|\.)[ \t]+)?"([^"]+)"', re.M)
IMPORT_LINE_RE = re.compile(r'^[ \t]*(?:([A-Za-z_][A-Za-z0-9_]*|\.)[ \t]+)?"([^"]+)"', re.M)
STRUCT_START_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]+struct[ \t]*\{")
INTERFACE_START_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]+interface[ \t]*\{")
ANON_INTERFACE_RE = re.compile(r"\binterface[ \t]*\{([^{}]*)\}", re.S)
TYPE_DECL_RE = re.compile(r"^[ \t]*type[ \t]+([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]+(=?[ \t]*[^\n{]+)", re.M)
METHOD_IN_INTERFACE = re.compile(r"^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]*\(", re.M)
EMBED_IN_INTERFACE = re.compile(r"^[ \t]*((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)[ \t]*$", re.M)
IFACE_ASSERT_RE = re.compile(
    r"^[ \t]*(?:var[ \t]+)?_[ \t]+((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)"
    r"[ \t]*=[ \t]*(?:\(\*([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\)\(nil\)|&?([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\{)",
    re.M,
)
SELECTOR_RE = re.compile(
    r"(\(?[A-Za-z_][A-Za-z0-9_]*(?:\{\}|\([^()]*\))?\)?"
    r"(?:\.[A-Za-z_][A-Za-z0-9_]*(?:\([^()]*\))?)+)"
)
VAR_DECL_RE = re.compile(r"\bvar[ \t]+([A-Za-z_][A-Za-z0-9_]*(?:[ \t]*,[ \t]*[A-Za-z_][A-Za-z0-9_]*)*)[ \t]+([^\n=;{}]+)")
SHORT_LIT_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*&?((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]*\{")
SHORT_NEW_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*new\([ \t]*((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]*\)")
SHORT_MAP_LIT_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*(?:map\[[^\]]*\]|\[\])\*?((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?[ \t]*\{")
SHORT_FUNC_LIT_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*func[ \t]*\([^)\n]*\)[ \t]*(?:\(([^)\n]*)\)|([A-Za-z0-9_.*\[\] ,]+))[ \t]*\{")
SHORT_MAKE_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*make\([ \t]*(?:\[\]|map\[[^\]]*\])[ \t]*\*?((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)")
SHORT_APPEND_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*append\([ \t]*((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)\([ \t]*nil[ \t]*\)")
SHORT_CALL_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*(?:[ \t]*,[ \t]*[A-Za-z_][A-Za-z0-9_]*)*)[ \t]*:?=[ \t]*([A-Za-z_][A-Za-z0-9_]*(?:\([^()]*\))?(?:\.[A-Za-z_][A-Za-z0-9_]*(?:\([^()]*\))?)*)[ \t]*\(")
SHORT_ASSIGN_VAR_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)(?:\[[^\]]*\])?[ \t]*$", re.M)
TYPE_ASSERT_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)(?:[ \t]*,[ \t]*[A-Za-z_][A-Za-z0-9_]*)?[ \t]*:?=[ \t]*[A-Za-z_][A-Za-z0-9_.]*\.\([ \t]*\*?((?:[A-Za-z_][A-Za-z0-9_]*\.)?[A-Za-z_][A-Za-z0-9_]*)[ \t]*\)")
RANGE_VAR_RE = re.compile(r"\bfor[ \t]+(?:[A-Za-z_][A-Za-z0-9_]*[ \t]*,[ \t]*)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*:?=[ \t]*range[ \t]+([A-Za-z_][A-Za-z0-9_.]*)")
TYPE_TOKEN_RE = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)")
GO_KEYWORDS = frozenset({
    "break", "case", "chan", "const", "continue", "default", "defer", "else",
    "fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
    "map", "package", "range", "return", "select", "struct", "switch", "type",
    "var", "true", "false", "nil", "iota",
})
GO_BUILTINS = frozenset({
    "any", "bool", "byte", "comparable", "complex64", "complex128", "error",
    "float32", "float64", "int", "int8", "int16", "int32", "int64", "rune",
    "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
    "append", "cap", "clear", "close", "complex", "copy", "delete", "imag",
    "len", "make", "max", "min", "new", "panic", "print", "println", "real",
    "recover",
})
IMPLICIT_INTERFACE_METHODS = frozenset({
    "MarshalJSON", "UnmarshalJSON", "MarshalYAML", "UnmarshalYAML",
    "MarshalText", "UnmarshalText", "Error", "String", "Unwrap",
})
SKELETON_PREFIX = "skeleton_assert"
ALWAYS_ROOT = frozenset(("init", "main"))
REASON_MIN_CHARS = 20


class CheckError(RuntimeError):
    """The checker cannot judge: an input it reads is missing or unusable."""


def skeleton(path):
    """Whether the file is a skeleton assertion rather than a production consumer."""
    return os.path.basename(path).startswith(SKELETON_PREFIX)


def files_under(root, names, include_tests=False):
    """The Go files under the named roots, with one canonical spelling per path."""
    out = []
    for path in lib.go_files(root, names, include_tests=include_tests):
        canonical = os.path.normpath(path)
        if canonical not in out:
            out.append(canonical)
    return sorted(out)


def direct_go_files(root, directory, include_tests=False):
    """The Go files placed directly inside `directory` (never subdirectories)."""
    pkg_dir = os.path.normpath(os.path.join(root, directory))
    if not os.path.isdir(pkg_dir):
        return []
    out = []
    for filename in sorted(os.listdir(pkg_dir)):
        if not filename.endswith(".go"):
            continue
        if not include_tests and filename.endswith("_test.go"):
            continue
        full = os.path.normpath(os.path.join(pkg_dir, filename))
        if os.path.isfile(full):
            out.append(full)
    return out


def masked(text):
    """Blank Go comments and string literals, keeping every offset and newline."""
    return lib.scan_go_strings(lib.strip_go_comments(text))


def strip_generic(type_expr):
    """Strip pointer, slice, map-value prefixes and generic type parameters."""
    text = type_expr.strip()
    while text.startswith("*") or text.startswith("[]"):
        if text.startswith("*"):
            text = text[1:].strip()
        else:
            text = text[2:].strip()
    if text.startswith("map["):
        close = matching_delim(text, 3, "[", "]")
        if close is not None:
            return strip_generic(text[close + 1:])
    if "[" in text:
        text = text.split("[", 1)[0].strip()
    return text


def unqualified(type_expr):
    """Return the bare type name of a possibly qualified Go type expression."""
    text = strip_generic(type_expr)
    if "." in text:
        text = text.rsplit(".", 1)[1]
    return text.strip()


def matching_delim(text, start, open_ch, close_ch):
    """Return index of matching close delimiter starting at open_ch."""
    depth = 0
    for idx in range(start, len(text)):
        ch = text[idx]
        if ch == open_ch:
            depth += 1
        elif ch == close_ch:
            depth -= 1
            if depth == 0:
                return idx
    return None


def split_top_level(text, sep=","):
    """Split text on sep outside nested (), [] and {}."""
    parts = []
    start = 0
    depth = 0
    for idx, ch in enumerate(text):
        if ch in "([{":
            depth += 1
        elif ch in ")]}":
            depth -= 1
        elif ch == sep and depth == 0:
            item = text[start:idx].strip()
            if item:
                parts.append(item)
            start = idx + 1
    tail = text[start:].strip()
    if tail:
        parts.append(tail)
    return parts


def parse_go_mod_module(root):
    """Read module path from root/go.mod when present."""
    path = os.path.join(root, "go.mod")
    if not os.path.isfile(path):
        return None
    match = GO_MOD_RE.search(lib.read_text(path))
    return match.group(1).strip() if match else None


def parse_package_name(comment_stripped):
    """Return declared package name or empty string."""
    match = PACKAGE_RE.search(comment_stripped)
    return match.group(1) if match else ""


def parse_imports(comment_stripped):
    """Return dict[import_path, set[alias]] excluding blank '_' imports.

    Alias is '' for an unaliased import (uses the target package name), '.' for
    a dot import, or the explicit local qualifier name.
    """
    imports = collections.defaultdict(set)
    for block in IMPORT_BLOCK_RE.finditer(comment_stripped):
        for match in IMPORT_LINE_RE.finditer(block.group(1)):
            alias, path = match.group(1) or "", match.group(2)
            if alias == "_":
                continue
            imports[path].add(alias)
    for match in IMPORT_SINGLE_RE.finditer(comment_stripped):
        alias, path = match.group(1) or "", match.group(2)
        if alias == "_":
            continue
        imports[path].add(alias)
    return imports


def receiver_info(recv_raw):
    """Extract (receiver_var_name, normalized_receiver_type) from receiver clause."""
    if not recv_raw:
        return "", ""
    tokens = recv_raw.strip().split()
    if not tokens:
        return "", ""
    if len(tokens) == 1:
        return "", unqualified(tokens[0])
    return tokens[0], unqualified(tokens[-1])


def body_span(text, after):
    """The span of the function body that follows `after`, paren and bracket aware."""
    depth = 0
    index = after
    length = len(text)
    while index < length:
        char = text[index]
        if char in "([":
            depth += 1
        elif char in ")]":
            depth -= 1
        elif char == "{" and depth == 0:
            break
        index += 1
    if index >= length:
        return None
    opening = index
    depth = 0
    while index < length:
        if text[index] == "{":
            depth += 1
        elif text[index] == "}":
            depth -= 1
            if depth == 0:
                return opening, index + 1
        index += 1
    return None


def parse_params_and_returns(text, open_paren):
    """Parse parameter type map and return type list from a func signature."""
    close_paren = matching_delim(text, open_paren, "(", ")")
    if close_paren is None:
        return {}, [], None
    params = {}
    for part in split_top_level(text[open_paren + 1:close_paren]):
        tokens = part.split()
        if len(tokens) >= 2:
            raw_type = " ".join(tokens[1:])
            t_name = unqualified(raw_type)
            for pname in [x.strip() for x in tokens[0].split(",")]:
                if pname and pname != "_":
                    params[pname] = t_name
            if "," in part:
                # Handle `a, b *Type`
                parts_space = part.rsplit(None, 1)
                if len(parts_space) == 2:
                    rhs = unqualified(parts_space[1])
                    for pname in [x.strip() for x in parts_space[0].split(",")]:
                        if re.match(r"^[A-Za-z_][A-Za-z0-9_]*$", pname) and pname != "_":
                            params[pname] = rhs
    pos = close_paren + 1
    while pos < len(text) and text[pos] in " \t":
        pos += 1
    returns = []
    if pos < len(text) and text[pos] == "(":
        ret_close = matching_delim(text, pos, "(", ")")
        if ret_close is not None:
            for part in split_top_level(text[pos + 1:ret_close]):
                tokens = part.split()
                if tokens:
                    returns.append(unqualified(tokens[-1]))
            pos = ret_close + 1
    elif pos < len(text) and text[pos] not in "{\n":
        brace_at = text.find("{", pos)
        nl_at = text.find("\n", pos)
        end_at = brace_at if brace_at >= 0 and (nl_at < 0 or brace_at < nl_at) else nl_at
        if end_at is None or end_at < 0:
            end_at = len(text)
        sig_ret = text[pos:end_at].strip()
        if sig_ret:
            returns.append(unqualified(sig_ret.split()[0]))
    return params, returns, pos


def declarations(text):
    """Every `func` declaration of one file with receiver, signature and body."""
    found = []
    for match in FUNC.finditer(text):
        open_paren = match.end() - 1
        span = body_span(text, open_paren)
        if span is None:
            continue
        recv_var, recv_type = receiver_info(match.group(1))
        name = match.group(2)
        params, returns, _ = parse_params_and_returns(text, open_paren)
        if recv_var and recv_type:
            params[recv_var] = recv_type
        sig_text = text[match.start():span[0]]
        found.append({
            "recv": recv_type,
            "recv_var": recv_var,
            "name": name,
            "start": match.start(),
            "end": span[1],
            "sig": sig_text,
            "body": text[span[0]:span[1]],
            "params": params,
            "returns": returns,
        })
    return found


def blank_ranges(text, ranges):
    """Blank out [start, end) ranges while preserving offsets and newlines."""
    buf = list(text)
    for start, end in ranges:
        for offset in range(start, min(end, len(buf))):
            if buf[offset] != "\n":
                buf[offset] = " "
    return "".join(buf)


def file_level(text, decls):
    """File code with function declarations and blank interface assertions blanked."""
    ranges = [(d["start"], d["end"]) for d in decls]
    for match in IFACE_ASSERT_RE.finditer(text):
        ranges.append((match.start(), match.end()))
    return blank_ranges(text, ranges)


def parse_struct_info(text):
    """Extract struct field types, embedded types, and type definition targets."""
    fields = collections.defaultdict(dict)
    embeds = collections.defaultdict(set)
    type_refs = collections.defaultdict(set)
    declared_types = set()

    for match in STRUCT_START_RE.finditer(text):
        type_name = match.group(1)
        declared_types.add(type_name)
        open_brace = match.end() - 1
        close_brace = matching_delim(text, open_brace, "{", "}")
        if close_brace is None:
            continue
        inner = text[open_brace + 1:close_brace]
        for raw_line in inner.splitlines():
            line = raw_line.strip()
            if not line:
                continue
            # Strip trailing struct tag placeholder spaces
            parts = line.split()
            if not parts:
                continue
            if len(parts) == 1:
                emb = unqualified(parts[0])
                if emb and emb not in GO_BUILTINS and emb not in GO_KEYWORDS:
                    embeds[type_name].add(emb)
                    fields[type_name].setdefault(emb, emb)
                    type_refs[type_name].add(emb)
            else:
                fname = parts[0]
                ftype_raw = " ".join(parts[1:])
                ftype = unqualified(ftype_raw)
                if re.match(r"^[A-Za-z_][A-Za-z0-9_]*$", fname):
                    fields[type_name][fname] = ftype
                for tok in TOKEN.findall(ftype_raw):
                    if tok not in GO_BUILTINS and tok not in GO_KEYWORDS:
                        type_refs[type_name].add(tok)

    for match in INTERFACE_START_RE.finditer(text):
        declared_types.add(match.group(1))

    for match in TYPE_DECL_RE.finditer(text):
        type_name = match.group(1)
        rhs = match.group(2).strip()
        if rhs.startswith("struct") or rhs.startswith("interface"):
            continue
        declared_types.add(type_name)
        for tok in TOKEN.findall(rhs):
            if tok not in GO_BUILTINS and tok not in GO_KEYWORDS:
                type_refs[type_name].add(tok)
    return declared_types, fields, embeds, type_refs


def collect_interfaces(paths_texts):
    """Collect non-empty named interfaces and anonymous interfaces across the repo."""
    named = {}
    anon = []
    for path, text in paths_texts.items():
        if skeleton(path):
            continue
        for match in INTERFACE_START_RE.finditer(text):
            iname = match.group(1)
            open_brace = match.end() - 1
            close_brace = matching_delim(text, open_brace, "{", "}")
            if close_brace is None:
                continue
            inner = text[open_brace + 1:close_brace]
            methods = set(METHOD_IN_INTERFACE.findall(inner))
            embeds = set(EMBED_IN_INTERFACE.findall(inner))
            if methods or embeds:
                entry = named.setdefault(iname, {"methods": set(), "embeds": set(), "paths": set()})
                entry["methods"].update(methods)
                entry["embeds"].update(embeds)
                entry["paths"].add(path)
        for match in ANON_INTERFACE_RE.finditer(text):
            methods = set(METHOD_IN_INTERFACE.findall(match.group(1)))
            if methods:
                anon.append(methods)
    # Expand embedded named interfaces to fixpoint
    changed = True
    while changed:
        changed = False
        for info in named.values():
            for emb in list(info["embeds"]):
                emb_name = emb.rsplit(".", 1)[-1]
                other = named.get(emb_name)
                if other and not other["methods"].issubset(info["methods"]):
                    info["methods"].update(other["methods"])
                    changed = True
    result = {}
    for iname, info in named.items():
        if info["methods"]:
            result[iname] = info["methods"]
    return result, anon


def parse_iface_assertions(text):
    """Return list of (interface_name_unqualified, receiver_type_unqualified)."""
    out = []
    for match in IFACE_ASSERT_RE.finditer(text):
        iname = unqualified(match.group(1))
        tname = match.group(2) or match.group(3)
        if iname and tname:
            out.append((iname, unqualified(tname)))
    return out


def producer_name(recv, name):
    """Human-readable producer identifier."""
    return "{}.{}".format(recv, name) if recv else name


def is_exported(name):
    return bool(name) and name[0].isupper()


def package_dirs(root, roots):
    """Every directory under the scanned roots that directly holds a production Go file."""
    skipped = []
    found = []
    for name in roots:
        if not os.path.isdir(os.path.join(root, name)):
            raise CheckError("the scanned package {!r} does not exist".format(name))
        files = [path for path in files_under(root, [name]) if not skeleton(path)]
        if not files:
            skipped.append(name)
        for path in files:
            directory = lib.rel_path(root, os.path.dirname(os.path.abspath(path)))
            if directory not in found:
                found.append(directory)
    return sorted(found), sorted(skipped)


def scan(root, roots):
    """Declarations and type metadata per strict single-directory package."""
    directories, skipped = package_dirs(root, roots)
    packages = collections.OrderedDict()
    for directory in directories:
        files = [path for path in direct_go_files(root, directory, include_tests=False) if not skeleton(path)]
        table = collections.OrderedDict()
        pkg_name = ""
        all_types = set()
        fields = collections.defaultdict(dict)
        embeds = collections.defaultdict(set)
        type_refs = collections.defaultdict(set)
        func_returns = {}
        file_level_texts = []
        iface_asserts = []
        for path in files:
            raw = lib.read_text(path)
            no_comments = lib.strip_go_comments(raw)
            if not pkg_name:
                pkg_name = parse_package_name(no_comments)
            text = lib.scan_go_strings(no_comments)
            decls = declarations(text)
            for d in decls:
                key = (d["recv"], d["name"])
                table.setdefault(key, []).append((path, d))
                if not d["recv"] and d["returns"]:
                    func_returns.setdefault(d["name"], d["returns"])
                elif d["recv"] and d["returns"]:
                    func_returns.setdefault("{}.{}".format(d["recv"], d["name"]), d["returns"])
            t_set, t_fields, t_embeds, t_refs = parse_struct_info(text)
            all_types.update(t_set)
            for tn, fmap in t_fields.items():
                fields[tn].update(fmap)
            for tn, eset in t_embeds.items():
                embeds[tn].update(eset)
            for tn, rset in t_refs.items():
                type_refs[tn].update(rset)
            iface_asserts.extend(parse_iface_assertions(text))
            file_level_texts.append((path, file_level(text, decls)))
        packages[directory] = {
            "files": files,
            "file_set": set(files),
            "pkg_name": pkg_name,
            "table": table,
            "types": all_types,
            "fields": fields,
            "embeds": embeds,
            "type_refs": type_refs,
            "func_returns": func_returns,
            "file_level": file_level_texts,
            "iface_asserts": iface_asserts,
        }
    return packages, skipped


def load_external_interfaces(root, mod_path, import_paths):
    """Load real interface definitions from imported stdlib/framework packages via go list."""
    if not mod_path or not import_paths:
        return {}, []
    targets = sorted(
        ip for ip in import_paths
        if ip in ("io", "flag", "errors") or ip.startswith("trpc.group/trpc-go/trpc-agent-go/")
    )
    if not targets:
        return {}, []
    try:
        proc = subprocess.run(
            ["go", "list", "-f", "{{.ImportPath}}={{.Dir}}"] + targets,
            cwd=root, capture_output=True, text=True, check=False,
        )
    except OSError:
        return {}, []
    if proc.returncode != 0:
        return {}, []
    named = {}
    anon = []
    for line in proc.stdout.splitlines():
        if "=" not in line:
            continue
        ip, pkg_dir = line.split("=", 1)
        if not pkg_dir or not os.path.isdir(pkg_dir):
            continue
        for fname in sorted(os.listdir(pkg_dir)):
            if not fname.endswith(".go") or fname.endswith("_test.go"):
                continue
            fpath = os.path.join(pkg_dir, fname)
            if not os.path.isfile(fpath):
                continue
            try:
                text = masked(lib.read_text(fpath))
            except (OSError, UnicodeError):
                continue
            for match in INTERFACE_START_RE.finditer(text):
                iname = match.group(1)
                if not is_exported(iname):
                    continue
                open_brace = match.end() - 1
                close_brace = matching_delim(text, open_brace, "{", "}")
                if close_brace is None:
                    continue
                inner = text[open_brace + 1:close_brace]
                methods = set(METHOD_IN_INTERFACE.findall(inner))
                embeds = set(EMBED_IN_INTERFACE.findall(inner))
                if methods or embeds:
                    entry = named.setdefault(iname, {"methods": set(), "embeds": set()})
                    entry["methods"].update(methods)
                    entry["embeds"].update(embeds)
            if ip == "errors":
                for match in ANON_INTERFACE_RE.finditer(text):
                    methods = set(METHOD_IN_INTERFACE.findall(match.group(1)))
                    if methods:
                        anon.append(methods)
    changed = True
    while changed:
        changed = False
        for info in named.values():
            for emb in list(info["embeds"]):
                other = named.get(emb.rsplit(".", 1)[-1])
                if other and not other["methods"].issubset(info["methods"]):
                    info["methods"].update(other["methods"])
                    changed = True
    return {iname: info["methods"] for iname, info in named.items() if info["methods"]}, anon


def iter_selector_steps(text):
    """Yield (receiver_expr, member_name) for every `.member` in selector chains.

    Parenthesized arguments and struct literals are balanced explicitly so nested
    calls like `strings.Join(turn.inputTexts(), sep)` or `a.B(f(x)).C()` never
    drop a step or fuse unrelated receivers.
    """
    n = len(text)
    i = 0
    while i < n:
        ch = text[i]
        if ch == "(":
            # Support `(Type{}).Method`
            close = matching_delim(text, i, "(", ")")
            if close is not None and close + 1 < n and text[close + 1] == ".":
                inner = text[i + 1:close].strip()
                if inner.endswith("{}"):
                    expr = inner
                    pos = close + 1
                    while pos < n and text[pos] == ".":
                        m = TYPE_TOKEN_RE.match(text, pos + 1)
                        if not m:
                            break
                        member = m.group(1)
                        yield (expr, member)
                        pos = m.end()
                        if pos < n and text[pos] == "(":
                            c2 = matching_delim(text, pos, "(", ")")
                            if c2 is None:
                                break
                            expr = "{}.{}()".format(expr, member)
                            pos = c2 + 1
                        else:
                            expr = "{}.{}".format(expr, member)
                    i = pos
                    continue
            i += 1
            continue
        if ch.isalpha() or ch == "_":
            # Do not start mid-identifier or after a dot
            if i > 0 and (text[i - 1].isalnum() or text[i - 1] in "_."):
                i += 1
                continue
            m = TYPE_TOKEN_RE.match(text, i)
            head = m.group(1)
            pos = m.end()
            if head in GO_KEYWORDS:
                i = pos
                continue
            if pos < n and text[pos] == "{":
                cb0 = matching_delim(text, pos, "{", "}")
                if cb0 is not None and cb0 + 1 < n and text[cb0 + 1] == ".":
                    yield from iter_selector_steps(text[pos + 1:cb0])
                    expr = head + "{}"
                    pos = cb0 + 1
                else:
                    i = pos + 1
                    continue
            elif pos < n and text[pos] == "[":
                cb = matching_delim(text, pos, "[", "]")
                if cb is not None and cb + 1 < n and text[cb + 1] == ".":
                    expr = head
                    pos = cb + 1
                else:
                    i = pos + 1
                    continue
            elif pos < n and text[pos] == "(":
                c0 = matching_delim(text, pos, "(", ")")
                if c0 is not None and c0 + 1 < n and text[c0 + 1] == ".":
                    expr = head + "()"
                    pos = c0 + 1
                else:
                    # Descend into the call's arguments instead of skipping them
                    i = pos + 1
                    continue
            else:
                expr = head
            # Walk `.step` chain if present
            if pos < n and text[pos] == ".":
                # Emit steps from left to right while descending into call arguments
                while pos < n and text[pos] == ".":
                    m2 = TYPE_TOKEN_RE.match(text, pos + 1)
                    if not m2:
                        pos += 1
                        break
                    member = m2.group(1)
                    yield (expr, member)
                    pos = m2.end()
                    if pos < n and text[pos] == "(":
                        c2 = matching_delim(text, pos, "(", ")")
                        if c2 is None:
                            break
                        # Also scan arguments inside (...) for nested selector steps
                        yield from iter_selector_steps(text[pos + 1:c2])
                        expr = "{}.{}()".format(expr, member)
                        pos = c2 + 1
                    elif pos < n and text[pos] == "[":
                        cb2 = matching_delim(text, pos, "[", "]")
                        if cb2 is None:
                            break
                        yield from iter_selector_steps(text[pos + 1:cb2])
                        expr = "{}.{}".format(expr, member)
                        pos = cb2 + 1
                    elif pos < n and text[pos] == "{":
                        cb2 = matching_delim(text, pos, "{", "}")
                        if cb2 is None:
                            break
                        yield from iter_selector_steps(text[pos + 1:cb2])
                        expr = "{}.{}{{}}".format(expr, member)
                        pos = cb2 + 1
                    else:
                        expr = "{}.{}".format(expr, member)
                i = pos
                continue
            i = pos
            continue
        i += 1


def lookup_func_returns(type_name, method_name, func_returns, embeds, seen=None):
    """Look up method return types directly or via embedded struct types."""
    if not func_returns:
        return None
    if seen is None:
        seen = set()
    if type_name in seen:
        return None
    seen.add(type_name)
    key = "{}.{}".format(type_name, method_name)
    if key in func_returns:
        return func_returns[key]
    for emb in sorted(embeds.get(type_name, ())):
        found = lookup_func_returns(emb, method_name, func_returns, embeds, seen)
        if found:
            return found
    return None


def resolve_expr_type(expr, var_types, fields, embeds, pkg_qualifiers=None, func_returns=None, known_types=None):
    """Infer unqualified type of a receiver expression chain like a.b(x).c, Type(x), or (Type{})."""
    raw_parts = [p.strip() for p in expr.split(".") if p.strip()]
    if not raw_parts:
        return None
    parts = []
    for p in raw_parts:
        if p.startswith("(") and p.endswith(")") and "{}" in p:
            p = p[1:-1].strip()
        if p.endswith("{}"):
            parts.append((p[:-2].strip(), "lit"))
            continue
        paren = p.find("(")
        if paren >= 0:
            parts.append((p[:paren].strip(), "call"))
        else:
            parts.append((p, "ident"))
    head, head_kind = parts[0]
    idx = 1
    if head_kind == "lit":
        cur = head if (not known_types or head in known_types) else None
    elif head_kind == "ident" and pkg_qualifiers is not None and head in pkg_qualifiers:
        if len(parts) < 2:
            return None
        second, second_kind = parts[1]
        if second_kind == "lit":
            cur = second
        elif second_kind == "call" and func_returns and second in func_returns:
            cur = func_returns[second][0]
        elif second_kind == "call" and known_types and second in known_types:
            cur = second
        else:
            return None
        idx = 2
    elif head_kind == "call":
        if func_returns and head in func_returns:
            cur = func_returns[head][0]
        elif known_types and head in known_types:
            cur = head
        else:
            return None
    else:
        cur = var_types.get(head)
    while cur and idx < len(parts):
        step, step_kind = parts[idx]
        if step_kind == "call":
            rets = lookup_func_returns(cur, step, func_returns, embeds)
            if rets:
                cur = rets[0]
                idx += 1
                continue
            return None
        next_type = lookup_field_type(cur, step, fields, embeds)
        if not next_type:
            return None
        cur = next_type
        idx += 1
    return cur


def lookup_field_type(type_name, field_name, fields, embeds, seen=None):
    """Look up field type directly or via embedded struct types."""
    if seen is None:
        seen = set()
    if type_name in seen:
        return None
    seen.add(type_name)
    fmap = fields.get(type_name)
    if fmap and field_name in fmap:
        return fmap[field_name]
    for emb in sorted(embeds.get(type_name, ())):
        found = lookup_field_type(emb, field_name, fields, embeds, seen)
        if found:
            return found
    return None


def method_owner(recv_type, method_name, table, embeds, seen=None):
    """Resolve (recv_type, method_name) directly or via embedded receiver promotion."""
    if seen is None:
        seen = set()
    if recv_type in seen:
        return None
    seen.add(recv_type)
    if (recv_type, method_name) in table:
        return (recv_type, method_name)
    for emb in sorted(embeds.get(recv_type, ())):
        found = method_owner(emb, method_name, table, embeds, seen)
        if found:
            return found
    return None


def full_method_set(recv_type, methods_by_type, embeds, seen=None):
    """All method names defined on recv_type directly or via embedded types."""
    if seen is None:
        seen = set()
    if recv_type in seen:
        return set()
    seen.add(recv_type)
    out = set(methods_by_type.get(recv_type, ()))
    for emb in embeds.get(recv_type, ()):
        out.update(full_method_set(emb, methods_by_type, embeds, seen))
    return out


def infer_local_var_types(text, initial_params, fields, embeds, func_returns, pkg_qualifiers=None, known_types=None):
    """Build lightweight local variable -> unqualified type mapping inside a Go body."""
    var_types = dict(initial_params)
    for match in VAR_DECL_RE.finditer(text):
        names = [x.strip() for x in match.group(1).split(",")]
        tname = unqualified(match.group(2))
        if tname and tname not in GO_KEYWORDS:
            for name in names:
                if name and name != "_":
                    var_types.setdefault(name, tname)
    for match in SHORT_LIT_RE.finditer(text):
        vname, texpr = match.group(1), match.group(2)
        if texpr.split(".")[0] in GO_KEYWORDS:
            continue
        tname = unqualified(texpr)
        if tname and tname[0].isupper() or tname in fields or tname in embeds:
            var_types.setdefault(vname, tname)
        elif pkg_qualifiers is None or texpr.split(".")[0] in pkg_qualifiers:
            var_types.setdefault(vname, tname)
    for match in SHORT_NEW_RE.finditer(text):
        var_types.setdefault(match.group(1), unqualified(match.group(2)))
    for match in SHORT_MAKE_RE.finditer(text):
        var_types.setdefault(match.group(1), unqualified(match.group(2)))
    for match in SHORT_MAP_LIT_RE.finditer(text) if ("map[" in text or "[]" in text) else ():
        var_types.setdefault(match.group(1), unqualified(match.group(2)))
    local_func_returns = dict(func_returns)
    for match in SHORT_FUNC_LIT_RE.finditer(text) if "func" in text else ():
        fname = match.group(1)
        ret_group = match.group(2) if match.group(2) is not None else match.group(3)
        if ret_group:
            parsed_rets = []
            for part in split_top_level(ret_group):
                tokens = part.split()
                if tokens:
                    parsed_rets.append(unqualified(tokens[-1]))
            if parsed_rets:
                local_func_returns.setdefault(fname, parsed_rets)
    for match in SHORT_APPEND_RE.finditer(text):
        var_types.setdefault(match.group(1), unqualified(match.group(2)))
    for match in TYPE_ASSERT_RE.finditer(text):
        var_types.setdefault(match.group(1), unqualified(match.group(2)))
    for _ in range(4):
        progressed = False
        for match in SHORT_CALL_RE.finditer(text):
            names = [x.strip() for x in match.group(1).split(",")]
            call_expr = match.group(2)
            rets = local_func_returns.get(call_expr)
            if not rets and "." in call_expr:
                head_expr, tail = call_expr.rsplit(".", 1)
                if pkg_qualifiers is not None and head_expr in pkg_qualifiers:
                    rets = local_func_returns.get(tail)
                else:
                    ht = resolve_expr_type(head_expr, var_types, fields, embeds, pkg_qualifiers, local_func_returns, known_types)
                    if ht:
                        rets = lookup_func_returns(ht, tail, local_func_returns, embeds)
            if not rets and known_types and unqualified(call_expr) in known_types:
                rets = [unqualified(call_expr)]
            if rets:
                for name, rtype in zip(names, rets):
                    if name and name != "_" and rtype and name not in var_types:
                        var_types[name] = rtype
                        progressed = True
        for match in RANGE_VAR_RE.finditer(text):
            vname, expr = match.group(1), match.group(2)
            if vname in var_types:
                continue
            resolved = resolve_expr_type(expr, var_types, fields, embeds, pkg_qualifiers, local_func_returns, known_types)
            if resolved:
                var_types[vname] = resolved
                progressed = True
        for match in SHORT_ASSIGN_VAR_RE.finditer(text):
            vname, expr = match.group(1), match.group(2)
            if vname in var_types:
                continue
            resolved = resolve_expr_type(expr, var_types, fields, embeds, pkg_qualifiers, local_func_returns, known_types)
            if resolved:
                var_types[vname] = resolved
                progressed = True
        if not progressed:
            break
    return var_types


def consumer_import_qualifiers(imports, directory, mod_path):
    """Return None if not importing target package, else set of qualifiers (None means dot import)."""
    target = "{}/{}".format(mod_path, directory) if (mod_path and directory != ".") else (mod_path or directory)
    if target in imports:
        return imports[target]
    return None


def _propagate_package(
    table,
    pkg_types,
    fields,
    embeds,
    type_refs,
    func_returns,
    methods_by_type,
    asserted_ifaces,
    named_interfaces,
    external_interface_names,
    anon_interfaces,
    ext_anon_interfaces,
    global_method_calls,
    live_funcs,
    live_types,
):
    """Fixpoint propagation over pure same-package production code."""
    changed = True
    while changed:
        changed = False

        # Propagate live types -> embedded/field/referenced types, implicit interface methods, and satisfied interfaces
        for tname in list(live_types):
            for ref_t in type_refs.get(tname, ()):
                if ref_t in pkg_types and ref_t not in live_types:
                    live_types.add(ref_t)
                    changed = True
            for mname in IMPLICIT_INTERFACE_METHODS:
                if (tname, mname) in table and (tname, mname) not in live_funcs:
                    live_funcs.add((tname, mname))
                    changed = True
            mset = full_method_set(tname, methods_by_type, embeds)
            # Explicit compile-time assertions `var _ I = (*T)(nil)`
            for iname in asserted_ifaces.get(tname, ()):
                imethods = named_interfaces.get(iname)
                if imethods and imethods.issubset(mset):
                    for mname in imethods:
                        owner = method_owner(tname, mname, table, embeds)
                        if owner and owner not in live_funcs:
                            live_funcs.add(owner)
                            changed = True
            # Structural interface satisfaction for live types (external interfaces, live exported package interfaces, or invoked methods)
            if mset:
                for iname, imethods in named_interfaces.items():
                    if imethods.issubset(mset):
                        live_pkg_iface = iname in live_types and is_exported(iname)
                        for mname in imethods:
                            if iname in external_interface_names or live_pkg_iface or mname in global_method_calls:
                                owner = method_owner(tname, mname, table, embeds)
                                if owner and owner not in live_funcs:
                                    live_funcs.add(owner)
                                    changed = True
                for imethods in anon_interfaces:
                    if imethods.issubset(mset):
                        for mname in imethods:
                            if imethods in ext_anon_interfaces or mname in global_method_calls:
                                owner = method_owner(tname, mname, table, embeds)
                                if owner and owner not in live_funcs:
                                    live_funcs.add(owner)
                                    changed = True

        # Propagate live functions/methods -> types, top-level callees, and disambiguated method callees
        for key in list(live_funcs):
            for _, d in table[key]:
                # Referenced package types in signature and body (excluding receiver declaration itself)
                sig_no_recv = re.sub(r"^func[ \t]+\([^)]*\)", "func ", d["sig"])
                for tok in TOKEN.findall(sig_no_recv + " " + d["body"]):
                    if tok in pkg_types and tok not in live_types:
                        live_types.add(tok)
                        changed = True
                # Top-level function calls / values (bare identifiers not preceded by '.')
                for tok in BARE_IDENT.findall(d["body"]):
                    if ("", tok) in table and ("", tok) not in live_funcs:
                        live_funcs.add(("", tok))
                        changed = True
                # Disambiguated method calls via receiver type inference
                vtypes = infer_local_var_types(
                    d["sig"] + d["body"], d["params"], fields, embeds, func_returns, None, pkg_types
                )
                for expr, mname in iter_selector_steps(d["body"]):
                    resolved = resolve_expr_type(expr, vtypes, fields, embeds, None, func_returns, pkg_types)
                    if resolved and resolved in pkg_types:
                        owner = method_owner(resolved, mname, table, embeds)
                        if owner and owner not in live_funcs:
                            live_funcs.add(owner)
                            changed = True
                    elif d["recv"] and expr == d["recv_var"]:
                        owner = method_owner(d["recv"], mname, table, embeds)
                        if owner and owner not in live_funcs:
                            live_funcs.add(owner)
                            changed = True


def analyze_dead_producers(root, roots, registry=None):
    """Scan product packages, validate reviewed exemptions, and propagate live reachability from exempted roots."""
    mod_path = parse_go_mod_module(root)
    packages, skipped = scan(root, roots)
    every_go = [path for path in files_under(root, ["."], include_tests=False) if not skeleton(path)]

    file_pkg_name = {}
    file_imports = {}
    file_texts = {}
    file_decls = {}
    file_fields = collections.defaultdict(dict)
    file_embeds = collections.defaultdict(set)
    file_func_returns = {}
    all_import_paths = set()
    for path in every_go:
        if path.endswith("_test.go"):
            continue
        raw = lib.read_text(path)
        no_comments = lib.strip_go_comments(raw)
        file_pkg_name[path] = parse_package_name(no_comments)
        imps = parse_imports(no_comments)
        file_imports[path] = imps
        all_import_paths.update(imps)
        masked_text = lib.scan_go_strings(no_comments)
        file_texts[path] = masked_text
        decls = declarations(masked_text)
        file_decls[path] = decls
        _, t_fields, t_embeds, _ = parse_struct_info(masked_text)
        for tn, fmap in t_fields.items():
            file_fields[tn].update(fmap)
        for tn, eset in t_embeds.items():
            file_embeds[tn].update(eset)
        for d in decls:
            if not d["recv"] and d["returns"]:
                file_func_returns.setdefault(d["name"], d["returns"])
            elif d["recv"] and d["returns"]:
                file_func_returns.setdefault("{}.{}".format(d["recv"], d["name"]), d["returns"])

    named_interfaces, anon_interfaces = collect_interfaces(file_texts)
    ext_named_interfaces, ext_anon_interfaces = load_external_interfaces(root, mod_path, all_import_paths)
    # External framework/stdlib interfaces satisfy receivers explicitly asserted or live in the tree.
    external_interface_names = set(ext_named_interfaces)
    for iname, imethods in ext_named_interfaces.items():
        named_interfaces.setdefault(iname, imethods)
    anon_interfaces.extend(ext_anon_interfaces)
    # Build global selector call set (every step name invoked via x.M) for interface liveness
    global_method_calls = set()
    dir_imports = collections.defaultdict(lambda: collections.defaultdict(set))
    for path, text in file_texts.items():
        if skeleton(path) or path.endswith("_test.go"):
            continue
        pdir = os.path.normpath(os.path.dirname(path))
        for ip, aliases in file_imports[path].items():
            dir_imports[pdir][ip].update(aliases)
        for _, mname in iter_selector_steps(text):
            global_method_calls.add(mname)

    # Map package directory -> declared package name for default import qualifier resolution
    dir_pkg_names = {}
    for directory, info in packages.items():
        dir_pkg_names[directory] = info["pkg_name"] or directory.rsplit("/", 1)[-1]
    for path, pname in file_pkg_name.items():
        if pname and not pname.endswith("_test"):
            d = lib.rel_path(root, os.path.dirname(os.path.abspath(path)))
            dir_pkg_names.setdefault(d, pname)

    dead = []
    judged = 0
    pkg_states = {}
    for directory, info in packages.items():
        table = info["table"]
        judged += len(table)
        if not table:
            continue

        pkg_abs_dir = os.path.normpath(os.path.join(root, directory))
        target_pkg_name = dir_pkg_names.get(directory, directory.rsplit("/", 1)[-1])
        fields = info["fields"]
        embeds = info["embeds"]
        type_refs = info["type_refs"]
        func_returns = info["func_returns"]
        pkg_types = set(info["types"]) | {recv for recv, _ in table if recv}
        methods_by_type = collections.defaultdict(set)
        for recv, mname in table:
            if recv:
                methods_by_type[recv].add(mname)

        live_funcs = set()
        live_types = set()

        # 1. init and main top-level roots
        for root_name in ALWAYS_ROOT:
            if ("", root_name) in table:
                live_funcs.add(("", root_name))

        # 2. Same-package production file-level references (registries, global vars, embedded types)
        for _, flevel in info["file_level"]:
            for tok in BARE_IDENT.findall(flevel):
                if ("", tok) in table:
                    live_funcs.add(("", tok))
            # Exclude bare type declaration header names by removing `type <Name>` keywords
            cleaned = re.sub(r"\btype[ \t]+[A-Za-z_][A-Za-z0-9_]*", "type ", flevel)
            for tok in TOKEN.findall(cleaned):
                if tok in pkg_types:
                    live_types.add(tok)

        # 3. Legitimate external production consumers (must import full module path; *_test.go excluded)
        all_func_returns = dict(file_func_returns)
        all_func_returns.update(func_returns)
        all_fields = collections.defaultdict(dict)
        for tn, fmap in file_fields.items():
            all_fields[tn].update(fmap)
        for tn, fmap in fields.items():
            all_fields[tn].update(fmap)
        all_embeds = collections.defaultdict(set)
        for tn, eset in file_embeds.items():
            all_embeds[tn].update(eset)
        for tn, eset in embeds.items():
            all_embeds[tn].update(eset)

        external_iface_asserts = []
        for path in every_go:
            if skeleton(path) or path.endswith("_test.go"):
                continue
            path_dir = os.path.normpath(os.path.dirname(path))
            if path_dir == pkg_abs_dir:
                continue

            text = file_texts[path]
            qualifiers = set()
            star_import = False
            raw_quals = consumer_import_qualifiers(file_imports[path], directory, mod_path)
            if raw_quals is not None:
                for q in raw_quals:
                    if q == ".":
                        star_import = True
                    elif q == "":
                        qualifiers.add(target_pkg_name)
                    else:
                        qualifiers.add(q)
            elif consumer_import_qualifiers(dir_imports[path_dir], directory, mod_path) is None:
                # Same-package production files can invoke methods on a field whose type
                # another production file in that package imported from the target package.
                continue

            # Collect compile-time interface assertions from non-skeleton external production consumers
            for iname, tname in parse_iface_assertions(text):
                if tname in pkg_types and is_exported(tname):
                    external_iface_asserts.append((iname, tname))

            # Consume exported top-level functions and exported types via qualifiers (or unqualified dot import)
            if star_import:
                for tok in BARE_IDENT.findall(text):
                    if is_exported(tok):
                        if ("", tok) in table:
                            live_funcs.add(("", tok))
                        if tok in pkg_types:
                            live_types.add(tok)
            for q in qualifiers:
                q_re = re.compile(r"\b" + re.escape(q) + r"[ \t]*\.[ \t]*([A-Za-z_][A-Za-z0-9_]*)")
                for match in q_re.finditer(text):
                    sym = match.group(1)
                    if is_exported(sym):
                        if ("", sym) in table:
                            live_funcs.add(("", sym))
                        if sym in pkg_types:
                            live_types.add(sym)

            # Consume exported methods via typed receiver resolution
            decls_in_file = file_decls.get(path, [])
            for d in decls_in_file:
                vtypes = infer_local_var_types(
                    d["sig"] + d["body"], d["params"], all_fields, all_embeds, all_func_returns, qualifiers, pkg_types
                )
                for expr, mname in iter_selector_steps(d["body"]):
                    if not is_exported(mname):
                        continue
                    if expr in qualifiers:
                        continue
                    resolved = resolve_expr_type(expr, vtypes, all_fields, all_embeds, qualifiers, all_func_returns, pkg_types)
                    if resolved and resolved in pkg_types:
                        owner = method_owner(resolved, mname, table, embeds)
                        if owner and is_exported(owner[1]):
                            live_funcs.add(owner)
                            live_types.add(owner[0])
            # Also handle file-level method calls / references
            flevel = file_level(text, decls_in_file)
            for expr, mname in iter_selector_steps(flevel):
                if not is_exported(mname) or expr in qualifiers:
                    continue
                if expr in pkg_types and is_exported(expr):
                    owner = method_owner(expr, mname, table, embeds)
                    if owner:
                        live_funcs.add(owner)
                        live_types.add(owner[0])

        # Build compile-time interface assertion map for this package
        asserted_ifaces = collections.defaultdict(set)
        for iname, tname in info["iface_asserts"] + external_iface_asserts:
            asserted_ifaces[tname].add(iname)

        # 4. Fixpoint propagation over pure same-package production code
        _propagate_package(
            table,
            pkg_types,
            fields,
            embeds,
            type_refs,
            func_returns,
            methods_by_type,
            asserted_ifaces,
            named_interfaces,
            external_interface_names,
            anon_interfaces,
            ext_anon_interfaces,
            global_method_calls,
            live_funcs,
            live_types,
        )
        pkg_states[directory] = (
            table,
            pkg_types,
            fields,
            embeds,
            type_refs,
            func_returns,
            methods_by_type,
            asserted_ifaces,
            live_funcs,
            live_types,
        )

        for key in sorted(set(table) - live_funcs, key=lambda item: (producer_name(*item), item[0], item[1])):
            dead.append({
                "package": directory,
                "producer": producer_name(*key),
                "file": lib.rel_path(root, table[key][0][0]),
            })
    if judged == 0:
        raise CheckError("the scan found no production function; the rule has no object")
    directories = list(packages)
    if registry is None:
        return dead, judged, skipped, directories, set(), []
    errors = []
    granted = exemptions(registry, directories, dead, errors)
    if not granted:
        return dead, judged, skipped, directories, granted, errors
    granted_by_pkg = collections.defaultdict(set)
    for pkg, prod in granted:
        granted_by_pkg[pkg].add(prod)
    remaining = []
    for directory in directories:
        state = pkg_states.get(directory)
        if state is None:
            continue
        (
            table,
            pkg_types,
            fields,
            embeds,
            type_refs,
            func_returns,
            methods_by_type,
            asserted_ifaces,
            live_funcs,
            live_types,
        ) = state
        if directory in granted_by_pkg:
            pkg_roots = granted_by_pkg[directory]
            for key in table:
                if producer_name(*key) in pkg_roots:
                    live_funcs.add(key)
                    if key[0]:
                        live_types.add(key[0])
            _propagate_package(
                table,
                pkg_types,
                fields,
                embeds,
                type_refs,
                func_returns,
                methods_by_type,
                asserted_ifaces,
                named_interfaces,
                external_interface_names,
                anon_interfaces,
                ext_anon_interfaces,
                global_method_calls,
                live_funcs,
                live_types,
            )
        for key in sorted(set(table) - live_funcs, key=lambda item: (producer_name(*item), item[0], item[1])):
            remaining.append({
                "package": directory,
                "producer": producer_name(*key),
                "file": lib.rel_path(root, table[key][0][0]),
            })
    return remaining, judged, skipped, directories, granted, errors


def dead_producers(root, roots):
    """Every producer of the scanned packages that no legitimate production consumer reaches."""
    dead, judged, skipped, directories, _, _ = analyze_dead_producers(root, roots, registry=None)
    return dead, judged, skipped, directories


def exemptions(registry, directories, dead, errors):
    """The reviewed exemptions, and every entry that is malformed or stale."""
    rows = registry.get("exemptions")
    if rows is None:
        rows = []
    if not isinstance(rows, list):
        errors.append("exemptions must be a list")
        return set()
    allowed = {(row["package"], row["producer"]) for row in dead}
    granted = set()
    for index, row in enumerate(rows):
        label = "exemptions[{}]".format(index)
        if not isinstance(row, dict):
            errors.append("{}: every exemption must be an object".format(label))
            continue
        package = row.get("package")
        producer = row.get("producer")
        reason = row.get("reason")
        if not isinstance(package, str) or package not in directories:
            errors.append(
                "{}: package {!r} is not one of the scanned packages".format(label, package))
            continue
        if not isinstance(producer, str) or not producer.strip():
            errors.append("{}: producer must be a non-empty string".format(label))
            continue
        if not isinstance(reason, str) or len(reason.strip()) < REASON_MIN_CHARS:
            errors.append(
                "{}: reason must state the consumer outside this repository (at least {} "
                "characters)".format(label, REASON_MIN_CHARS))
            continue
        key = (package, producer)
        if key in granted:
            errors.append("{}: {}/{} is exempt twice".format(label, package, producer))
            continue
        if key not in allowed:
            errors.append(
                "{}: {}/{} is exempt but stands no dead producer; remove the stale "
                "exemption".format(label, package, producer))
            continue
        granted.add(key)
    return granted


def load_registry(root, path):
    """The reviewed registry, or a CheckError naming what it lacks."""
    target = path if os.path.isabs(path) else os.path.join(root, path)
    try:
        registry = lib.load_json(target)
    except ValueError as exc:
        raise CheckError(str(exc))
    if not isinstance(registry, dict):
        raise CheckError("{} must hold a JSON object".format(path))
    errors = []
    if registry.get("schema_version") != SCHEMA_VERSION:
        errors.append("schema_version must be {}".format(SCHEMA_VERSION))
    packages = registry.get("packages")
    if not isinstance(packages, list) or not packages:
        errors.append("packages must name at least one product package")
    elif any(not isinstance(name, str) or not name.strip() for name in packages):
        errors.append("packages must hold non-empty strings")
    if errors:
        raise CheckError("{}: {}".format(path, "; ".join(errors)))
    return registry


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Judge that every production function in the product packages has a consumer.")
    parser.add_argument("--root", default=os.path.dirname(os.path.dirname(
        os.path.dirname(os.path.abspath(__file__)))),
        help="repository root (default: two levels above scripts/gates/)")
    parser.add_argument("--registry", default=GOLDEN_FILE,
                        help="reviewed registry (default: {})".format(GOLDEN_FILE))
    parser.add_argument("--json", action="store_true", help="report as JSON")
    args = parser.parse_args(argv)
    root = os.path.abspath(args.root)
    try:
        registry = load_registry(root, args.registry)
        roots = list(registry["packages"])
        remaining, judged, skipped, directories, granted, errors = analyze_dead_producers(
            root, roots, registry=registry
        )
    except CheckError as exc:
        print("dead_producers: {}".format(exc), file=sys.stderr)
        return 1
    if args.json:
        print(json.dumps({
            "scanned": roots,
            "packages": directories,
            "test_only_roots": skipped,
            "judged": judged,
            "dead": remaining,
            "exempt": sorted("{}/{}".format(*key) for key in granted),
            "errors": errors,
        }, ensure_ascii=False, indent=2))
    else:
        for root_name in skipped:
            print("dead_producers: {} holds no production Go file, so it contributes no "
                  "producer".format(root_name))
        for row in remaining:
            print("dead_producers: {}/{} has no consumer (declared in {})".format(
                row["package"], row["producer"], row["file"]))
        for error in errors:
            print("dead_producers: {}".format(error))
    if errors or remaining:
        print("dead_producers: {} dead producer(s), {} exemption error(s) over {} production "
              "function(s) in {} package(s)".format(
                  len(remaining), len(errors), judged, len(directories)), file=sys.stderr)
        return 1
    print("dead_producers: every one of {} production function(s) in {} package(s) has a "
          "consumer".format(judged, len(directories)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
