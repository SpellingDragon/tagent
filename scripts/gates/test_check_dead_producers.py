#!/usr/bin/env python3
"""Selftests for check_dead_producers.py — one synthetic tree per direction.

Every case builds a whole miniature repository (Go packages, the reviewed registry)
and asks the gate to judge it by its real exit code: a producer a consumer reaches
is green, and every way a producer can stand without one is red by name — the
family whose members only call each other, a reference a skeleton assertion alone
spells, a reference a comment alone spells, an exemption that does not name an
outside consumer, an exemption that matches no dead producer any more, a package
that does not exist, and a scan that finds no production function at all.

A gate that only printed its findings would pass the first case and fail every red
one, so the rejections are the reason these cases run.

契约: golden/runtime/dead_producers.json (the reviewed registry this gate reads)
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
CHECKER = os.path.join(HERE, "check_dead_producers.py")
FAILURES = []
CASES = 0

REGISTRY = "golden/runtime/dead_producers.json"
ADR = "docs/adr/0010-minimal-open-kernel.md"
FUTURE = "2999-12-31"
OUTSIDE_CONSUMER = (
    "the interface this producer implements is declared by the standard library, "
    "which calls the method by interface rather than by name.")


def registry(packages=None, exemptions=None, **overrides):
    data = {
        "schema_version": 1,
        "adr": ADR,
        "user_ruling": "fixture ruling",
        "review_by": FUTURE,
        "reason": "fixture registry",
        "packages": ["alpha"] if packages is None else packages,
        "exemptions": [] if exemptions is None else exemptions,
    }
    data.update(overrides)
    return data


def exemption(package, producer, reason=OUTSIDE_CONSUMER):
    return {"package": package, "producer": producer, "reason": reason}


FILES = {
    "alpha/a.go": (
        "package alpha\n"
        "\n"
        "func init() { live() }\n"
        "\n"
        "// live is the producer a boot reaches.\n"
        "func live() {}\n"
    ),
}


def build(files=None, golden=None, write_adr=True):
    root = tempfile.mkdtemp(prefix="dead-producers-selftest-")
    if write_adr:
        write(root, ADR, "# fixture ADR\n")
    for rel, body in (files or FILES).items():
        write(root, rel, body)
    if golden is not False:
        write(root, REGISTRY, json.dumps(golden if golden is not None else registry(),
                                         ensure_ascii=False, indent=2))
    return root


def write(root, rel, text):
    path = os.path.join(root, rel)
    parent = os.path.dirname(path)
    if parent:
        os.makedirs(parent, exist_ok=True)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(text)


def judge(root):
    result = subprocess.run([sys.executable, CHECKER, "--root", root],
                            capture_output=True, text=True, check=False)
    return result.returncode, result.stdout + result.stderr


def run(name, want, files=None, golden=None):
    global CASES
    CASES += 1
    code, output = judge(build(files, golden))
    if want is None:
        if code != 0:
            FAILURES.append("%s: want green, got exit %d and %r" % (name, code, output))
            return
        print("PASS", name)
        return
    if code == 0:
        FAILURES.append("%s: want red naming %r, got exit 0 and %r" % (name, want, output))
        return
    if want not in output:
        FAILURES.append("%s: want an error naming %r, got %r" % (name, want, output))
        return
    print("PASS", name)


def with_files(extra):
    files = dict(FILES)
    files.update(extra)
    return files


CLUSTER = {
    "alpha/cluster.go": (
        "package alpha\n"
        "\n"
        "func left() { right() }\n"
        "\n"
        "func right() { left() }\n"
    ),
}

CONSUMERS = {
    "alpha/helper_test.go": (
        "package alpha\n"
        "\n"
        "import \"testing\"\n"
        "\n"
        "func TestHelper(t *testing.T) { helper() }\n"
    ),
}

EXPORTED_TEST_CONSUMER = {
    "alpha/exported_test.go": (
        "package alpha\n"
        "\n"
        "import \"testing\"\n"
        "\n"
        "func TestExported(t *testing.T) { Exported() }\n"
    ),
}

HELPER = {"alpha/helper.go": "package alpha\n\nfunc helper() {}\n"}

SKELETON = {"alpha/skeleton_assert.go": "package alpha\n\nvar _ = helper\n"}

COMMENT = {"alpha/helper.go": "package alpha\n\n// helper is reached by the boot path.\nfunc helper() {}\n"}

INTERFACE = {
    "alpha/port.go": (
        "package alpha\n"
        "\n"
        "type port interface {\n"
        "\tserve()\n"
        "}\n"
        "\n"
        "type adapter struct{}\n"
        "\n"
        "func (a adapter) serve() {}\n"
        "\n"
        "func usePort(p port) { p.serve() }\n"
        "\n"
        "func init() { usePort(adapter{}) }\n"
    ),
}

CROSS_PACKAGE = {
    "beta/b.go": "package beta\n\nimport \"alpha\"\n\nfunc init() { alpha.Exported() }\n",
}

UNIMPORTED_CROSS_PACKAGE = {
    "beta/b.go": "package beta\n\nfunc Exported() {}\n\nfunc init() { Exported() }\n",
}

FOREIGN_UNEXPORTED = {
    "alpha/foreign.go": "package alpha\n\nfunc onlyForeign() {}\n",
    "beta/b.go": "package beta\n\nimport \"alpha\"\n\nfunc onlyForeign() {}\n\nfunc init() { onlyForeign() }\n",
}

SAME_NAME_RECEIVERS = {
    "alpha/receivers.go": (
        "package alpha\n"
        "\n"
        "type liveRecv struct{}\n"
        "func (l *liveRecv) Run() {}\n"
        "\n"
        "type deadRecv struct{}\n"
        "func (d *deadRecv) Run() {}\n"
        "\n"
        "func init() { l := &liveRecv{}; l.Run() }\n"
    ),
}

PARENT_CHILD = {
    "parent/parent.go": "package parent\n\nfunc helper() {}\n\nfunc init() {}\n",
    "parent/child/child.go": "package child\n\nfunc helper() {}\n\nfunc init() { helper() }\n",
}

IMPLICIT_METHODS = {
    "alpha/implicit.go": (
        "package alpha\n"
        "\n"
        "type LiveCodec struct{}\n"
        "func (LiveCodec) MarshalJSON() ([]byte, error) { return nil, nil }\n"
        "func (*LiveCodec) UnmarshalJSON([]byte) error { return nil }\n"
        "func (LiveCodec) MarshalYAML() (any, error) { return nil, nil }\n"
        "func (*LiveCodec) UnmarshalYAML(any) error { return nil }\n"
        "func (LiveCodec) MarshalText() ([]byte, error) { return nil, nil }\n"
        "func (*LiveCodec) UnmarshalText([]byte) error { return nil }\n"
        "func (LiveCodec) Error() string { return \"\" }\n"
        "func (LiveCodec) String() string { return \"\" }\n"
        "func (LiveCodec) Unwrap() error { return nil }\n"
        "\n"
        "type DeadCodec struct{}\n"
        "func (DeadCodec) String() string { return \"\" }\n"
        "\n"
        "func init() { _ = LiveCodec{} }\n"
    ),
}

EXPORTED = {"alpha/exported.go": "package alpha\n\nfunc Exported() {}\n"}

EXTERNAL_TEST_CONSUMER = {
    "go.mod": "module example.com/repo\n\ngo 1.24\n",
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/exported.go": "package alpha\n\nfunc Exported() {}\n",
    "alpha/exported_ext_test.go": (
        "package alpha_test\n"
        "\n"
        "import (\n"
        "\t\"testing\"\n"
        "\n"
        "\t\"example.com/repo/alpha\"\n"
        ")\n"
        "\n"
        "func TestExported(t *testing.T) { alpha.Exported() }\n"
    ),
}

CROSS_PKG_TEST_CONSUMER = {
    "go.mod": "module example.com/repo\n\ngo 1.24\n",
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/exported.go": "package alpha\n\nfunc Exported() {}\n",
    "beta/b_test.go": (
        "package beta\n"
        "\n"
        "import (\n"
        "\t\"testing\"\n"
        "\n"
        "\t\"example.com/repo/alpha\"\n"
        ")\n"
        "\n"
        "func TestExported(t *testing.T) { alpha.Exported() }\n"
    ),
}

EXEMPT_WITH_HELPER_AND_ORPHAN = {
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/port.go": (
        "package alpha\n"
        "\n"
        "func PublicEntry() { internalHelper() }\n"
        "\n"
        "func internalHelper() {}\n"
        "\n"
        "func orphanHelper() {}\n"
    ),
}

EXEMPT_WITH_HELPER_ONLY = {
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/port.go": (
        "package alpha\n"
        "\n"
        "func PublicEntry() { internalHelper() }\n"
        "\n"
        "func internalHelper() {}\n"
    ),
}

COMPOSITE_LITERAL_CROSS_PKG = {
    "go.mod": "module example.com/repo\n\ngo 1.24\n",
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/id.go": (
        "package alpha\n"
        "\n"
        "type CallID struct { Name string }\n"
        "\n"
        "func (c CallID) Key() string { return c.Name }\n"
    ),
    "beta/b.go": (
        "package beta\n"
        "\n"
        "import \"example.com/repo/alpha\"\n"
        "\n"
        "func init() { _ = alpha.CallID{\n\tName: \"x\",\n}.Key() }\n"
    ),
}

MODULE_CROSS_PACKAGE_FILES = {
    "go.mod": "module example.com/repo\n\ngo 1.24\n",
    "alpha/a.go": FILES["alpha/a.go"],
    "alpha/exported.go": "package alpha\n\nfunc Exported() {}\n",
    "beta/b.go": (
        "package beta\n"
        "\n"
        "import \"example.com/repo/alpha\"\n"
        "\n"
        "func init() { alpha.Exported() }\n"
    ),
}

NO_GO = {"alpha/notes.md": "the package holds no Go file\n"}


def main():
    global CASES
    FAILURES.clear()
    CASES = 0

    run("a producer a consumer reaches is green", None)

    run("a family whose members only call each other is red",
        "alpha/left has no consumer", with_files(CLUSTER))

    run("a family member is named by its own verdict, not only its entry point",
        "alpha/right has no consumer", with_files(CLUSTER))

    run("a same-package test call cannot rescue an unexported helper",
        "alpha/helper has no consumer", with_files(dict(HELPER, **CONSUMERS)))

    run("a same-package test call cannot rescue an exported symbol",
        "alpha/Exported has no consumer", with_files(dict(EXPORTED, **EXPORTED_TEST_CONSUMER)))

    run("an external _test package call cannot rescue an exported symbol",
        "alpha/Exported has no consumer", EXTERNAL_TEST_CONSUMER)

    run("a cross-package *_test.go call cannot rescue an exported symbol",
        "alpha/Exported has no consumer", CROSS_PKG_TEST_CONSUMER)

    run("an unimported foreign same-name token cannot rescue an exported symbol",
        "alpha/Exported has no consumer", with_files(dict(EXPORTED, **UNIMPORTED_CROSS_PACKAGE)))

    run("a foreign same-name token cannot rescue an unexported symbol",
        "alpha/onlyForeign has no consumer", with_files(FOREIGN_UNEXPORTED))

    run("a dead receiver sharing a method name with a live receiver is red",
        "alpha/deadRecv.Run has no consumer", with_files(SAME_NAME_RECEIVERS))

    run("parent package does not swallow child package symbols",
        "parent/helper has no consumer",
        PARENT_CHILD,
        golden=registry(packages=["parent"]))

    run("standard implicit interface methods pass on live receivers and fail on dead receivers",
        "alpha/DeadCodec.String has no consumer",
        with_files(IMPLICIT_METHODS))

    run("a skeleton assertion is not a consumer",
        "alpha/helper has no consumer", with_files(dict(HELPER, **SKELETON)))

    run("a mention in a comment is not a consumer",
        "alpha/helper has no consumer", with_files(COMMENT))

    run("a name an interface declares on a live receiver is a consumer", None, with_files(INTERFACE))

    run("a call from another package with real import is a consumer",
        None, with_files(dict(EXPORTED, **CROSS_PACKAGE)))

    run("a call from another package with full module path import is a consumer",
        None, MODULE_CROSS_PACKAGE_FILES)

    run("a cross-package multiline composite literal method call is a consumer",
        None, COMPOSITE_LITERAL_CROSS_PKG)

    run("a reviewed exemption for an outside consumer keeps reachable unexported helpers alive",
        None,
        EXEMPT_WITH_HELPER_ONLY,
        golden=registry(exemptions=[exemption("alpha", "PublicEntry")]))

    run("a reviewed exemption does not rescue an unreachable unexported orphan",
        "alpha/orphanHelper has no consumer",
        EXEMPT_WITH_HELPER_AND_ORPHAN,
        golden=registry(exemptions=[exemption("alpha", "PublicEntry")]))

    run("a reviewed exemption for an outside consumer is green", None,
        with_files(HELPER),
        golden=registry(exemptions=[exemption("alpha", "helper")]))

    run("an exemption that matches no dead producer is red",
        "remove the stale exemption",
        golden=registry(exemptions=[exemption("alpha", "live")]))

    run("an exemption whose reason does not name the consumer is red",
        "reason must state the consumer outside this repository",
        with_files(HELPER),
        golden=registry(exemptions=[exemption("alpha", "helper", reason="known")]))

    run("an exemption naming an unscanned package is red",
        "is not one of the scanned packages",
        with_files(HELPER),
        golden=registry(exemptions=[exemption("gamma", "helper")]))

    run("a scanned package that does not exist is red",
        "the scanned package 'gamma' does not exist",
        golden=registry(packages=["gamma"]))

    run("a scan that finds no production function is red",
        "the scan found no production function", NO_GO)

    run("a tree with no registry is red",
        "registry not found", golden=False)

    run("a registry missing its adr metadata is red",
        "missing adr", golden=registry(adr=""))

    run("a registry pointing at a nonexistent adr is red",
        "does not exist", golden=registry(adr="docs/adr/missing.md"))

    if FAILURES:
        for failure in FAILURES:
            print("FAIL", failure)
        print("%d/%d cases failed" % (len(FAILURES), CASES))
        return 1
    print("%d/%d cases passed" % (CASES, CASES))
    return 0


class TestCheckDeadProducers(unittest.TestCase):
    def test_selftests(self):
        self.assertEqual(main(), 0, "\n".join(FAILURES))


if __name__ == "__main__":
    sys.exit(main())
