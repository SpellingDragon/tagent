// Command comment_policy checks Go sources against the repository comment whitelist:
// documentation comments may only state a contract, and any pointer to longer-lived
// documentation must use the index form.
//
// - Length never decides compliance: content shape is the only judge.
// - Rules are named in the output and documented on the matcher table below.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// finding is one policy violation.
type finding struct {
	Path string
	Line int
	Rule string
	Note string
	Text string
}

func (f finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %s | %s", f.Path, f.Line, f.Rule, f.Note, f.Text)
}

// auditMarker matches iteration and process residue inside a doc comment: change
// entry numbers, round numbers, dates and replacement narration.
var auditMarker = regexp.MustCompile(`(?i)(§[0-9]|\b轮[0-9]+\b|\b20[0-9]{2}-[0-9]{2}|已移除|已废弃|已删除|不再|曾经|历史上|教训|审阅发现|原计划|第一版|旧实现|旧版|本次变更|上一轮|这一轮|修复于|重构于|取代原|\blegacy\b|\bpreviously\b|\bno longer\b|\bdeprecated in\b|\bwas removed\b)`)

// legacySymbolName matches a Go symbol whose name embeds the residue word: a symbol cannot
// be renamed without changing the API, and its name is the concept rather than a comment
// about one (SchemaLegacyV2, SchemaLegacyV1, legacyMarkerFields, ErrLegacySchemaLine).
// The unqualified word is left alone — the declared-name mask covers the one case where it
// is the documented symbol.
var legacySymbolName = regexp.MustCompile(`\b(?:[A-Za-z0-9_]+[Ll]egacy|[Ll]egacy[A-Za-z0-9_]+)[A-Za-z0-9_]*\b`)

// legacyFormatPhrase matches the noun phrases that name the format itself: a row, line,
// schema, capture, shape or dump of it, its v1 and v2 versions, its JSONL import and its
// field set. A doc group joins wrapped lines with a space, so a phrase may straddle a break.
var legacyFormatPhrase = regexp.MustCompile(`(?i)\blegacy\s+(?:rows?|lines?|imports?|schemas?|captures?|shapes?|formats?|structures?|trajector(?:y|ies)|dumps?|fields?|v1|v2|one|jsonl)\b`)

// maskDomainVocabulary replaces the record vocabulary that names the legacy formats with a
// placeholder before the residue rules read the prose: the v1 dump and v2 capture schemas
// are declared format names, so a doc comment stating which format a value belongs to
// states a contract rather than narrating a change. The mask is a closed list on
// purpose — an unqualified residue word still matches, so narration outside these shapes is
// still reported, a masked shape cannot carry a change story, and a domain phrase never
// shields the narration beside it in the same group.
func maskDomainVocabulary(prose string) string {
	for _, re := range []*regexp.Regexp{legacySymbolName, legacyFormatPhrase} {
		prose = re.ReplaceAllString(prose, "____")
	}
	return prose
}

// rationale matches design reasoning: why a shape was chosen over another.
var rationale = regexp.MustCompile(`(?i)(之所以|理由[:：]|因为.{0,80}(所以|故)|选择.{0,40}(而|但)排[除]|权衡|否决|(排除|摒弃).{0,20}方案|为了避免|为防止|这是关键|关键是|教训是)`)

// mechanismStep matches implementation narration that the code already expresses.
var mechanismStep = regexp.MustCompile(`(?i)(先.{0,30}(再|然后|之后)|在 [A-Za-z0-9_]+ 锁内|按序执行|流程[:：]|步骤[:：]|第[一二三四五六七八九十]步)`)

// changeArtifactRef marks references to change-process artifacts, which are not
// long-lived documentation.
var changeArtifactRef = regexp.MustCompile(`openspec/changes/`)

// indexLine is the only accepted form of a documentation pointer.
var indexLine = regexp.MustCompile(`^\s*(契约|规格):\s+\S+\s*$`)

// briefProseParagraphs is the doc-shape budget: a responsibility statement may run two
// prose paragraphs; anything deeper is documentation, not a godoc stub.
const briefProseParagraphs = 2

