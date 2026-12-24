#!/usr/bin/env python3
"""Selftests for check_plugin_mounting.py - tempfile fixtures, subprocess only."""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
CHECKER = os.path.join(HERE, "check_plugin_mounting.py")
FAILURES = []
CASES = 0

ADR = "docs/adr/guard.md"
FUTURE = "2999-12-31"

ASSEMBLY = """package assembly

type Run struct {
	plugins []plugin.Module
}

func pipeline(r *Run, declared []plugin.Module) []plugin.Module {
	elements := append([]plugin.Module(nil), declared...)
	elements = append(elements, r.plugins...)
	return elements
}

func wire(reg *plugin.Registry, top, agent []config.PluginMount, window int) {
	merged, _ := config.MergePluginMounts(top, agent, window)
	_, _ = reg.BuildAll(nil, nil, merged)
}
"""

ASSEMBLY_MEMBER = ASSEMBLY + """
func hardcoded(r *Run) {
	r.plugins = append(r.plugins, r.compress)
}
"""

ASSEMBLY_LITERAL = ASSEMBLY + """
func hardcodedLiteral(r *Run) {
	extras := []plugin.Module{firstModule}
	r.plugins = append(r.plugins, r.ageFold)
	_ = extras
}
"""

ASSEMBLY_LAUNDERED_SPREAD = ASSEMBLY + """
func launderSpread(r *Run) {
	extras := []plugin.Module{firstModule}
	r.plugins = append(r.plugins, extras...)
}
"""

ASSEMBLY_LAUNDERED_ALIAS = ASSEMBLY + """
func launderAlias(r *Run) {
	seed := []plugin.Module{firstModule}
	extras := seed
	for _, instance := range extras {
		r.plugins = append(r.plugins, instance)
	}
}
"""

ASSEMBLY_WITHOUT_PIPELINE = """package assembly

type Run struct {
	seq uint64
}

func tick(r *Run) { r.seq++ }
"""

ASSEMBLY_REGISTER = ASSEMBLY + """
func direct(registry *plugin.Registry) {
	registry.Register(firstModule)
}
"""

REGISTRY_IMPLEMENTATION = """package assembly

func buildModules() []plugin.Module {
	modules := []plugin.Module{firstModule, secondModule}
	return modules
}
"""

HOST_DOCUMENT = """package assembly

type hostAgent struct {
	Provider string `yaml:"provider"`
	Plugins  []string `yaml:"plugins"`
}

func (d *hostDocument) Declaration() (*config.Declaration, error) {
	mounts := d.entry.Plugins
	spec := config.AgentSpec{
		Model:   d.model,
		Plugins: mounts,
	}
	return &config.Declaration{Agents: []config.AgentSpec{spec}}, nil
}
"""

HOST_DOCUMENT_NO_KEY = """package assembly

type hostAgent struct {
	Provider string `yaml:"provider"`
}

func (d *hostDocument) Declaration() (*config.Declaration, error) {
	mounts := d.entry.Plugins
	spec := config.AgentSpec{
		Model:   d.model,
		Plugins: mounts,
	}
	return &config.Declaration{Agents: []config.AgentSpec{spec}}, nil
}
"""

HOST_DOCUMENT_NO_MAPPING = """package assembly

type hostAgent struct {
	Provider string `yaml:"provider"`
	Plugins  []string `yaml:"plugins"`
}

func (d *hostDocument) Declaration() (*config.Declaration, error) {
	mounts := d.entry.Plugins
	spec := config.AgentSpec{
		Model: d.model,
	}
	return &config.Declaration{Agents: []config.AgentSpec{spec}}, nil
}
"""

DECODE = """package config

var agentKeys = []string{
	"id", "model", "plugins",
}

func decodeAgent() {
	a.Plugins, err = pluginsField(source, path, fields["plugins"])
}
"""

DECODE_WITHOUT_KEY = """package config

var agentKeys = []string{
	"id", "model",
}

func decodeAgent() {
	a.Plugins, err = pluginsField(source, path, fields["plugins"])
}
"""

