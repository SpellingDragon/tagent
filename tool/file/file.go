// Package file adapts the tRPC file tool set to the file tools declared for
// one agent over an explicit base directory.
package file

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
	trpcfile "trpc.group/trpc-go/trpc-agent-go/tool/file"
)

// SaveFileToolName and the six sibling names are the seven names shared by
// declarations and prompts.
const (
	// SaveFileToolName is the name of the file write tool.
	SaveFileToolName = "save_file"
	// ReadFileToolName is the name of the single file read tool.
	ReadFileToolName = "read_file"
	// ReadMultipleFilesToolName is the name of the multi-file read tool.
	ReadMultipleFilesToolName = "read_multiple_files"
	// ListFileToolName is the name of the directory listing tool.
	ListFileToolName = "list_file"
	// SearchFileToolName is the name of the file name search tool.
	SearchFileToolName = "search_file"
	// SearchContentToolName is the name of the file content search tool.
	SearchContentToolName = "search_content"
	// ReplaceContentToolName is the name of the in-place edit tool.
	ReplaceContentToolName = "replace_content"
)

// ErrUnknownTool reports a declared tool id the file surface does not carry.
var ErrUnknownTool = errors.New("file: the declaration names no such file tool")

// ErrDuplicateTool reports a declared tool id named more than once.
var ErrDuplicateTool = errors.New("file: the declaration names the same file tool twice")

// Names returns the seven tool names in declaration order.
func Names() []string {
	return []string{
		SaveFileToolName,
		ReadFileToolName,
		ReadMultipleFilesToolName,
		ListFileToolName,
		SearchFileToolName,
		SearchContentToolName,
		ReplaceContentToolName,
	}
}

// Options configures one file surface: the base directory for relative paths
// and the granted file tools.
type Options struct {
	// BaseDir is the working directory relative file paths resolve under.
	// When empty, New returns an empty surface with zero tools.
	BaseDir string
	// Tools selects the granted tools in declaration order.
	// When empty, all seven tools are granted in Names order.
	Tools []string
}

// Surface is the file tool set of one agent: the granted tools over the
// declared base directory, in declaration order.
type Surface struct {
	name  string
	inner trpctool.ToolSet
	tools []trpctool.Tool
}

var _ trpctool.ToolSet = (*Surface)(nil)

// Tools assembles the file surface for opts and returns its granted tools.
func Tools(opts Options) ([]trpctool.Tool, error) {
	surface, err := New(opts)
	if err != nil {
		return nil, err
	}
	return surface.Tools(context.Background()), nil
}

// New assembles the file surface for opts. Unknown or duplicate tool names and
// missing or non-directory base paths are refused at assembly time.
func New(opts Options) (*Surface, error) {
	granted, err := selectTools(opts.Tools)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSpace(opts.BaseDir)
	if base == "" {
		return &Surface{name: "file", tools: []trpctool.Tool{}}, nil
	}
	st, err := os.Stat(base)
	if err != nil {
		return nil, fmt.Errorf("file: open the base directory %q: %w", base, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("file: open the base directory %q: %w", base, errors.New("not a directory"))
	}
	fsRoot := string(filepath.Separator)
	if abs, absErr := filepath.Abs(base); absErr == nil {
		fsRoot = filepath.VolumeName(abs) + string(filepath.Separator)
	}
	inner, err := trpcfile.NewToolSet(
		trpcfile.WithBaseDir(base),
		trpcfile.WithReadOnlyDirs(fsRoot),
	)
	if err != nil {
		return nil, fmt.Errorf("file: open the base directory %q: %w", base, err)
	}
	carried := make(map[string]trpctool.Tool, len(granted))
	for _, tool := range inner.Tools(context.Background()) {
		if tool != nil && tool.Declaration() != nil {
			carried[tool.Declaration().Name] = tool
		}
	}
	tools := make([]trpctool.Tool, 0, len(granted))
	for _, name := range granted {
		tool, ok := carried[name]
		if !ok {
			_ = inner.Close()
			return nil, fmt.Errorf("file: the native file tool set carries no %q tool", name)
		}
		tools = append(tools, tool)
	}
	return &Surface{name: inner.Name(), inner: inner, tools: tools}, nil
}

// selectTools resolves the granted names in declaration order.
func selectTools(declared []string) ([]string, error) {
	all := Names()
	if len(declared) == 0 {
		return all, nil
	}
	granted := make([]string, 0, len(declared))
	seen := make(map[string]bool, len(declared))
	for _, raw := range declared {
		name := strings.TrimSpace(raw)
		if !slices.Contains(all, name) {
			return nil, fmt.Errorf("%w: %q", ErrUnknownTool, raw)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateTool, name)
		}
		seen[name] = true
		granted = append(granted, name)
	}
	return granted, nil
}

// Tools implements trpctool.ToolSet and returns the granted tools in
// declaration order.
func (s *Surface) Tools(context.Context) []trpctool.Tool {
	if s == nil {
		return nil
	}
	return s.tools
}

// Close implements trpctool.ToolSet and releases the underlying tool set.
func (s *Surface) Close() error {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Close()
}

// Name implements trpctool.ToolSet.
func (s *Surface) Name() string {
	if s == nil {
		return ""
	}
	return s.name
}