// countBriefProseParagraphs counts narrative paragraphs of a doc group: runs of
// non-blank lines that are neither bullets nor index lines. Physical line wraps are not
// depth — Go authors hard-wrap sentences — while a third paragraph is a narrative the
// mechanism documentation section should own. Blank lines carry no content, and "- " bullets are
// scannable by construction.
func countBriefProseParagraphs(text string) int {
	n, in := 0, false
	for _, raw := range strings.Split(text, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
			in = false
			continue
		}
		if !in {
			n++
			in = true
		}
	}
	return n
}

// directivePrefixes and todoLine are the mechanically exempt comment shapes.
var (
	directivePrefixes = []string{"//go:", "//line ", "//export ", "//cgo ", "/*go:", "/*line ", "//nolint:"}
	todoLine          = regexp.MustCompile(`^\s*TODO\([A-Za-z0-9_.-]+\):[^。；;]*$`)
	exportedName      = regexp.MustCompile(`^[A-Z]`)
)

func main() {
	verbose := flag.Bool("v", false, "print every finding")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: comment_policy [-v] [dir...]")
	}
	flag.Parse()
	dirs := flag.Args()
	if len(dirs) == 0 {
		dirs = []string{"."}
	}

	var all []finding
	announceScanBlindSpots()
	ignored := ignoredGoFiles(".")
	if n := len(ignored); n > 0 {
		names := make([]string, 0, n)
		for f := range ignored {
			names = append(names, f)
		}
		sort.Strings(names)
		fmt.Fprintf(os.Stderr, "comment_policy: %d git-ignored Go file(s) are outside the scan: %s\n", n, strings.Join(names, " "))
	}
	seenFile := map[string]bool{}
	for _, d := range dirs {
		files, err := repoGoFiles(".", d, ignored)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", d, err)
			os.Exit(1)
		}
		for _, f := range files {
			if seenFile[f] {
				continue
			}
			seenFile[f] = true
			fs2, err := checkFile(f)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
				os.Exit(1)
			}
			all = append(all, fs2...)
		}
	}
	all = dropRedundantPackageDocs(all)
	sort.Slice(all, func(i, j int) bool {
		if all[i].Path != all[j].Path {
			return all[i].Path < all[j].Path
		}
		return all[i].Line < all[j].Line
	})
	if *verbose {
		for _, f := range all {
			fmt.Println(f.String())
		}
	}
	fmt.Printf("comment_policy: %d finding(s) over %v\n", len(all), dirs)
	if len(all) > 0 {
		os.Exit(1)
	}
}

// collectGoFiles walks dir for Go files, not descending into nested modules.
// collectGoFiles walks one scan directory. Files under overlapping scan
// directories are checked once each: a nested spelling and its enclosing root
// name the same file, and counting it twice would report a file against itself.
func collectGoFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == dir {
				return nil
			}
			if name := d.Name(); name == "vendor" || name == ".git" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			if st, e := os.Stat(filepath.Join(path, "go.mod")); e == nil && !st.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// checkFile applies every rule to one file.
func checkFile(path string) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	docSlots := map[*ast.CommentGroup]string{}
	collectDocSlots(file, docSlots)

	var out []finding
	isTest := strings.HasSuffix(path, "_test.go")
	for _, g := range file.Comments {
		text := strings.TrimSpace(g.Text())
		if text == "" || isExempt(g) {
			continue
		}
		line := fset.Position(g.Pos()).Line
		declName, isSlot := docSlots[g]
		if !isSlot && !licenseHeader(g, file) {
			out = append(out, finding{Path: path, Line: line, Rule: "free-standing", Note: "comment is not in a documentation slot", Text: firstLine(text)})
			out = append(out, checkDocGroup(path, fset, g, text, isTest, "")...)
			continue
		}
		out = append(out, checkDocGroup(path, fset, g, text, isTest, declName)...)
	}
	out = append(out, checkCoverage(fset, file, path, isTest)...)
	out = append(out, checkDocForm(fset, file, path, isTest)...)
	return out, nil
}