DECODE_WITHOUT_ASSIGN = """package config

var agentKeys = []string{
	"id", "model", "plugins",
}

func decodeAgent() {}
"""

CONFIG_SPEC = """package config

type Declaration struct {
	Plugins []PluginMount
}

type AgentSpec struct {
	ID      string
	Plugins []PluginMount
}
"""

CONFIG_SPEC_WITHOUT_PLUGINS = """package config

type Declaration struct {
	Plugins []PluginMount
}

type AgentSpec struct {
	ID string
}
"""

PLUGIN_MOUNT = """package config

func MergePluginMounts(top, agent []PluginMount, contextWindow int) ([]PluginMount, error) {
	return nil, nil
}
"""

PLUGIN_MOUNT_EMPTY = """package config
"""

ASSEMBLY_NO_BUILD_ALL = """package assembly

type Run struct {
	plugins []plugin.Module
}

func pipeline(r *Run, declared []plugin.Module) []plugin.Module {
	elements := append([]plugin.Module(nil), declared...)
	elements = append(elements, r.plugins...)
	return elements
}

func wire(top, agent []config.PluginMount, window int) {
	_, _ = config.MergePluginMounts(top, agent, window)
}
"""

ASSEMBLY_RETURN_CONSUMER = """package assembly

func normalize(d *config.Declaration) (*config.Declaration, error) {
	return d, nil
}

func useNormalized(d *config.Declaration) {
	prepared, err := normalize(d)
	_ = err
	for _, mount := range prepared.Plugins {
		_ = mount
	}
}
"""

RUNTIME_CONSUMER = """package runtime

import "github.com/SpellingDragon/tagent/api/config"

func mounts(spec config.AgentSpec) []string {
	out := make([]string, 0, len(spec.Plugins))
	for _, name := range spec.Plugins {
		out = append(out, name.Name)
	}
	return out
}
"""

RUNTIME_INSTANCE_CONSUMER = """package runtime

type NativeAgent struct {
	Plugins []plugin.Module
}

func deliver(native *NativeAgent) {
	for _, instance := range native.Plugins {
		instance.Name()
	}
}
"""

RUNTIME_CHANGE_NOTE = """package runtime

import "github.com/SpellingDragon/tagent/api/config"

func noteChange(before, after config.AgentSpec, changed []string) {
	note("plugins", !reflect.DeepEqual(before.Plugins, after.Plugins)); for _, name := range before.Plugins { changed = append(changed, name) }
}
"""


def write(root, rel, text):
    path = os.path.join(root, rel)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(text)


def exception(file_value, element, **overrides):
    entry = {
        "file": file_value,
        "element": element,
        "reason": "fixture exception",
        "adr": ADR,
        "user_ruling": "fixture ruling",
        "review_by": FUTURE,
    }
    entry.update(overrides)
    return entry


def build_fixture(root, sources=None, exceptions=None, architecture=None, registry=None):
    defaults = {
        "docs/adr/guard.md": "# guard\n",
        "scripts/gates/check_plugin_mounting.py": "#!/usr/bin/env python3\n",
        "assembly/fixture.go": ASSEMBLY,
        "assembly/modules.go": REGISTRY_IMPLEMENTATION,
        "api/config/decode.go": DECODE,
        "api/config/config.go": CONFIG_SPEC,
        "api/config/plugin_mount.go": PLUGIN_MOUNT,
        "runtime/consumer.go": RUNTIME_CONSUMER,
    }
    if sources:
        for rel, text in sources.items():
            if text is None:
                defaults.pop(rel, None)
            else:
                defaults[rel] = text
    for rel, text in defaults.items():
        write(root, rel, text)
    arch = architecture or {
        "schema_version": 1,
        "mounting": {
            "invariant": [
                "装配根 SHALL NOT 直接构造具体特性模块再挂进插件管道。",
                "特性 SHALL 经 plugins: 声明与统一 Module 注册表按名挂载。",
                "plugins: 声明 SHALL 有生产消费方。",
            ],
            "gate": "scripts/gates/check_plugin_mounting.py",
            "declaration": {"key": "plugins"},
            "registry_implementation": ["assembly/modules.go"],
        },
    }
    write(root, "golden/runtime/architecture.json", json.dumps(arch, ensure_ascii=False, indent=2))
    mounts = registry if registry is not None else {
        "schema_version": 1,
        "adr": ADR,
        "user_ruling": "fixture ruling",
        "review_by": FUTURE,
        "reason": "fixture registry",
        "exceptions": exceptions or [],
    }
    write(root, "golden/runtime/plugin_mounts.json", json.dumps(mounts, ensure_ascii=False, indent=2))


