package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// chdirToRepoRoot makes repository-relative index targets resolvable, which is how
// the gate is invoked in CI and from the repository root.
func chdirToRepoRoot(t *testing.T) {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir("../.."))
	t.Cleanup(func() { require.NoError(t, os.Chdir(wd)) })
}

// rulesIn returns the rule names reported for a fixture.
func rulesIn(t *testing.T, path string) map[string]int {
	t.Helper()
	findings, err := checkFile(path)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Rule]++
	}
	return counts
}

// TestCleanFixtureIsNotFlagged guards the false-positive side: a compliant file must produce nothing, otherwise batches will drown in exemptions.
func TestCleanFixtureIsNotFlagged(t *testing.T) {
	chdirToRepoRoot(t)
	require.Empty(t, rulesIn(t, "scripts/comment_policy/testdata/clean.go"))
}

// TestEachRuleFires proves every documented rule actually catches its planted case, so a passing gate means compliance rather than a broken matcher.
func TestEachRuleFires(t *testing.T) {
	chdirToRepoRoot(t)
	got := rulesIn(t, "scripts/comment_policy/testdata/violations.go")
	for _, rule := range []string{
		"audit-marker", "rationale", "mechanism-narrative",
		"process-artifact-ref", "missing-symbol-doc", "free-standing",
	} {
		require.GreaterOrEqualf(t, got[rule], 1, "rule %s did not fire: %v", rule, got)
	}
}

func TestPackageDocIsPerPackageNotPerFile(t *testing.T) {
	dir := t.TempDir()
	withDoc := filepath.Join(dir, "doc.go")
	noDoc := filepath.Join(dir, "other.go")
	require.NoError(t, os.WriteFile(withDoc, []byte("// Package p does a thing.\npackage p\n"), 0o600))
	require.NoError(t, os.WriteFile(noDoc, []byte("package p\n\nfunc F() {}\n"), 0o600))

	fs2, err := checkFile(noDoc)
	require.NoError(t, err)
	require.Equal(t, 1, countRule(fs2, "missing-package-doc"), "the file itself has no package doc")

	kept := dropRedundantPackageDocs(append(mustCheck(t, withDoc), fs2...))
	require.Zero(t, countRule(kept, "missing-package-doc"),
		"one package doc in the package covers every file of that package")
}

func mustCheck(t *testing.T, path string) []finding {
	t.Helper()
	fs2, err := checkFile(path)
	require.NoError(t, err)
	return fs2
}

func countRule(fs2 []finding, rule string) int {
	n := 0
	for _, f := range fs2 {
		if f.Rule == rule {
			n++
		}
	}
	return n
}

// TestDeclaredNameIsNotItselfResidue pins the precision of the content rules: a declared identifier may legitimately contain a residue word.
// - Quoting that identifier at the head of its own doc comment must not be reported.
// - Residue narration in the prose around it still is: the rule targets narration, not which characters appear inside a Go identifier.
func TestDeclaredNameIsNotItselfResidue(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()

	named := dir + "/named_test.go"
	require.NoError(t, os.WriteFile(named, []byte(
		"package p\n\nimport \"testing\"\n\n"+
			"// TestQueryEvents_LegacyWideSegmentNeverPruned 钉住 压实后的宽窗口段不被剪枝。\nfunc TestQueryEvents_LegacyWideSegmentNeverPruned(t *testing.T) {}\n"), 0o644))
	require.Equal(t, 0, rulesIn(t, named)["audit-marker"],
		"the declared identifier's own name must not count as change residue")

	prose := dir + "/prose_test.go"
	require.NoError(t, os.WriteFile(prose, []byte(
		"package p\n\nimport \"testing\"\n\n"+
			"// TestEnvelope 钉住 legacy segments lack an envelope。\nfunc TestEnvelope(t *testing.T) {}\n"), 0o644))
	require.GreaterOrEqual(t, rulesIn(t, prose)["audit-marker"], 1,
		"residue in prose must still be reported")
}