// collectDocSlots records every comment group that sits in a documentation slot.
func collectDocSlots(file *ast.File, into map[*ast.CommentGroup]string) {
	if file.Doc != nil {
		into[file.Doc] = ""
	}
	name := func(names []*ast.Ident) string {
		if len(names) == 0 {
			return ""
		}
		return names[0].Name
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.GenDecl:
			if v.Doc != nil {
				into[v.Doc] = ""
				for _, sp := range v.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						into[v.Doc] = ts.Name.Name
						break
					}
					if vs, ok := sp.(*ast.ValueSpec); ok {
						into[v.Doc] = name(vs.Names)
						break
					}
				}
			}
		case *ast.FuncDecl:
			if v.Doc != nil {
				into[v.Doc] = v.Name.Name
			}
		case *ast.ValueSpec:
			if v.Doc != nil {
				into[v.Doc] = name(v.Names)
			}
		case *ast.TypeSpec:
			if v.Doc != nil {
				into[v.Doc] = v.Name.Name
			}
		case *ast.ImportSpec:
			if v.Doc != nil {
				into[v.Doc] = ""
			}
		case *ast.Field:
			if v.Doc != nil {
				into[v.Doc] = name(v.Names)
			}
		}
		return true
	})
}

// isExempt reports mechanical directives and single-line actionable TODOs.
// Exemption is decided per group but only when every line is a directive: one
// //nolint line must not shield the prose beside it, or a single comment would turn
// the whole content-rule set off. CommentGroup.Text drops directive lines, so the
// prose that remains is still checked.
func isExempt(g *ast.CommentGroup) bool {
	if len(g.List) == 0 {
		return false
	}
	directives := 0
	for _, c := range g.List {
		t := strings.TrimSpace(c.Text)
		for _, pre := range directivePrefixes {
			if strings.HasPrefix(t, pre) {
				directives++
				break
			}
		}
	}
	if directives == len(g.List) {
		return true
	}
	if len(g.List) == 1 && todoLine.MatchString(strings.TrimPrefix(g.List[0].Text, "//")) {
		return true
	}
	return false
}

// licenseHeaderLine opens a file's licence block.
var licenseHeaderLine = regexp.MustCompile(`(?i)^\s*copyright\b`)

// licenseHeader reports the licence block above the package clause. Go attaches only
// the last comment group before the clause as the file's documentation, so a header is
// never a documentation slot; treating it as a stray comment would push a batch to
// delete the header in order to go green.
func licenseHeader(g *ast.CommentGroup, file *ast.File) bool {
	if g.Pos() >= file.Package || len(g.List) == 0 {
		return false
	}
	text := strings.TrimPrefix(strings.TrimSpace(g.List[0].Text), "//")
	return licenseHeaderLine.MatchString(strings.TrimSpace(text))
}

// externalCoord catches references that only make sense inside a change artifact:
// a design-line pointer, a phase/step coordinate, or a red-green narrative. It is
// merged with the change-name axis (externalCoordRef) so one rule owns the whole
// "external document coordinate" idea instead of two overlapping word lists.
var externalCoord = regexp.MustCompile(`(?i)(design line\s*\d+|阶段\s*\d|验收标准\s*\d|\d+\.\d+[①②③④]|Red→green|Fail-before|before the fix)`)

// changeNamesOnce caches the enumeration of change names (active and archived).
var changeNamesOnce sync.Once

// changeNames lists every change name this repo has carried. Archived entries are
// stored date-prefixed, so the prefix is stripped: the comment audience cites the
// name, not the directory.
var changeNames []string

// changeNamesFound records whether the enumeration located an openspec tree. Without
// the tree the change-name axis stops applying, and a silent gap reads as a clean run,
// so the caller says it out loud.
var changeNamesFound bool

// loadChangeNames enumerates active and archived change names from the nearest
// openspec/changes directory above the working directory.
// Hidden entries and the archive container directory are skipped; changeNamesFound
// is true only when at least one valid change name is discovered.
func loadChangeNames() {
	names := map[string]bool{}
	changeNames = nil
	changeNamesFound = false
	root := "."
	changesDir := ""
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(root, "openspec", "changes")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			changesDir = candidate
			break
		}
		root = filepath.Join(root, "..")
	}
	if changesDir == "" {
		return
	}
	add := func(dir string, skipArchive bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			n := e.Name()
			if strings.HasPrefix(n, ".") {
				continue
			}
			if skipArchive && n == "archive" {
				continue
			}
			if len(n) > 11 && n[4] == '-' && n[7] == '-' {
				n = n[11:]
			}
			if len(n) >= 8 && strings.Contains(n, "-") {
				names[n] = true
			}
		}
	}
	add(changesDir, true)
	add(filepath.Join(changesDir, "archive"), false)
	for n := range names {
		changeNames = append(changeNames, n)
	}
	sort.Strings(changeNames)
	changeNamesFound = len(changeNames) > 0
}

