package file

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestSurfaceGrantsDeclaredTools pins the selection the declaration drives.
// - a declaration naming no tool grants all seven in the frozen order
// - a declaration naming tools grants exactly its entries in its own order
// - a declaration naming an unknown id is refused by name
// - a declaration naming the same id twice is refused by name
// - a base directory that does not exist refuses the assembly by name
func TestSurfaceGrantsDeclaredTools(t *testing.T) {
	dir := t.TempDir()

	t.Run("no declaration grants all seven", func(t *testing.T) {
		surface := newSurface(t, Options{BaseDir: dir})
		assertTools(t, surface, Names())
	})

	t.Run("a written declaration grants its own order", func(t *testing.T) {
		granted := []string{ReplaceContentToolName, ReadFileToolName, SearchContentToolName}
		surface := newSurface(t, Options{BaseDir: dir, Tools: granted})
		assertTools(t, surface, granted)
	})

	t.Run("unknown id", func(t *testing.T) {
		_, err := New(Options{BaseDir: dir, Tools: []string{"read_everything"}})
		if !errors.Is(err, ErrUnknownTool) {
			t.Fatalf("New = %v, want ErrUnknownTool", err)
		}
	})

	t.Run("duplicate id", func(t *testing.T) {
		_, err := New(Options{BaseDir: dir, Tools: []string{ReadFileToolName, ReadFileToolName}})
		if !errors.Is(err, ErrDuplicateTool) {
			t.Fatalf("New = %v, want ErrDuplicateTool", err)
		}
	})

	t.Run("missing base directory", func(t *testing.T) {
		_, err := New(Options{BaseDir: filepath.Join(dir, "absent")})
		if err == nil || !strings.Contains(err.Error(), "base directory") {
			t.Fatalf("New = %v, want a named refusal beside the missing directory", err)
		}
	})
}

// TestSurfaceAnswersTheDeclaredTools pins that the granted tools read, write, edit, list and search one real base directory.
// - save_file writes a relative path under the base directory
// - replace_content edits the written file in place
// - read_file answers the edited content
// - read_multiple_files answers every globbed file
// - list_file and search_file answer the directory and the glob
// - search_content answers the line that carries the pattern
func TestSurfaceAnswersTheDeclaredTools(t *testing.T) {
	dir := t.TempDir()
	surface := newSurface(t, Options{BaseDir: dir})

	callSurface(t, surface, SaveFileToolName, `{"file_name":"notes/a.txt","contents":"alpha\nneedle here\n","overwrite":true}`)
	callSurface(t, surface, ReplaceContentToolName, `{"file_name":"notes/a.txt","old_string":"needle here","new_string":"replaced value"}`)

	var read struct {
		Contents string `json:"contents"`
	}
	result, err := callSurface(t, surface, ReadFileToolName, `{"file_name":"notes/a.txt"}`)
	decodeCall(t, result, err, &read)
	if !strings.Contains(read.Contents, "replaced value") {
		t.Fatalf("read_file contents = %q, want the replaced line", read.Contents)
	}

	var multiple struct {
		Files []struct {
			FileName string `json:"file_name"`
		} `json:"files"`
	}
	result, err = callSurface(t, surface, ReadMultipleFilesToolName, `{"patterns":["notes/*.txt"]}`)
	decodeCall(t, result, err, &multiple)
	if len(multiple.Files) != 1 || multiple.Files[0].FileName != "notes/a.txt" {
		t.Fatalf("read_multiple_files = %+v, want notes/a.txt", multiple.Files)
	}

	var listed struct {
		Files []string `json:"files"`
	}
	result, err = callSurface(t, surface, ListFileToolName, `{"path":"notes"}`)
	decodeCall(t, result, err, &listed)
	if len(listed.Files) != 1 || listed.Files[0] != "a.txt" {
		t.Fatalf("list_file = %v, want a.txt", listed.Files)
	}

	var searched struct {
		Files []string `json:"files"`
	}
	result, err = callSurface(t, surface, SearchFileToolName, `{"path":"","pattern":"**/*.txt"}`)
	decodeCall(t, result, err, &searched)
	if len(searched.Files) != 1 || searched.Files[0] != "notes/a.txt" {
		t.Fatalf("search_file = %v, want notes/a.txt", searched.Files)
	}

	var matched struct {
		FileMatches []struct {
			FilePath string `json:"file_path"`
		} `json:"file_matches"`
	}
	result, err = callSurface(t, surface, SearchContentToolName, `{"path":"","file_pattern":"**/*.txt","content_pattern":"replaced"}`)
	decodeCall(t, result, err, &matched)
	if len(matched.FileMatches) != 1 || matched.FileMatches[0].FilePath != "notes/a.txt" {
		t.Fatalf("search_content = %+v, want notes/a.txt", matched.FileMatches)
	}
}