// TestDomainVocabularyIsNotResidue pins that this repository's own domain words name a format rather than narrate a change.
// - A doc comment stating which schema, row or import a value belongs to must not be reported.
// - A residue word outside that vocabulary is still reported, and a domain phrase beside it cannot shield the narration.
func TestDomainVocabularyIsNotResidue(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()

	domain := dir + "/domain.go"
	require.NoError(t, os.WriteFile(domain, []byte(
		"package p\n\n"+
			"// LegacyRecord is one legacy row held read-only: ErrLegacySchemaLine and ErrJournalLegacyLayout\n"+
			"// rows are classified by legacyMarkerFields, the legacy import never writes them back\n"+
			"// in their legacy shape, and a current record is never projected into a legacy one.\n"+
			"type LegacyRecord struct{}\n"), 0o644))
	require.Equal(t, 0, rulesIn(t, domain)["audit-marker"],
		"naming the format a value belongs to must not count as change residue")

	narration := dir + "/narration.go"
	require.NoError(t, os.WriteFile(narration, []byte(
		"package p\n\n"+
			"// LegacyImport 由 the legacy implementation 承担，legacy segments lack an envelope。\n"+
			"func LegacyImport() {}\n"), 0o644))
	require.GreaterOrEqual(t, rulesIn(t, narration)["audit-marker"], 1,
		"a residue word outside the domain vocabulary must still be reported")

	mixed := dir + "/mixed.go"
	require.NoError(t, os.WriteFile(mixed, []byte(
		"package p\n\n"+
			"// LegacyRow is one legacy row; it previously held the whole capture dump.\n"+
			"func LegacyRow() {}\n"), 0o644))
	require.GreaterOrEqual(t, rulesIn(t, mixed)["audit-marker"], 1,
		"a masked domain phrase must not shield the narration beside it")
}

// TestUsedToRequiresWordBoundaries pins that residue words match as whole words, not as substrings.
// - "refused to adopt" and "still-used tool closers" contain the phrase by accident and must not be reported, while an unambiguous residue word still is.
func TestUsedToRequiresWordBoundaries(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()

	notResidue := dir + "/boundaries.go"
	require.NoError(t, os.WriteFile(notResidue, []byte(
		"package p\n\n"+
			"// Gate 在任务层拒收时转入等待（refused to adopt），并关闭 still-used tool closers。\n"+
			"func Gate() {}\n"), 0o644))
	require.Equal(t, 0, rulesIn(t, notResidue)["audit-marker"],
		"substring hits inside other words must not count as change residue")

	residue := dir + "/habit.go"
	require.NoError(t, os.WriteFile(residue, []byte(
		"package p\n\n"+
			"// Counter 汇总计数，RunFlow no longer keeps it here after the split.\n"+
			"func Counter() {}\n"), 0o644))
	require.GreaterOrEqual(t, rulesIn(t, residue)["audit-marker"], 1,
		"an unambiguous residue word must still be reported")
}

// TestUsedToIsNotAResidueWord pins that the phrase "used to" is not a residue marker.
// - It cannot be distinguished lexically from the purpose clause "used to pass/render"（用于）, so matching it would report compliance prose.
// - Unambiguous residue words still match, and English alternatives must match as whole words rather than as substrings.
func TestUsedToIsNotAResidueWord(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()

	purpose := dir + "/purpose.go"
	require.NoError(t, os.WriteFile(purpose, []byte(
		"package p\n\n"+
			"// ExternalContextKey is the RuntimeState key used to pass external context,\n"+
			"// and closes still-used tool closers when refusing to adopt a claim.\n"+
			"func ExternalContextKey() {}\n"), 0o644))
	require.Equal(t, 0, rulesIn(t, purpose)["audit-marker"],
		"purpose-clause `used to` must not be reported as residue")

	unambiguous := dir + "/unambiguous.go"
	require.NoError(t, os.WriteFile(unambiguous, []byte(
		"package p\n\n"+
			"// Flag is the marker; it previously lived only in the in-memory StateDelta.\n"+
			"func Flag() {}\n"), 0o644))
	require.GreaterOrEqual(t, rulesIn(t, unambiguous)["audit-marker"], 1,
		"`previously` is unambiguous and must still be reported")
}