// announceScanBlindSpots states every axis the scan will not apply, before the walk
// starts. A measure-only run prints a bare count, so a gap discovered after the walk
// would be too late to report: the reading a batch closes on would already look clean.
func announceScanBlindSpots() {
	changeNamesOnce.Do(loadChangeNames)
	if !changeNamesFound {
		fmt.Fprintln(os.Stderr, "comment_policy: no openspec/changes tree above the working directory; the change-name axis of external-coord-ref is not applied")
	}
}

// nonIndexProse drops index lines: they carry paths by design, so a change name or
// a docs path inside an index line is the sanctioned form, not a citation.
func nonIndexProse(text string) string {
	var kept []string
	for _, l := range strings.Split(text, "\n") {
		if indexLine.MatchString(strings.TrimSpace(l)) {
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n")
}

func externalCoordRef(prose string) string {
	changeNamesOnce.Do(loadChangeNames)
	if m := externalCoord.FindString(prose); m != "" {
		return m
	}
	for _, n := range changeNames {
		if strings.Contains(prose, n) {
			return n
		}
	}
	return ""
}

// ignoredGoFiles reports the Go sources under root that git treats as ignored, keyed by
// path relative to root; a key may name a directory, which then excludes everything
// beneath it.
//
// - The ratchet may not count any of them, and a query failing for any other reason is reported rather than swallowed.
func ignoredGoFiles(root string) map[string]bool {
	out := map[string]bool{}
	cmd := exec.Command("git", "-C", root, "ls-files", "-i", "-o", "--exclude-standard", "--", "*.go")
	buf, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		if msg != "" && !strings.Contains(msg, "not a git repository") {
			fmt.Fprintf(os.Stderr, "comment_policy: git ignored-file query failed (%s); counting every Go file on disk instead\n", msg)
		}
		return out
	}
	for _, line := range strings.Split(string(buf), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out[filepath.Clean(line)] = true
		}
	}
	return out
}

// repoGoFiles is collectGoFiles narrowed to the repository scope: an entry is dropped
// only when its path relative to root is in ignored. A path that cannot be made
// relative to root is kept, so this filter can remove git-ignored files and can never
// silently drop a file the ratchet is meant to gate.
func repoGoFiles(root, dir string, ignored map[string]bool) ([]string, error) {
	files, err := collectGoFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(ignored) == 0 {
		return files, nil
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		rel, e := filepath.Rel(root, f)
		if e != nil || !isIgnored(ignored, filepath.Clean(rel)) {
			out = append(out, f)
		}
	}
	return out, nil
}

// isIgnored reports a path the repository scope excludes: the path itself is a key, or an
// ancestor directory of it is. See ignoredGoFiles for why a directory may be a key.
func isIgnored(ignored map[string]bool, rel string) bool {
	for p := rel; p != "" && p != "." && p != string(filepath.Separator); p = filepath.Dir(p) {
		if ignored[p] {
			return true
		}
	}
	return false
}

// checkDocGroup applies content rules to one documentation comment.
// A declared identifier may itself embed a residue word, and quoting that name at the
// head of its own doc is the symbol being documented rather than change narration, so
// the residue rules run over the text with the declared name masked out. The repository's
// own domain vocabulary is masked the same way: naming the format a value belongs to is
// the contract, not the story of how the code got here.
func checkDocGroup(path string, fset *token.FileSet, g *ast.CommentGroup, text string, isTest bool, declName string) []finding {
	var out []finding
	line := fset.Position(g.Pos()).Line
	add := func(rule, note string) {
		out = append(out, finding{Path: path, Line: line, Rule: rule, Note: note, Text: firstLine(text)})
	}
	prose := text
	if declName != "" && declName != "_" {
		prose = strings.ReplaceAll(prose, declName, "____")
	}
	prose = maskDomainVocabulary(prose)
	switch {
	case auditMarker.MatchString(prose):
		add("audit-marker", fmt.Sprintf("doc comment carries change/iteration residue: %q", auditMarker.FindString(prose)))
	case rationale.MatchString(prose):
		add("rationale", "doc comment carries design reasoning; state only the contract")
	}
	if mechanismStep.MatchString(prose) && !isTest {
		add("mechanism-narrative", "doc comment narrates implementation steps the code already shows")
	}
	if changeArtifactRef.MatchString(text) {
		add("process-artifact-ref", "documentation may not point at change artifacts")
	}
	if coord := externalCoordRef(nonIndexProse(text)); coord != "" {
		add("external-coord-ref", fmt.Sprintf("comment cites a planning coordinate or a change name: %q", coord))
	}
	if n := countBriefProseParagraphs(nonIndexProse(text)); n > briefProseParagraphs {
		add("doc-not-brief", fmt.Sprintf("doc carries %d prose paragraphs beyond the %d-paragraph responsibility statement; keep bullets and a brief contract statement", n, briefProseParagraphs))
	}
	return out
}