// TestSurfaceRefusesPathsOutsideTheBaseDirectory pins that a path climbing out of the base directory is refused and nothing is written outside.
// - a relative read climbing out with .. is refused by name
// - a relative write climbing out with .. is refused by name and writes nothing
// - an absolute read outside every root is refused by name
func TestSurfaceRefusesPathsOutsideTheBaseDirectory(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "inside")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatalf("mkdir base: %v", err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	surface := newSurface(t, Options{BaseDir: base})

	_, err := callSurface(t, surface, ReadFileToolName, `{"file_name":"../outside.txt"}`)
	if err == nil || !strings.Contains(err.Error(), "'..'") {
		t.Fatalf("read outside = %v, want the traversal refusal", err)
	}

	_, err = callSurface(t, surface, SaveFileToolName, `{"file_name":"../written.txt","contents":"x","overwrite":true}`)
	if err == nil || !strings.Contains(err.Error(), "'..'") {
		t.Fatalf("write outside = %v, want the traversal refusal", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "written.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("write outside left %q behind", filepath.Join(root, "written.txt"))
	}

	_, err = callSurface(t, surface, ReadFileToolName, `{"file_name":`+quote(t, outside)+`}`)
	if err == nil || !strings.Contains(err.Error(), "outside base_directory") {
		t.Fatalf("absolute read = %v, want the root refusal", err)
	}
}

// TestSurfaceWithoutBaseDir verifies surface isolation when BaseDir is empty.
//   - Never falls back to ".".
//   - Never mounts write tools.
//   - Confines reads strictly to explicit ReadRoots.
func TestSurfaceWithoutBaseDir(t *testing.T) {
	parent := t.TempDir()
	cwdDir := filepath.Join(parent, "cwd")
	roDir := filepath.Join(parent, "ro")
	if err := os.MkdirAll(cwdDir, 0o755); err != nil {
		t.Fatalf("mkdir cwd: %v", err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatalf("mkdir ro: %v", err)
	}
	cwdSecret := filepath.Join(cwdDir, "cwd_secret.txt")
	if err := os.WriteFile(cwdSecret, []byte("CWD-TOP-SECRET\n"), 0o644); err != nil {
		t.Fatalf("write cwd secret: %v", err)
	}
	allowedFile := filepath.Join(roDir, "allowed.txt")
	if err := os.WriteFile(allowedFile, []byte("ALLOWED-RO-CONTENT\n"), 0o644); err != nil {
		t.Fatalf("write allowed file: %v", err)
	}
	if err := os.Symlink(cwdSecret, filepath.Join(roDir, "escape.txt")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	t.Chdir(cwdDir)

	t.Run("empty base and empty read roots expose zero tools", func(t *testing.T) {
		tools, err := Tools(Options{})
		if err != nil {
			t.Fatalf("Tools(Options{}) = %v, want nil error", err)
		}
		if len(tools) != 0 {
			t.Fatalf("Tools(Options{}) returned %d tools, want 0", len(tools))
		}
		surface, err := New(Options{ReadRoots: []string{"   "}})
		if err != nil {
			t.Fatalf("New(whitespace ReadRoots) = %v, want nil error", err)
		}
		if len(surface.Tools(context.Background())) != 0 {
			t.Fatalf("New(whitespace ReadRoots) returned %d tools, want 0", len(surface.Tools(context.Background())))
		}
		if err := surface.Close(); err != nil {
			t.Fatalf("Close empty surface: %v", err)
		}
		readOnlyEmpty, err := Tools(Options{Tools: []string{ReadFileToolName}})
		if err != nil {
			t.Fatalf("Tools(read_file without roots) = %v, want nil error", err)
		}
		if len(readOnlyEmpty) != 0 {
			t.Fatalf("Tools(read_file without roots) returned %d tools, want 0", len(readOnlyEmpty))
		}
	})

	t.Run("explicit write tool without base directory is refused", func(t *testing.T) {
		for _, tc := range []Options{
			{Tools: []string{SaveFileToolName}},
			{Tools: []string{ReplaceContentToolName}},
			{ReadRoots: []string{roDir}, Tools: []string{SaveFileToolName}},
			{ReadRoots: []string{roDir}, Tools: []string{ReadFileToolName, " " + ReplaceContentToolName + " "}},
		} {
			if _, err := New(tc); !errors.Is(err, ErrWriteRequiresBaseDir) {
				t.Fatalf("New(%+v) = %v, want ErrWriteRequiresBaseDir", tc, err)
			}
			if _, err := Tools(tc); !errors.Is(err, ErrWriteRequiresBaseDir) {
				t.Fatalf("Tools(%+v) = %v, want ErrWriteRequiresBaseDir", tc, err)
			}
		}
		if err := (&sandbox{hasBaseDir: false}).checkWritePath("a.txt"); !errors.Is(err, ErrWriteRequiresBaseDir) {
			t.Fatalf("checkWritePath without baseDir = %v, want ErrWriteRequiresBaseDir", err)
		}
	})

	t.Run("read roots without base directory mount only read tools and block CWD", func(t *testing.T) {
		tools, err := Tools(Options{ReadRoots: []string{roDir}})
		if err != nil {
			t.Fatalf("Tools(ReadRoots) = %v", err)
		}
		want := []string{
			ReadFileToolName,
			ReadMultipleFilesToolName,
			ListFileToolName,
			SearchFileToolName,
			SearchContentToolName,
		}
		got := make([]string, 0, len(tools))
		for _, tool := range tools {
			name := tool.Declaration().Name
			if name == SaveFileToolName || name == ReplaceContentToolName {
				t.Fatalf("Tools(ReadRoots) unexpectedly mounted write tool %q", name)
			}
			got = append(got, name)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("Tools(ReadRoots) = %v, want %v", got, want)
		}

		surface := newSurface(t, Options{ReadRoots: []string{roDir}})
		var read struct {
			Contents string `json:"contents"`
		}
		result, err := callSurface(t, surface, ReadFileToolName, `{"file_name":`+quote(t, allowedFile)+`}`)
		decodeCall(t, result, err, &read)
		if !strings.Contains(read.Contents, "ALLOWED-RO-CONTENT") {
			t.Fatalf("read_file(allowed) = %q, want ALLOWED-RO-CONTENT", read.Contents)
		}

		var multiple struct {
			Files []struct {
				FileName string `json:"file_name"`
				Contents string `json:"contents"`
			} `json:"files"`
		}
		result, err = callSurface(t, surface, ReadMultipleFilesToolName, `{"patterns":[`+quote(t, allowedFile)+`]}`)
		decodeCall(t, result, err, &multiple)
		if len(multiple.Files) != 1 || !strings.Contains(multiple.Files[0].Contents, "ALLOWED-RO-CONTENT") {
			t.Fatalf("read_multiple_files(allowed) = %+v, want allowed.txt content", multiple.Files)
		}

		for _, tc := range []struct {
			label string
			tool  string
			args  string
		}{
			{"relative cwd secret", ReadFileToolName, `{"file_name":"cwd_secret.txt"}`},
			{"absolute cwd secret", ReadFileToolName, `{"file_name":` + quote(t, cwdSecret) + `}`},
			{"relative read root file", ReadFileToolName, `{"file_name":"allowed.txt"}`},
			{"symlink escape to cwd", ReadFileToolName, `{"file_name":` + quote(t, filepath.Join(roDir, "escape.txt")) + `}`},
			{"empty read_file path", ReadFileToolName, `{}`},
			{"multi relative cwd secret", ReadMultipleFilesToolName, `{"patterns":["cwd_secret.txt"]}`},
			{"multi absolute cwd secret", ReadMultipleFilesToolName, `{"patterns":[` + quote(t, cwdSecret) + `]}`},
			{"multi relative glob", ReadMultipleFilesToolName, `{"patterns":["*.txt"]}`},
			{"multi empty pattern", ReadMultipleFilesToolName, `{"patterns":[""]}`},
			{"list_file empty path", ListFileToolName, `{"path":""}`},
			{"search_file empty path", SearchFileToolName, `{"path":"","pattern":"*.txt"}`},
			{"search_content empty path", SearchContentToolName, `{"path":"","file_pattern":"*.txt","content_pattern":"ALLOWED"}`},
		} {
			res, callErr := callSurface(t, surface, tc.tool, tc.args)
			if !errors.Is(callErr, ErrPathOutsideSandbox) {
				t.Fatalf("%s: %s(%s) = (%v, %v), want ErrPathOutsideSandbox", tc.label, tc.tool, tc.args, res, callErr)
			}
			if encoded, mErr := json.Marshal(res); mErr == nil && strings.Contains(string(encoded), "CWD-TOP-SECRET") {
				t.Fatalf("%s: leaked CWD secret bytes: %s", tc.label, encoded)
			}
		}
	})
}

// TestSurfaceFailClosedOnMalformedJSONAndInvalidResults verifies fail-closed I/O.
//   - Rejects malformed, non-object, unknown-field, wrong-type, and trailing JSON inputs.
//   - Fails closed on invalid outbound payloads.
func TestSurfaceFailClosedOnMalformedJSONAndInvalidResults(t *testing.T) {
	dir := t.TempDir()
	realBase, err := canonicalDir(dir)
	if err != nil {
		t.Fatalf("canonicalDir: %v", err)
	}
	guard := newSandbox(realBase, nil, true)

	wrongTypeByTool := map[string]string{
		SaveFileToolName:          `{"file_name":123}`,
		ReadFileToolName:          `{"file_name":123}`,
		ReadMultipleFilesToolName: `{"patterns":"not-a-slice"}`,
		ListFileToolName:          `{"path":123}`,
		SearchFileToolName:        `{"path":123}`,
		SearchContentToolName:     `{"path":123}`,
		ReplaceContentToolName:    `{"file_name":123}`,
	}
	commonMalformed := []struct {
		label string
		args  string
	}{
		{"invalid syntax", `{bad`},
		{"empty input", ``},
		{"whitespace only", " \t\n "},
		{"null", `null`},
		{"array", `[]`},
		{"trailing object", `{}{}`},
		{"trailing garbage", `{} trailing`},
		{"unknown field", `{"unknown_evil":1}`},
	}

	for _, name := range Names() {
		stub := &recordingTool{name: name}
		wrapped := guard.wrap(name, stub).(trpctool.CallableTool)
		cases := append([]struct {
			label string
			args  string
		}(nil), commonMalformed...)
		cases = append(cases, struct {
			label string
			args  string
		}{label: "wrong field type", args: wrongTypeByTool[name]})

		for _, tc := range cases {
			res, callErr := wrapped.Call(context.Background(), []byte(tc.args))
			if !errors.Is(callErr, ErrInvalidArgs) {
				t.Fatalf("%s [%s]: Call(%q) = (%v, %v), want ErrInvalidArgs", name, tc.label, tc.args, res, callErr)
			}
			if stub.calls != 0 {
				t.Fatalf("%s [%s]: underlying tool called %d times, want 0", name, tc.label, stub.calls)
			}
		}
	}

	t.Run("unknown guarded tool name fails closed", func(t *testing.T) {
		stub := &recordingTool{name: "mystery_tool"}
		wrapped := guard.wrap("mystery_tool", stub).(trpctool.CallableTool)
		if _, callErr := wrapped.Call(context.Background(), []byte(`{}`)); !errors.Is(callErr, ErrUnknownTool) {
			t.Fatalf("unknown guarded tool = %v, want ErrUnknownTool", callErr)
		}
		if stub.calls != 0 {
			t.Fatalf("unknown guarded tool called %d times, want 0", stub.calls)
		}
	})

	t.Run("all real trpcfile optional fields are accepted", func(t *testing.T) {
		surface := newSurface(t, Options{BaseDir: dir})
		if _, callErr := callSurface(t, surface, SaveFileToolName, `{"file_name":"sample.txt","contents":"line1\nneedle\nline3\n","overwrite":true}`); callErr != nil {
			t.Fatalf("save_file failed: %v", callErr)
		}
		if _, callErr := callSurface(t, surface, ReplaceContentToolName, `{"file_name":"sample.txt","old_string":"needle","new_string":"updated","num_replacements":1}`); callErr != nil {
			t.Fatalf("replace_content failed: %v", callErr)
		}

		var read struct {
			Contents string `json:"contents"`
		}
		res, callErr := callSurface(t, surface, ReadFileToolName, `{"file_name":"sample.txt","start_line":2,"num_lines":1}`)
		decodeCall(t, res, callErr, &read)
		if !strings.Contains(read.Contents, "updated") {
			t.Fatalf("read_file with start_line/num_lines = %q, want updated", read.Contents)
		}

		res, callErr = callSurface(t, surface, ReadMultipleFilesToolName, `{"patterns":["*.txt"],"case_sensitive":true}`)
		decodeCall(t, res, callErr, &map[string]any{})

		res, callErr = callSurface(t, surface, ListFileToolName, `{"path":"","with_size":true}`)
		decodeCall(t, res, callErr, &map[string]any{})

		res, callErr = callSurface(t, surface, SearchFileToolName, `{"path":"","pattern":"*.txt","case_sensitive":true}`)
		decodeCall(t, res, callErr, &map[string]any{})

		res, callErr = callSurface(t, surface, SearchContentToolName, `{"path":"","file_pattern":"*.txt","file_case_sensitive":true,"content_pattern":"updated","content_case_sensitive":true}`)
		decodeCall(t, res, callErr, &map[string]any{})

		if _, writeErr := callSurface(t, surface, SaveFileToolName, `{"file_name":"evil.txt","contents":"x","overwrite":true,"unknown_evil":1}`); !errors.Is(writeErr, ErrInvalidArgs) {
			t.Fatalf("save_file unknown field = %v, want ErrInvalidArgs", writeErr)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "evil.txt")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("malformed save_file created evil.txt")
		}
	})

	t.Run("outbound verification fails closed on invalid results", func(t *testing.T) {
		invalidResults := []any{
			make(chan int),
			nil,
			[]string{"not-an-object"},
		}
		for _, bad := range invalidResults {
			if err := guard.verifyReadMultipleResult(bad); !errors.Is(err, ErrInvalidResult) {
				t.Fatalf("verifyReadMultipleResult(%T) = %v, want ErrInvalidResult", bad, err)
			}
			if err := guard.verifySearchContentResult(bad); !errors.Is(err, ErrInvalidResult) {
				t.Fatalf("verifySearchContentResult(%T) = %v, want ErrInvalidResult", bad, err)
			}
		}
		if err := guard.verifyReadMultipleResult(map[string]any{"files": "oops"}); !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("verifyReadMultipleResult(type mismatch) = %v, want ErrInvalidResult", err)
		}
		if err := guard.verifySearchContentResult(map[string]any{"file_matches": "oops"}); !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("verifySearchContentResult(type mismatch) = %v, want ErrInvalidResult", err)
		}

		for _, tc := range []struct {
			name string
			args string
		}{
			{ReadMultipleFilesToolName, `{"patterns":["*.txt"]}`},
			{SearchContentToolName, `{"path":"","file_pattern":"*.txt","content_pattern":"x"}`},
		} {
			stub := &recordingTool{name: tc.name, result: make(chan int)}
			wrapped := guard.wrap(tc.name, stub).(trpctool.CallableTool)
			res, callErr := wrapped.Call(context.Background(), []byte(tc.args))
			if !errors.Is(callErr, ErrInvalidResult) || res != nil {
				t.Fatalf("%s invalid result = (%v, %v), want (nil, ErrInvalidResult)", tc.name, res, callErr)
			}
		}
	})
}