// TestAuditMarkerReportsMatchedToken pins that the finding names the residue word it matched.
// - Without the token, an operator facing dozens of findings must open every comment group by hand to find which word tripped the rule.
func TestAuditMarkerReportsMatchedToken(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()
	p := dir + "/residue.go"
	require.NoError(t, os.WriteFile(p, []byte(
		"package p\n\n"+
			"// Widget 装配部件。\n//\n"+
			"// 它不再依赖全局注册表。\n"+
			"func Widget() {}\n"), 0o644))
	for _, f := range mustCheck(t, p) {
		if f.Rule == "audit-marker" {
			require.Contains(t, f.Note, "不再",
				"the finding must quote the matched residue word")
			return
		}
	}
	t.Fatal("expected an audit-marker finding")
}

// ruleHits returns the Text of every finding fired by the given rule.
func ruleHits(fs []finding, rule string) []string {
	var out []string
	for _, f := range fs {
		if f.Rule == rule {
			out = append(out, f.Text)
		}
	}
	return out
}

func scanSource(t *testing.T, name, src string) []finding {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
	fs, err := checkFile(path)
	require.NoError(t, err)
	return fs
}

// TestDocMustStartWithDeclaredName pins that a doc comment starts with the identifier it documents.
// - A mechanically moved trailing comment above a struct field satisfies the slot rule but not this one, so the scanner must catch it.
func TestDocMustStartWithDeclaredName(t *testing.T) {
	src := "package p\n\nvar X int\n\ntype T struct {\n\t// count of things\n\tn int\n}\n\n// Foo does the thing.\nfunc Foo() {}\n"
	fs := scanSource(t, "a.go", src)
	require.Contains(t, ruleHits(fs, "doc-not-name-prefixed"), "n",
		"a field doc that does not start with the field name must be flagged")
	require.NotContains(t, ruleHits(fs, "doc-not-name-prefixed"), "Foo",
		"a name-prefixed function doc must pass")
}

// TestTestFileDocIsOneIntentLinePlusIndex pins that a test doc slot holds exactly one intent line plus the index.
// - Argument and pitfall narration belongs in assertion messages or in the wiki, not in the doc slot.
func TestTestFileDocIsOneIntentLinePlusIndex(t *testing.T) {
	ok := "package p\n\nimport \"testing\"\n\n// TestX 验证契约甲。\nfunc TestX(t *testing.T) {}\n"
	bad := "package p\n\nimport \"testing\"\n\n// TestX 验证契约甲：\n// 没有这条就会形同虚设，因为某机制如何如何。\nfunc TestX(t *testing.T) {}\n"
	require.Empty(t, ruleHits(scanSource(t, "ok_test.go", ok), "test-doc-not-one-sentence"))
	require.Contains(t, ruleHits(scanSource(t, "bad_test.go", bad), "test-doc-not-one-sentence"), "TestX",
		"a multi-line test doc must be flagged")
}

// TestTestDocAllowsWrappedBulletList pins that the intent line may wrap as a bullet list of parallel points.
// - Only prose continuation is a shape violation, and index lines never count toward the shape.
func TestTestDocAllowsWrappedBulletList(t *testing.T) {
	src := "package p\n\nimport \"testing\"\n\n// TestX 钉住 契约甲。\n// - 要点一\n// - 要点二\nfunc TestX(t *testing.T) {}\n"
	require.Empty(t, ruleHits(scanSource(t, "a_test.go", src), "test-doc-not-one-sentence"),
		"a wrapped bullet list must be an acceptable multi-line test doc shape")
}

func TestTestDocProseContinuationStillFlagged(t *testing.T) {
	src := "package p\n\nimport \"testing\"\n\n// TestX 钉住 契约甲。\n// 第二条要点没有列表标记，属散文续行。\nfunc TestX(t *testing.T) {}\n"
	require.Contains(t, ruleHits(scanSource(t, "a_test.go", src), "test-doc-not-one-sentence"), "TestX",
		"a prose continuation line must stay a violation")
}

func TestTestDocLineLengthIsCapped(t *testing.T) {
	long := "// TestX " + strings.Repeat("钉", 200) + "。\n"
	src := "package p\n\nimport \"testing\"\n\n" + long + "func TestX(t *testing.T) {}\n"
	require.Contains(t, ruleHits(scanSource(t, "a_test.go", src), "test-doc-line-too-long"), "TestX",
		"an over-long intent line must be flagged rather than crammed into one physical line")
}