// dropRedundantPackageDocs removes missing-package-doc findings from files in a
// package that does have a package doc somewhere: the package comment belongs to the
// package, so requiring it in every file would force duplicate package docs (which the
// go tool itself rejects) and produce near-duplicate findings per file.
func dropRedundantPackageDocs(all []finding) []finding {
	pkgsWithDoc := map[string]bool{}
	dirs := map[string]bool{}
	for _, f := range all {
		if f.Rule == "missing-package-doc" {
			dirs[filepath.Dir(f.Path)] = true
		}
	}
	for dir := range dirs {
		files, err := collectGoFiles(dir)
		if err != nil {
			continue
		}
		for _, file := range files {
			fset := token.NewFileSet()
			parsed, perr := parser.ParseFile(fset, file, nil, parser.PackageClauseOnly|parser.ParseComments)
			if perr == nil && parsed.Doc != nil && strings.TrimSpace(parsed.Doc.Text()) != "" {
				pkgsWithDoc[dir] = true
				break
			}
		}
	}
	kept := make([]finding, 0, len(all))
	for _, f := range all {
		if f.Rule == "missing-package-doc" && pkgsWithDoc[filepath.Dir(f.Path)] {
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// checkCoverage enforces package documentation, exported-symbol documentation and
// the responsibility index a test file must declare.
// A method on an unexported receiver is not part of the rendered API surface, so it
// carries no public documentation obligation.
func checkCoverage(fset *token.FileSet, file *ast.File, path string, isTest bool) []finding {
	var out []finding
	if file.Doc == nil || strings.TrimSpace(file.Doc.Text()) == "" {
		out = append(out, finding{Path: path, Line: fset.Position(file.Package).Line, Rule: "missing-package-doc", Note: "package has no doc comment", Text: "package " + file.Name.Name})
	}
	if isTest {
		return out
	}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || !exportedName.MatchString(fd.Name.Name) {
			continue
		}
		label := fd.Name.Name
		if fd.Recv != nil {
			recv := recvName(fd)
			if !exportedName.MatchString(recv) {
				continue
			}
			label = recv + "." + fd.Name.Name
		}
		if fd.Doc == nil {
			out = append(out, finding{Path: path, Line: fset.Position(fd.Pos()).Line, Rule: "missing-symbol-doc", Note: "exported function has no doc comment", Text: label})
		}
	}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range gd.Specs {
			name := ""
			switch s := sp.(type) {
			case *ast.TypeSpec:
				if s.Doc == nil && gd.Doc == nil && exportedName.MatchString(s.Name.Name) {
					name = s.Name.Name
				}
			case *ast.ValueSpec:
				if s.Doc == nil && gd.Doc == nil {
					for _, id := range s.Names {
						if exportedName.MatchString(id.Name) {
							name = id.Name
						}
					}
				}
			}
			if name != "" {
				out = append(out, finding{Path: path, Line: fset.Position(sp.Pos()).Line, Rule: "missing-symbol-doc", Note: "exported declaration has no doc comment", Text: name})
			}
		}
	}
	return out
}

// firstLine shortens a finding's text for display. The cut is taken by rune: the
// comment corpus is Chinese, and a byte cut lands inside a rune, yielding text no
// terminal can decode.
func firstLine(text string) string {
	l := strings.SplitN(strings.TrimSpace(text), "\n", 2)[0]
	if r := []rune(l); utf8.RuneCountInString(l) > 120 {
		l = string(r[:120]) + "…"
	}
	return l
}

// recvName renders a receiver's base type name for a finding label.
func recvName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return "?"
}

