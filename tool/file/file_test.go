package file

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestSurfaceGrantsDeclaredTools pins declaration-driven tool selection and validation.
// - an empty tool list with a valid base directory grants all seven tools in Names order
// - an explicit tool list preserves its declaration order
// - unknown or duplicate tool ids fail with ErrUnknownTool or ErrDuplicateTool regardless of BaseDir
// - a missing or non-directory base path fails with a named base directory error
func TestSurfaceGrantsDeclaredTools(t *testing.T) {
	dir := t.TempDir()

	t.Run("default grants all seven", func(t *testing.T) {
		surface := newSurface(t, Options{BaseDir: dir})
		assertTools(t, surface, Names())
		if surface.Name() != "file" {
			t.Fatalf("surface.Name() = %q, want %q", surface.Name(), "file")
		}
		tools, err := Tools(Options{BaseDir: dir})
		if err != nil {
			t.Fatalf("Tools(BaseDir): %v", err)
		}
		if len(tools) != len(Names()) {
			t.Fatalf("Tools(BaseDir) count = %d, want %d", len(tools), len(Names()))
		}
	})

	t.Run("declared order is preserved", func(t *testing.T) {
		granted := []string{ReplaceContentToolName, ReadFileToolName, SearchContentToolName}
		surface := newSurface(t, Options{BaseDir: dir, Tools: granted})
		assertTools(t, surface, granted)
	})

	t.Run("unknown id is refused", func(t *testing.T) {
		for _, base := range []string{"", dir} {
			_, err := New(Options{BaseDir: base, Tools: []string{"read_everything"}})
			if !errors.Is(err, ErrUnknownTool) {
				t.Fatalf("New(base=%q, unknown) = %v, want ErrUnknownTool", base, err)
			}
		}
	})

	t.Run("duplicate id is refused", func(t *testing.T) {
		for _, base := range []string{"", dir} {
			_, err := New(Options{BaseDir: base, Tools: []string{ReadFileToolName, " " + ReadFileToolName + " "}})
			if !errors.Is(err, ErrDuplicateTool) {
				t.Fatalf("New(base=%q, duplicate) = %v, want ErrDuplicateTool", base, err)
			}
		}
	})

	t.Run("missing base directory is refused", func(t *testing.T) {
		_, err := New(Options{BaseDir: filepath.Join(dir, "absent")})
		if err == nil || !strings.Contains(err.Error(), "base directory") {
			t.Fatalf("New(missing) = %v, want base directory error", err)
		}
	})

	t.Run("file path as base directory is refused", func(t *testing.T) {
		filePath := filepath.Join(dir, "regular.txt")
		if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
		_, err := New(Options{BaseDir: filePath})
		if err == nil || !strings.Contains(err.Error(), "base directory") {
			t.Fatalf("New(regular file) = %v, want base directory error", err)
		}
	})
}

// TestSurfaceEmptyBaseDirMountsZeroTools verifies empty BaseDir returns zero tools without falling back to the current directory.
// - New and Tools expose zero tools when BaseDir is empty or whitespace
// - Close on an empty surface is idempotent
func TestSurfaceEmptyBaseDirMountsZeroTools(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "cwd_only.txt"), []byte("CWD-DATA\n"), 0o644); err != nil {
		t.Fatalf("write cwd fixture: %v", err)
	}
	t.Chdir(cwd)

	for _, opts := range []Options{
		{},
		{BaseDir: "   "},
		{Tools: []string{ReadFileToolName, SaveFileToolName}},
	} {
		surface, err := New(opts)
		if err != nil {
			t.Fatalf("New(%+v) = %v, want nil error", opts, err)
		}
		if got := surface.Tools(context.Background()); len(got) != 0 {
			t.Fatalf("New(%+v) exposed %d tools, want 0", opts, len(got))
		}
		if surface.Name() != "file" {
			t.Fatalf("New(%+v).Name() = %q, want %q", opts, surface.Name(), "file")
		}
		if err := surface.Close(); err != nil {
			t.Fatalf("first Close(%+v): %v", opts, err)
		}
		if err := surface.Close(); err != nil {
			t.Fatalf("second Close(%+v): %v", opts, err)
		}

		tools, err := Tools(opts)
		if err != nil {
			t.Fatalf("Tools(%+v) = %v, want nil error", opts, err)
		}
		if len(tools) != 0 {
			t.Fatalf("Tools(%+v) returned %d tools, want 0", opts, len(tools))
		}
	}
}