// TestExternalCoordReferenceIsFlagged pins that a comment must not cite a change name or a planning coordinate.
// - Those references only make sense inside a change artifact, where the plan they point at actually lives.
func TestExternalCoordReferenceIsFlagged(t *testing.T) {
	for _, src := range []string{
		"package p\n\n// Foo 钉住 design line 169 的判定。\nfunc Foo() {}\n",
		"package p\n\n// Foo 钉住 验收标准 3 的判定。\nfunc Foo() {}\n",
		"package p\n\n// Foo 覆盖 7.2\u2461 场景。\nfunc Foo() {}\n",
	} {
		hits := ruleHits(scanSource(t, "a.go", src), "external-coord-ref")
		require.NotEmpty(t, hits, "a planning coordinate or change name must be flagged: %q", src)
	}
}

func TestExternalCoordExemptsPlainProse(t *testing.T) {
	src := "package p\n\n// Foo 钉住 契约甲，判定见注册表。\nfunc Foo() {}\n"
	require.Empty(t, ruleHits(scanSource(t, "a.go", src), "external-coord-ref"),
		"index lines carry paths and plain prose must not trip the coordinate check")
}

// writeTree lays out a fixture repo under root: each key is a path, each value its body.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
}

// TestIgnoredGoFilesOutsideGitRepoIsEmpty pins the fallback that keeps a scan outside a work tree behaving as it did before.
// - No git work tree means no exclusions, so the counts still cover every Go file on disk.
func TestIgnoredGoFilesOutsideGitRepoIsEmpty(t *testing.T) {
	require.Empty(t, ignoredGoFiles(t.TempDir()))
}

// TestIgnoredGoFilesReportsGitIgnoredSources pins what the ratchet must refuse to count.
// - A git-ignored source is absent from a checkout, so a count that included it would not be reproducible.
// - Scope is decided relative to the scan root, and nested modules are covered like the root module.
// - The run is skipped when git is unavailable, because the contract is git's own exclusion scope.
func TestIgnoredGoFilesReportsGitIgnoredSources(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required to exercise the repository-scope filter")
	}
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".gitignore":       "wip.go\nvendored/\n",
		"kept.go":          "package p\n",
		"wip.go":           "package p\n",
		"m/go.mod":         "module m\n",
		"m/wip.go":         "package m\n",
		"vendored/deep.go": "package p\n",
	})
	require.NoError(t, exec.Command("git", "init", "-q", root).Run())
	got := ignoredGoFiles(root)
	require.True(t, isIgnored(got, "wip.go"), "an ignored source must leave the ratchet")
	require.True(t, isIgnored(got, filepath.Join("m", "wip.go")), "a nested module must be covered too")
	require.False(t, isIgnored(got, "kept.go"), "a source git does not ignore stays gated")
	files, err := repoGoFiles(root, root, got)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(root, "kept.go")}, files,
		"a wholly ignored directory must take the sources inside it out of the scan")
}

// TestRepoGoFilesDropsIgnoredSources pins the seam the scan loop uses.
// - An ignored file leaves the list, while an empty ignored set leaves the walk untouched.
// - A directory key takes everything beneath it out of the scan.
func TestRepoGoFilesDropsIgnoredSources(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"kept.go": "package p\n", "sub/deep.go": "package sub\n", "gen/ib.go": "package gen\n"})
	files, err := repoGoFiles(root, root, map[string]bool{filepath.Join("sub", "deep.go"): true, "gen": true})
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(root, "kept.go")}, files)
	all, err := repoGoFiles(root, root, map[string]bool{})
	require.NoError(t, err)
	require.Len(t, all, 3, "an empty ignored set must leave the walk untouched")
}

// TestLicenseHeaderIsNotFreeStanding pins that a license header is not a violation.
// - A header above the package clause is not a documentation slot, so the ratchet may not call it free-standing.
func TestLicenseHeaderIsNotFreeStanding(t *testing.T) {
	chdirToRepoRoot(t)
	p := filepath.Join(t.TempDir(), "head.go")
	require.NoError(t, os.WriteFile(p, []byte(
		"// Copyright 2025 tagent authors. All rights reserved.\n"+
			"// Use of this source code is governed by a BSD-style license.\n"+
			"\n"+
			"// Package p does things.\n"+
			"package p\n"), 0o644))
	require.Zero(t, rulesIn(t, p)["free-standing"], "a license header must stay outside the violation set")
}