type recordingTool struct {
	name   string
	calls  int
	result any
	err    error
}

func (r *recordingTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: r.name}
}

func (r *recordingTool) Call(context.Context, []byte) (any, error) {
	r.calls++
	return r.result, r.err
}

// newSurface builds the surface one test runs over and releases it at the end.
func newSurface(t *testing.T, opts Options) *Surface {
	t.Helper()
	surface, err := New(opts)
	if err != nil {
		t.Fatalf("New(%+v): %v", opts, err)
	}
	t.Cleanup(func() {
		if err := surface.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
	return surface
}

// assertTools pins the declared names one surface carries, in order.
func assertTools(t *testing.T, surface *Surface, want []string) {
	t.Helper()
	got := make([]string, 0, len(surface.Tools(context.Background())))
	for _, tool := range surface.Tools(context.Background()) {
		got = append(got, tool.Declaration().Name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("surface tools = %v, want %v", got, want)
	}
}

// callSurface calls one named tool of the surface with a raw argument object.
func callSurface(t *testing.T, surface *Surface, name, args string) (any, error) {
	t.Helper()
	for _, tool := range surface.Tools(context.Background()) {
		if tool.Declaration().Name != name {
			continue
		}
		callable, ok := tool.(trpctool.CallableTool)
		if !ok {
			t.Fatalf("tool %q carries no call surface", name)
		}
		return callable.Call(context.Background(), []byte(args))
	}
	t.Fatalf("surface carries no %q tool", name)
	return nil, nil
}

// decodeCall folds one successful call result onto a typed answer.
func decodeCall(t *testing.T, result any, err error, into any) {
	t.Helper()
	if err != nil {
		t.Fatalf("call = %v", err)
	}
	raw, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatalf("marshal result: %v", marshalErr)
	}
	if unmarshalErr := json.Unmarshal(raw, into); unmarshalErr != nil {
		t.Fatalf("unmarshal result %s: %v", raw, unmarshalErr)
	}
}

// quote renders one path as a JSON string literal.
func quote(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %q: %v", value, err)
	}
	return string(raw)
}