// testDocMaxLineRunes caps how much a single test-doc line may carry, so the
// one-intent-line norm cannot be satisfied by cramming a paragraph into one line.
const testDocMaxLineRunes = 160

// docContentLines returns a doc group's substantive lines: blank separators,
// index lines (契约:/规格:) and directives are not documentation prose.
func docContentLines(g *ast.CommentGroup) []string {
	if g == nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(g.Text(), "\n") {
		t := strings.TrimSpace(l)
		if t == "" || indexLine.MatchString(t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// checkDocForm enforces the two shape rules a filled doc slot must still obey:
// a declaration doc starts with the identifier it documents, and a test doc
// stays a single intent line (argument and pitfall narration belong in
// assertion messages or in the wiki). Without these, mechanically moving a
// trailing comment above a field would "pass" while teaching nothing.
// The length cap is there so that "one line" cannot quietly become a paragraph.
func checkDocForm(fset *token.FileSet, file *ast.File, path string, isTest bool) []finding {
	var out []finding
	name := func(pos token.Pos, ident, rule, note string) {
		out = append(out, finding{Path: path, Line: fset.Position(pos).Line, Rule: rule, Note: note, Text: ident})
	}
	must := func(pos token.Pos, ident string, g *ast.CommentGroup) {
		if g == nil || ident == "" || ident == "_" {
			return
		}
		lines := docContentLines(g)
		if len(lines) > 0 && !strings.HasPrefix(lines[0], ident) {
			name(pos, ident, "doc-not-name-prefixed", "doc comment must start with the documented identifier")
		}
	}
	for _, d := range file.Decls {
		switch decl := d.(type) {
		case *ast.FuncDecl:
			must(decl.Pos(), decl.Name.Name, decl.Doc)
			if isTest && strings.HasPrefix(decl.Name.Name, "Test") {
				lines := docContentLines(decl.Doc)
				for i, l := range lines {
					if i > 0 && !strings.HasPrefix(l, "- ") {
						name(decl.Pos(), decl.Name.Name, "test-doc-not-one-sentence",
							"test doc must be one intent line, an optional bullet list, and the index; move prose into the assertion message or the wiki")
						break
					}
				}
				for _, l := range lines {
					if utf8.RuneCountInString(l) > testDocMaxLineRunes {
						name(decl.Pos(), decl.Name.Name, "test-doc-line-too-long",
							"test doc line exceeds the shape limit; split the intent into a bullet list or move the detail into a long-lived document")
						break
					}
				}
			}
		case *ast.GenDecl:
			var groupNames []string
			for _, sp := range decl.Specs {
				switch spec := sp.(type) {
				case *ast.TypeSpec:
					groupNames = append(groupNames, spec.Name.Name)
					must(spec.Pos(), spec.Name.Name, spec.Doc)
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						if id.Name == "_" {
							continue
						}
						groupNames = append(groupNames, id.Name)
					}
					if len(spec.Names) == 1 {
						must(spec.Pos(), spec.Names[0].Name, spec.Doc)
					}
				}
			}
			if decl.Doc != nil && len(groupNames) > 0 {
				lines := docContentLines(decl.Doc)
				if len(lines) > 0 && !startsWithAny(lines[0], groupNames) {
					name(decl.Pos(), strings.Join(groupNames, ","), "doc-not-name-prefixed",
						"doc comment must start with the documented identifier")
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.StructType:
			if t.Fields != nil {
				for _, f := range t.Fields.List {
					must(f.Pos(), fieldLabel(f), f.Doc)
				}
			}
		case *ast.InterfaceType:
			if t.Methods != nil {
				for _, f := range t.Methods.List {
					must(f.Pos(), fieldLabel(f), f.Doc)
				}
			}
		}
		return true
	})
	return out
}

// fieldLabel is the identifier a field doc must name: the single field name, or
// "" for an embedded/anonymous field which carries no such obligation.
func fieldLabel(f *ast.Field) string {
	if len(f.Names) == 1 {
		return f.Names[0].Name
	}
	return ""
}

func startsWithAny(line string, names []string) bool {
	for _, n := range names {
		if strings.HasPrefix(line, n) {
			return true
		}
	}
	return false
}