// TestBlankIdentifierGroupNeedsNoNamePrefix pins that compile-time assertions escape the name check.
// - A doc for `var _ Iface = (*T)(nil)` cannot start with the blank identifier, so the requirement is unsatisfiable.
func TestBlankIdentifierGroupNeedsNoNamePrefix(t *testing.T) {
	chdirToRepoRoot(t)
	p := filepath.Join(t.TempDir(), "assert.go")
	require.NoError(t, os.WriteFile(p, []byte(
		"package p\n\nimport \"io\"\n\n"+
			"// compile-time assertion: T implements io.Closer.\n"+
			"var _ io.Closer = (*T)(nil)\n\n"+
			"type T struct{}\n\n"+
			"func (T) Close() error { return nil }\n"), 0o644))
	require.Zero(t, rulesIn(t, p)["doc-not-name-prefixed"], "the blank identifier must not be demanded as a doc prefix")
}

// TestFindingTextTruncationKeepsValidUTF8 pins that shortening a finding never splits a rune.
// - Chinese comment text is the norm here, so a byte cut mid-rune yields unreadable output.
func TestFindingTextTruncationKeepsValidUTF8(t *testing.T) {
	chdirToRepoRoot(t)
	long := strings.Repeat("记忆", 100)
	got := firstLine(long)
	require.True(t, utf8.ValidString(got), "truncated finding text must stay valid UTF-8")
	require.LessOrEqual(t, utf8.RuneCountInString(got), 121)
}

// TestDirectiveLineDoesNotExemptProseInSameGroup pins that a directive cannot shield its neighbours.
// - One //nolint line once exempted the whole group, turning any content rule off with a single comment.
func TestDirectiveLineDoesNotExemptProseInSameGroup(t *testing.T) {
	chdirToRepoRoot(t)
	p := filepath.Join(t.TempDir(), "mix.go")
	require.NoError(t, os.WriteFile(p, []byte(
		"package p\n\n"+
			"// Foo keeps the legacy path available for callers.\n"+
			"//nolint:gocritic\n"+
			"func Foo() {}\n"), 0o644))
	require.NotZero(t, rulesIn(t, p)["audit-marker"], "prose in a group holding a directive must still be checked")
}

// TestChangeNamesReportsAMissingTree pins that a missing or empty openspec tree stays visible.
// - Without openspec the change-name axis yields no names and reports changeNamesFound false.
// - An openspec/changes directory holding only .gitkeep, hidden directories, and an empty archive directory also reports changeNamesFound false.
// - An isolated fixture carrying active and archived change directories yields the stripped names and reports changeNamesFound true.
func TestChangeNamesReportsAMissingTree(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	reset := func() {
		changeNamesOnce = sync.Once{}
		changeNames = nil
		changeNamesFound = false
	}
	defer func() {
		reset()
		require.NoError(t, os.Chdir(wd))
	}()

	reset()
	require.NoError(t, os.Chdir(t.TempDir()))
	loadChangeNames()
	require.Empty(t, changeNames, "a tree without openspec yields no change names")
	require.False(t, changeNamesFound, "the enumeration must report that it found no openspec tree")

	emptyTree := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(emptyTree, "openspec", "changes", ".hidden-change"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(emptyTree, "openspec", "changes", "archive"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(emptyTree, "openspec", "changes", ".gitkeep"), []byte{}, 0o644))
	reset()
	require.NoError(t, os.Chdir(emptyTree))
	loadChangeNames()
	require.Empty(t, changeNames, "hidden entries and an empty archive directory yield no change names")
	require.False(t, changeNamesFound, "an openspec/changes tree without valid change directories must report changeNamesFound false")

	activeTree := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(activeTree, "openspec", "changes", "sample-active-change"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(activeTree, "openspec", "changes", "archive", "2026-12-01-archived-sample"), 0o755))
	reset()
	require.NoError(t, os.Chdir(activeTree))
	loadChangeNames()
	require.True(t, changeNamesFound, "a tree carrying valid change directories must report changeNamesFound true")
	require.Equal(t, []string{"archived-sample", "sample-active-change"}, changeNames)
}