// TestSurfaceAnswersDeclaredToolsAndSystemReadablePaths verifies all seven tools over BaseDir, system-readable paths, and idempotent Close.
// - save_file, replace_content, read_file, read_multiple_files, list_file, search_file, and search_content operate under BaseDir
// - read_file reads system-readable absolute paths outside BaseDir
// - Surface satisfies trpctool.ToolSet and io.Closer with idempotent Close
func TestSurfaceAnswersDeclaredToolsAndSystemReadablePaths(t *testing.T) {
	dir := t.TempDir()
	externalDir := t.TempDir()
	externalFile := filepath.Join(externalDir, "system_readable.txt")
	if err := os.WriteFile(externalFile, []byte("EXTERNAL-OK\n"), 0o644); err != nil {
		t.Fatalf("write external fixture: %v", err)
	}

	surface, err := New(Options{BaseDir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var _ trpctool.ToolSet = surface
	var _ io.Closer = surface

	if _, err := callSurface(t, surface, SaveFileToolName, `{"file_name":"notes/a.txt","contents":"alpha\nneedle here\nomega\n","overwrite":true}`); err != nil {
		t.Fatalf("save_file: %v", err)
	}
	if _, err := callSurface(t, surface, ReplaceContentToolName, `{"file_name":"notes/a.txt","old_string":"needle here","new_string":"replaced value"}`); err != nil {
		t.Fatalf("replace_content: %v", err)
	}

	var read struct {
		Contents string `json:"contents"`
	}
	result, err := callSurface(t, surface, ReadFileToolName, `{"file_name":"notes/a.txt","start_line":2,"num_lines":1}`)
	decodeCall(t, result, err, &read)
	if !strings.Contains(read.Contents, "replaced value") {
		t.Fatalf("read_file(relative slice) = %q, want replaced value", read.Contents)
	}

	var externalRead struct {
		Contents string `json:"contents"`
	}
	result, err = callSurface(t, surface, ReadFileToolName, `{"file_name":`+quote(t, externalFile)+`}`)
	decodeCall(t, result, err, &externalRead)
	if !strings.Contains(externalRead.Contents, "EXTERNAL-OK") {
		t.Fatalf("read_file(external) = %q, want EXTERNAL-OK", externalRead.Contents)
	}

	if _, statErr := os.Stat("/etc/hosts"); statErr == nil {
		var hostsRead struct {
			Contents string `json:"contents"`
		}
		result, err = callSurface(t, surface, ReadFileToolName, `{"file_name":"/etc/hosts","start_line":1,"num_lines":5}`)
		decodeCall(t, result, err, &hostsRead)
		if strings.TrimSpace(hostsRead.Contents) == "" {
			t.Fatalf("read_file(/etc/hosts) returned empty contents")
		}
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
		t.Fatalf("list_file = %v, want [a.txt]", listed.Files)
	}

	var searched struct {
		Files []string `json:"files"`
	}
	result, err = callSurface(t, surface, SearchFileToolName, `{"path":"","pattern":"**/*.txt"}`)
	decodeCall(t, result, err, &searched)
	if len(searched.Files) != 1 || searched.Files[0] != "notes/a.txt" {
		t.Fatalf("search_file = %v, want [notes/a.txt]", searched.Files)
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

	if err := surface.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := surface.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// newSurface builds one surface for a test and closes it on cleanup.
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

// callSurface invokes one named tool on the surface with raw JSON arguments.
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

// decodeCall unmarshals one successful tool result into dst.
func decodeCall(t *testing.T, result any, err error, dst any) {
	t.Helper()
	if err != nil {
		t.Fatalf("call = %v", err)
	}
	raw, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatalf("marshal result: %v", marshalErr)
	}
	if unmarshalErr := json.Unmarshal(raw, dst); unmarshalErr != nil {
		t.Fatalf("unmarshal result %s: %v", raw, unmarshalErr)
	}
}

// quote encodes one string as a JSON literal.
func quote(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %q: %v", value, err)
	}
	return string(raw)
}