def run_checker(root):
    proc = subprocess.run(
        [sys.executable, CHECKER, "--root", root],
        capture_output=True, text=True,
    )
    return proc.returncode, proc.stdout + proc.stderr


def case(name, expected_rc=0, contains=(), excludes=(), **overrides):
    global CASES
    CASES += 1
    with tempfile.TemporaryDirectory() as root:
        build_fixture(root, **overrides)
        rc, output = run_checker(root)
    problems = []
    if expected_rc == 0 and rc != 0:
        problems.append("exit {} want 0".format(rc))
    if expected_rc != 0 and rc == 0:
        problems.append("exit 0 want non-zero")
    for needle in contains:
        if needle not in output:
            problems.append("missing {!r}".format(needle))
    for needle in excludes:
        if needle in output:
            problems.append("unexpected {!r}".format(needle))
    if problems:
        FAILURES.append(name)
        print("FAIL {}: {}".format(name, "; ".join(problems)))
        print(output)
    else:
        print("PASS {}".format(name))


def main():
    global CASES
    FAILURES.clear()
    CASES = 0

    case("the base fixture is accepted")
    case("a concrete member appended outside the registry is rejected", expected_rc=1,
         contains=("R5a", "concrete member"), sources={"assembly/fixture.go": ASSEMBLY_MEMBER})
    case("a module literal outside the registry is rejected", expected_rc=1,
         contains=("R5a", "composite literal"), sources={"assembly/fixture.go": ASSEMBLY_LITERAL})
    case("a missing module collection anchor is rejected", expected_rc=1,
         contains=("no []plugin.Module pipeline collection",),
         sources={"assembly/fixture.go": ASSEMBLY_WITHOUT_PIPELINE,
                  "assembly/modules.go": "package assembly\nfunc buildModules() {}\n"})
    case("a forwarded spread stays accepted", expected_rc=0,
         sources={"assembly/fixture.go": ASSEMBLY + "\nfunc fwd(r *Run, declared []plugin.Module) []plugin.Module {\n\treturn append(r.plugins, declared...)\n}\n"})
    case("a laundered literal spread is rejected", expected_rc=1,
         contains=("[]plugin.Module literal",), sources={"assembly/fixture.go": ASSEMBLY_LAUNDERED_SPREAD})
    case("a laundered alias element is rejected", expected_rc=1,
         contains=("R5a",), sources={"assembly/fixture.go": ASSEMBLY_LAUNDERED_ALIAS})
    case("a direct registry call outside the registry file is rejected", expected_rc=1,
         contains=("direct registration",), sources={"assembly/fixture.go": ASSEMBLY_REGISTER})
    case("a missing registry implementation file is rejected", expected_rc=1,
         contains=("does not exist",),
         architecture={"schema_version": 1, "mounting": {
             "invariant": ["a SHALL b", "a SHALL c", "a SHALL d"],
             "gate": "scripts/gates/check_plugin_mounting.py",
             "declaration": {"key": "plugins"},
             "registry_implementation": ["assembly/missing.go"],
         }})
    case("a registered exception admits a concrete member", expected_rc=0,
         sources={"assembly/fixture.go": ASSEMBLY_MEMBER},
         exceptions=[exception("assembly/fixture.go", "r.compress")])
    case("a stale exception is rejected", expected_rc=1,
         contains=("no longer matches a mount",),
         exceptions=[exception("assembly/fixture.go", "r.compress")])
    case("decode surface missing the plugins key is rejected", expected_rc=1,
         contains=("R5b C1",), sources={"api/config/decode.go": DECODE_WITHOUT_KEY})
    case("decode missing pluginsField assignment into AgentSpec.Plugins is rejected", expected_rc=1,
         contains=("R5b C3",), sources={"api/config/decode.go": DECODE_WITHOUT_ASSIGN})
    case("missing MergePluginMounts declaration is rejected", expected_rc=1,
         contains=("R5b C4", "MergePluginMounts"), sources={"api/config/plugin_mount.go": PLUGIN_MOUNT_EMPTY})
    case("missing BuildAll consumption in assembly is rejected", expected_rc=1,
         contains=("R5b C4", "BuildAll"), sources={"assembly/fixture.go": ASSEMBLY_NO_BUILD_ALL})
    case("range over function-returned Declaration.Plugins is accepted", expected_rc=0,
         sources={"runtime/consumer.go": None, "assembly/normalized.go": ASSEMBLY_RETURN_CONSUMER})
    case("no production consumer of Plugins is rejected", expected_rc=1,
         contains=("R5b C4",), sources={"runtime/consumer.go": None, "runtime/note.go": RUNTIME_CHANGE_NOTE})
    case("a module instance collection consumer is rejected", expected_rc=1,
         contains=("module instance collection",),
         sources={"runtime/consumer.go": RUNTIME_INSTANCE_CONSUMER})
    case("wrong invariant count is rejected", expected_rc=1,
         contains=("must carry the 3 invariants",),
         architecture={"schema_version": 1, "mounting": {
             "invariant": ["a SHALL b", "a SHALL c"],
             "gate": "scripts/gates/check_plugin_mounting.py",
             "declaration": {"key": "plugins"},
             "registry_implementation": ["assembly/modules.go"],
         }})
    case("an invariant without SHALL is rejected", expected_rc=1,
         contains=("must state its SHALL clause",),
         architecture={"schema_version": 1, "mounting": {
             "invariant": ["no modal", "a SHALL c", "a SHALL d"],
             "gate": "scripts/gates/check_plugin_mounting.py",
             "declaration": {"key": "plugins"},
             "registry_implementation": ["assembly/modules.go"],
         }})
    case("a config spec without the Plugins field is rejected", expected_rc=1,
         contains=("names no Plugins field",), sources={"api/config/config.go": CONFIG_SPEC_WITHOUT_PLUGINS})
    case("an exception without review_by is rejected", expected_rc=1,
         contains=("review_by",),
         exceptions=[dict(exception("assembly/fixture.go", "r.compress"), review_by="")])
    case("missing mounting metadata is rejected", expected_rc=1,
         contains=("mounting is not registered",),
         architecture={"schema_version": 1})
    case("a wrong declaration key is rejected", expected_rc=1,
         contains=("mounting.declaration.key must be 'plugins'",),
         architecture={"schema_version": 1, "mounting": {
             "invariant": ["a SHALL b", "a SHALL c", "a SHALL d"],
             "gate": "scripts/gates/check_plugin_mounting.py",
             "declaration": {"key": "hooks"},
             "registry_implementation": ["assembly/modules.go"],
         }})
    if FAILURES:
        print("check_plugin_mounting selftest: {} failure(s)".format(len(FAILURES)))
        return 1
    print("check_plugin_mounting selftest: ok ({} cases)".format(CASES))
    return 0


class TestCheckPluginMounting(unittest.TestCase):
    def test_selftests(self):
        self.assertEqual(main(), 0, "\n".join(FAILURES))


if __name__ == "__main__":
    sys.exit(main())