// TestBlindSpotIsAnnouncedBeforeTheWalk pins that a dropped axis is reported in every mode.
// - A missing openspec tree or one holding only .gitkeep and hidden entries emits the blind-spot warning on stderr.
// - An isolated fixture carrying active and archived change directories stays silent on stderr.
func TestBlindSpotIsAnnouncedBeforeTheWalk(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	reset := func() {
		changeNamesOnce = sync.Once{}
		changeNames = nil
		changeNamesFound = false
	}
	defer func() {
		reset()
		require.NoError(t, os.Chdir(wd))
	}()
	logged := func(t *testing.T) string {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "stderr")
		require.NoError(t, err)
		orig := os.Stderr
		os.Stderr = f
		announceScanBlindSpots()
		require.NoError(t, f.Sync())
		os.Stderr = orig
		require.NoError(t, f.Close())
		b, err := os.ReadFile(f.Name())
		require.NoError(t, err)
		return string(b)
	}

	reset()
	require.NoError(t, os.Chdir(t.TempDir()))
	out := logged(t)
	require.False(t, changeNamesFound, "the announcement must report the enumeration it just ran")
	require.Contains(t, out, "change-name axis", "a run without the openspec tree must name the axis it dropped")

	emptyTree := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(emptyTree, "openspec", "changes", ".hidden-change"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(emptyTree, "openspec", "changes", ".gitkeep"), []byte{}, 0o644))
	reset()
	require.NoError(t, os.Chdir(emptyTree))
	out = logged(t)
	require.Empty(t, changeNames, "hidden entries and .gitkeep yield no change names")
	require.False(t, changeNamesFound, "a tree without valid change directories must report the blind spot")
	require.Contains(t, out, "change-name axis", "a tree with only .gitkeep and hidden entries must warn on stderr")

	activeTree := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(activeTree, "openspec", "changes", "sample-active-change"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(activeTree, "openspec", "changes", "archive", "2026-12-01-archived-sample"), 0o755))
	reset()
	require.NoError(t, os.Chdir(activeTree))
	out = logged(t)
	require.True(t, changeNamesFound, "a fixture tree with active and archived changes must locate them")
	require.Equal(t, []string{"archived-sample", "sample-active-change"}, changeNames)
	require.NotContains(t, out, "change-name axis", "a run that discovered change names must not warn")
}

// TestDocNotBriefBudget pins the doc-shape rule for declaration documentation.
// - A wrapped two-line sentence and a second short paragraph stay within budget.
// - A third prose paragraph is narrative depth; bullets and index lines never count.
func TestDocNotBriefBudget(t *testing.T) {
	chdirToRepoRoot(t)
	dir := t.TempDir()
	thin := filepath.Join(dir, "thin.go")
	require.NoError(t, os.WriteFile(thin, []byte("package p\n\n// Foo does things.\n// It also refuses nil input.\nfunc Foo() {}\n"), 0o644))
	require.Zero(t, rulesIn(t, thin)["doc-not-brief"])
	twopara := filepath.Join(dir, "twopara.go")
	require.NoError(t, os.WriteFile(twopara, []byte("package p\n\n// Foo does things.\n//\n// It also refuses nil input.\nfunc Foo() {}\n"), 0o644))
	require.Zero(t, rulesIn(t, twopara)["doc-not-brief"])
	thick := filepath.Join(dir, "thick.go")
	require.NoError(t, os.WriteFile(thick, []byte("package p\n\n// Foo does things.\n//\n// It also refuses nil input.\n//\n// And it retries once on transport errors.\nfunc Foo() {}\n"), 0o644))
	require.Equal(t, 1, rulesIn(t, thick)["doc-not-brief"])
	bulleted := filepath.Join(dir, "bullets.go")
	require.NoError(t, os.WriteFile(bulleted, []byte("package p\n\n// Foo does things.\n// - first point\n// - second point\n// - third point\nfunc Foo() {}\n"), 0o644))
	require.Zero(t, rulesIn(t, bulleted)["doc-not-brief"])
}
