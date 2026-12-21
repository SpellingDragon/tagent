// Package file is the model-facing file surface of an action agent: the file
// tools one declaration grants, confined to the base directory and the read
// roots the same declaration sets. It adapts the tRPC file tool set, normalizes
// configured roots to real absolute directories, and enforces canonical path
// boundaries before returning results.
package file

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
	trpcfile "trpc.group/trpc-go/trpc-agent-go/tool/file"
)

// SaveFileToolName and the six sibling names are the seven names the
// declaration and the action prompt share.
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

const (
	inputsDirName   = "inputs"
	maxSymlinkDepth = 40
)

// ErrUnknownTool reports a declared tool id the file surface does not carry,
// so a declaration that drifts from the seven tool names stops the assembly
// instead of exposing a name nothing answers.
var ErrUnknownTool = errors.New("file: the declaration names no such file tool")

// ErrDuplicateTool reports a declared tool id named twice: one grant is one
// entry of the request prefix.
var ErrDuplicateTool = errors.New("file: the declaration names the same file tool twice")

// ErrPathOutsideSandbox reports a local path that traverses outside the
// authorized base_directory and read-only roots, or attempts to write outside
// base_directory.
var ErrPathOutsideSandbox = errors.New("file: path is outside base_directory and configured read-only roots")

// ErrWriteRequiresBaseDir reports a request to mount or invoke a file write
// tool without an explicit base directory.
var ErrWriteRequiresBaseDir = errors.New("file: write tools require an explicit base directory")

// ErrInvalidArgs reports malformed, non-object, unknown-field, or trailing tool
// argument JSON rejected before invoking the underlying tool.
var ErrInvalidArgs = errors.New("file: invalid tool arguments")

// ErrInvalidResult reports a tool result that cannot be marshaled or decoded as
// a single JSON object during outbound sandbox verification.
var ErrInvalidResult = errors.New("file: invalid tool result")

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

// Options configures one file surface: the directory relative paths resolve
// under, additional read-only roots for absolute reads, and the granted tools.
type Options struct {
	// BaseDir is the explicit directory relative paths and writes resolve under.
	// When empty, the surface never falls back to "."; write tools are omitted
	// from the default set and refused if explicitly requested in Tools.
	BaseDir string
	// ReadRoots are additional existing directories an absolute read may name;
	// writes stay restricted to BaseDir.
	ReadRoots []string
	// Tools selects the granted tools in declaration order; an empty list
	// grants all seven in Names order when BaseDir is set, or the read-only
	// tools when BaseDir is empty (zero tools if ReadRoots is also empty).
	Tools []string
}

// Surface is the file tool set of one agent: the granted tools over the
// declared base directory, in the order the declaration names them.
type Surface struct {
	baseDir string
	name    string
	inner   trpctool.ToolSet
	tools   []trpctool.Tool
}

// Tools assembles the file surface for opts and returns its guarded tools.
func Tools(opts Options) ([]trpctool.Tool, error) {
	surface, err := New(opts)
	if err != nil {
		return nil, err
	}
	return surface.Tools(context.Background()), nil
}

// New assembles the file surface the options specify. Missing base directories,
// invalid read roots, and write tools declared without an explicit base
// directory are refused at assembly time rather than at first call.
func New(opts Options) (*Surface, error) {
	base := strings.TrimSpace(opts.BaseDir)
	hasBaseDir := base != ""
	granted, err := selectTools(opts.Tools, hasBaseDir)
	if err != nil {
		return nil, err
	}
	readRoots, err := normalizeReadRoots(opts.ReadRoots)
	if err != nil {
		return nil, err
	}
	if !hasBaseDir && len(readRoots) == 0 {
		return &Surface{name: "file", tools: []trpctool.Tool{}}, nil
	}
	innerBase := base
	var realBase string
	innerOpts := []trpcfile.Option{
		trpcfile.WithReadOnlyDirs(readRoots...),
	}
	if hasBaseDir {
		realBase, err = canonicalDir(base)
		if err != nil {
			return nil, fmt.Errorf("file: open the base directory %q: %w", base, err)
		}
	} else {
		innerBase = readRoots[0]
		innerOpts = append(innerOpts,
			trpcfile.WithSaveFileEnabled(false),
			trpcfile.WithReplaceContentEnabled(false),
		)
	}
	innerOpts = append(innerOpts, trpcfile.WithBaseDir(innerBase))
	inner, err := trpcfile.NewToolSet(innerOpts...)
	if err != nil {
		return nil, fmt.Errorf("file: open the base directory %q: %w", innerBase, err)
	}
	guard := newSandbox(realBase, readRoots, hasBaseDir)
	carried := make(map[string]trpctool.Tool, len(granted))
	for _, tool := range inner.Tools(context.Background()) {
		carried[declaredName(tool)] = tool
	}
	tools := make([]trpctool.Tool, 0, len(granted))
	for _, name := range granted {
		tool, ok := carried[name]
		if !ok {
			_ = inner.Close()
			return nil, fmt.Errorf("file: the native file tool set carries no %q tool", name)
		}
		tools = append(tools, guard.wrap(name, tool))
	}
	surfaceBase := ""
	if hasBaseDir {
		surfaceBase = base
	}
	return &Surface{baseDir: surfaceBase, name: inner.Name(), inner: inner, tools: tools}, nil
}

// sandbox tracks the canonical base directory and read-only roots used to
// validate local paths for every granted tool call.
type sandbox struct {
	realBase     string
	readRoots    []string
	hasBaseDir   bool
	hasInputsDir bool
}

// newSandbox constructs a sandbox bound to canonical directory paths.
func newSandbox(realBase string, readRoots []string, hasBaseDir bool) *sandbox {
	hasInputsDir := false
	if hasBaseDir {
		info, err := os.Stat(filepath.Join(realBase, inputsDirName))
		hasInputsDir = err == nil && info.IsDir()
	}
	return &sandbox{
		realBase:     realBase,
		readRoots:    readRoots,
		hasBaseDir:   hasBaseDir,
		hasInputsDir: hasInputsDir,
	}
}

// wrap adapts one native callable tool with sandbox path checks matching its
// read or write scope.
func (s *sandbox) wrap(name string, tool trpctool.Tool) trpctool.Tool {
	callable, ok := tool.(trpctool.CallableTool)
	if !ok {
		return tool
	}
	return &guardedTool{
		name:    name,
		inner:   callable,
		sandbox: s,
	}
}

// guardedTool enforces canonical sandbox checks around a native callable tool.
type guardedTool struct {
	name    string
	inner   trpctool.CallableTool
	sandbox *sandbox
}

// Declaration forwards the native tool declaration unchanged.
func (t *guardedTool) Declaration() *trpctool.Declaration {
	return t.inner.Declaration()
}

// Call checks local paths against the sandbox before invoking the native tool,
// and verifies multi-file and search outputs before returning them.
func (t *guardedTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	switch t.name {
	case ReadFileToolName:
		if err := t.sandbox.checkReadFileArgs(jsonArgs); err != nil {
			return nil, err
		}
		return t.inner.Call(ctx, jsonArgs)
	case ReadMultipleFilesToolName:
		if err := t.sandbox.checkReadMultipleArgs(jsonArgs); err != nil {
			return nil, err
		}
		result, err := t.inner.Call(ctx, jsonArgs)
		if err != nil {
			return result, err
		}
		if err := t.sandbox.verifyReadMultipleResult(result); err != nil {
			return nil, err
		}
		return result, nil
	case SaveFileToolName:
		if err := t.sandbox.checkSaveFileArgs(jsonArgs); err != nil {
			return nil, err
		}
		return t.inner.Call(ctx, jsonArgs)
	case ReplaceContentToolName:
		if err := t.sandbox.checkReplaceContentArgs(jsonArgs); err != nil {
			return nil, err
		}
		return t.inner.Call(ctx, jsonArgs)
	case ListFileToolName:
		if err := t.sandbox.checkListFileArgs(jsonArgs); err != nil {
			return nil, err
		}
		return t.inner.Call(ctx, jsonArgs)
	case SearchFileToolName:
		if err := t.sandbox.checkSearchFileArgs(jsonArgs); err != nil {
			return nil, err
		}
		return t.inner.Call(ctx, jsonArgs)
	case SearchContentToolName:
		if err := t.sandbox.checkSearchContentArgs(jsonArgs); err != nil {
			return nil, err
		}
		result, err := t.inner.Call(ctx, jsonArgs)
		if err != nil {
			return result, err
		}
		if err := t.sandbox.verifySearchContentResult(result); err != nil {
			return nil, err
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownTool, t.name)
	}
}

// decodeStrictObject decodes one JSON object into dst, rejecting empty input,
// non-objects, unknown fields, type mismatches, and trailing tokens.
func decodeStrictObject(raw []byte, dst any) error {
	return decodeObject(raw, dst, true, ErrInvalidArgs)
}

// decodeJSONObject decodes one JSON object into dst, rejecting empty input,
// non-objects, type mismatches, and trailing tokens while tolerating additional
// output fields from the underlying tool implementation.
func decodeJSONObject(raw []byte, dst any, sentinel error) error {
	return decodeObject(raw, dst, false, sentinel)
}

// decodeObject performs strict single-object JSON decoding with the given
// unknown-field policy and error sentinel.
func decodeObject(raw []byte, dst any, disallowUnknown bool, sentinel error) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty JSON input", sentinel)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("%w: expected JSON object", sentinel)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", sentinel, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("%w: trailing JSON token", sentinel)
		}
		return fmt.Errorf("%w: trailing input: %v", sentinel, err)
	}
	return nil
}

// checkReadFileArgs validates the JSON shape and target path of read_file.
func (s *sandbox) checkReadFileArgs(jsonArgs []byte) error {
	var args struct {
		FileName  string `json:"file_name"`
		StartLine *int   `json:"start_line,omitempty"`
		NumLines  *int   `json:"num_lines,omitempty"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	return s.checkReadPath(args.FileName)
}

// checkSaveFileArgs validates the JSON shape and target path of save_file.
func (s *sandbox) checkSaveFileArgs(jsonArgs []byte) error {
	var args struct {
		FileName  string `json:"file_name"`
		Contents  string `json:"contents"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	return s.checkWritePath(args.FileName)
}

// checkReplaceContentArgs validates the JSON shape and target path of
// replace_content.
func (s *sandbox) checkReplaceContentArgs(jsonArgs []byte) error {
	var args struct {
		FileName        string `json:"file_name"`
		OldString       string `json:"old_string"`
		NewString       string `json:"new_string"`
		NumReplacements int    `json:"num_replacements,omitempty"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	return s.checkWritePath(args.FileName)
}

// checkListFileArgs validates the JSON shape and directory path of list_file.
func (s *sandbox) checkListFileArgs(jsonArgs []byte) error {
	var args struct {
		Path     string `json:"path"`
		WithSize bool   `json:"with_size"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	return s.checkBaseDirPath(args.Path)
}

// checkSearchFileArgs validates the JSON shape and directory path of
// search_file.
func (s *sandbox) checkSearchFileArgs(jsonArgs []byte) error {
	var args struct {
		Path          string `json:"path"`
		Pattern       string `json:"pattern"`
		CaseSensitive bool   `json:"case_sensitive"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	return s.checkBaseDirPath(args.Path)
}

// checkReadMultipleArgs validates explicit paths, traversals, and static glob
// prefixes in read_multiple_files requests.
func (s *sandbox) checkReadMultipleArgs(jsonArgs []byte) error {
	var args struct {
		Patterns      []string `json:"patterns"`
		CaseSensitive bool     `json:"case_sensitive"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	for _, pattern := range args.Patterns {
		trimmed := strings.TrimSpace(pattern)
		if isRemoteRef(trimmed) {
			continue
		}
		if trimmed == "" {
			if !s.hasBaseDir {
				return fmt.Errorf("%w: empty pattern requires an explicit base_directory", ErrPathOutsideSandbox)
			}
			continue
		}
		if !hasGlob(trimmed) {
			if err := s.checkReadPath(trimmed); err != nil {
				return err
			}
			continue
		}
		if filepath.IsAbs(trimmed) {
			return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, pattern)
		}
		if strings.Contains(trimmed, "..") {
			return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, pattern)
		}
		if !s.hasBaseDir {
			return fmt.Errorf("%w: glob pattern requires an explicit base_directory: %q", ErrPathOutsideSandbox, pattern)
		}
		if prefix := staticGlobPrefix(trimmed); prefix != "" {
			if err := s.checkReadPath(prefix); err != nil {
				return err
			}
		}
	}
	return nil
}

// verifyReadMultipleResult checks every returned local file entry against the
// canonical read roots so symlink escapes matched by globs fail without
// returning outside file bytes.
func (s *sandbox) verifyReadMultipleResult(result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("%w: marshal read_multiple_files result: %v", ErrInvalidResult, err)
	}
	var payload struct {
		Files []struct {
			FileName string `json:"file_name"`
		} `json:"files"`
	}
	if err := decodeJSONObject(raw, &payload, ErrInvalidResult); err != nil {
		return err
	}
	for _, entry := range payload.Files {
		if err := s.checkReadPath(entry.FileName); err != nil {
			return err
		}
	}
	return nil
}

// checkSearchContentArgs validates the path and non-glob file_pattern fields
// of search_content requests.
func (s *sandbox) checkSearchContentArgs(jsonArgs []byte) error {
	var args struct {
		Path                 string `json:"path"`
		FilePattern          string `json:"file_pattern"`
		FileCaseSensitive    bool   `json:"file_case_sensitive"`
		ContentPattern       string `json:"content_pattern"`
		ContentCaseSensitive bool   `json:"content_case_sensitive"`
	}
	if err := decodeStrictObject(jsonArgs, &args); err != nil {
		return err
	}
	if err := s.checkBaseDirPath(args.Path); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(args.FilePattern)
	if trimmed != "" && !isRemoteRef(trimmed) {
		if filepath.IsAbs(trimmed) {
			return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, args.FilePattern)
		}
		if strings.Contains(trimmed, "..") {
			return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, args.FilePattern)
		}
	}
	return nil
}

// verifySearchContentResult checks every matched local file path against the
// canonical base directory before returning match contents.
func (s *sandbox) verifySearchContentResult(result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("%w: marshal search_content result: %v", ErrInvalidResult, err)
	}
	var payload struct {
		FileMatches []struct {
			FilePath string `json:"file_path"`
		} `json:"file_matches"`
	}
	if err := decodeJSONObject(raw, &payload, ErrInvalidResult); err != nil {
		return err
	}
	for _, entry := range payload.FileMatches {
		if err := s.checkBaseDirPath(entry.FilePath); err != nil {
			return err
		}
	}
	return nil
}

// checkReadPath authorizes a local path whose canonical target resides under
// base_directory or any configured read-only root.
func (s *sandbox) checkReadPath(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if isRemoteRef(trimmed) {
		return nil
	}
	if trimmed == "" {
		if !s.hasBaseDir {
			return fmt.Errorf("%w: empty path requires an explicit base_directory", ErrPathOutsideSandbox)
		}
		return nil
	}
	if filepath.IsAbs(trimmed) {
		resolved, err := resolveCanonical(filepath.Clean(trimmed))
		if err != nil {
			return fmt.Errorf("%w: %q: %v", ErrPathOutsideSandbox, raw, err)
		}
		if !isWithinAnyRoot(resolved, s.realBase, s.readRoots) {
			if strings.Contains(trimmed, "..") {
				return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, raw)
			}
			return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
		}
		return nil
	}
	if !s.hasBaseDir {
		return fmt.Errorf("%w: relative path requires an explicit base_directory: %q", ErrPathOutsideSandbox, raw)
	}
	norm := s.normalizeInputsAlias(trimmed)
	if filepath.IsAbs(norm) {
		return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
	}
	if strings.Contains(norm, "..") {
		return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, raw)
	}
	resolved, err := resolveCanonical(filepath.Join(s.realBase, norm))
	if err != nil {
		return fmt.Errorf("%w: %q: %v", ErrPathOutsideSandbox, raw, err)
	}
	if !isWithinAnyRoot(resolved, s.realBase, s.readRoots) {
		return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
	}
	return nil
}

// checkWritePath restricts local writes and edits to canonical targets inside
// base_directory, excluding read-only roots and symlink escapes.
func (s *sandbox) checkWritePath(raw string) error {
	if !s.hasBaseDir {
		return fmt.Errorf("%w: %q", ErrWriteRequiresBaseDir, raw)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || isRemoteRef(trimmed) {
		return nil
	}
	if filepath.IsAbs(trimmed) {
		return fmt.Errorf("%w: write restricted to base_directory: %q", ErrPathOutsideSandbox, raw)
	}
	norm := s.normalizeInputsAlias(trimmed)
	if filepath.IsAbs(norm) {
		return fmt.Errorf("%w: write restricted to base_directory: %q", ErrPathOutsideSandbox, raw)
	}
	if strings.Contains(norm, "..") {
		return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, raw)
	}
	resolved, err := resolveCanonical(filepath.Join(s.realBase, norm))
	if err != nil {
		return fmt.Errorf("%w: %q: %v", ErrPathOutsideSandbox, raw, err)
	}
	if !isWithinRoot(resolved, s.realBase) {
		return fmt.Errorf("%w: write restricted to base_directory: %q", ErrPathOutsideSandbox, raw)
	}
	return nil
}

// checkBaseDirPath restricts relative directory or search targets to canonical
// locations under base_directory.
func (s *sandbox) checkBaseDirPath(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if isRemoteRef(trimmed) {
		return nil
	}
	if !s.hasBaseDir {
		return fmt.Errorf("%w: base_directory is not configured: %q", ErrPathOutsideSandbox, raw)
	}
	if trimmed == "" {
		return nil
	}
	if filepath.IsAbs(trimmed) {
		return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
	}
	norm := s.normalizeInputsAlias(trimmed)
	if filepath.IsAbs(norm) {
		return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
	}
	if strings.Contains(norm, "..") {
		return fmt.Errorf("%w: '..' traversal is not allowed: %q", ErrPathOutsideSandbox, raw)
	}
	resolved, err := resolveCanonical(filepath.Join(s.realBase, norm))
	if err != nil {
		return fmt.Errorf("%w: %q: %v", ErrPathOutsideSandbox, raw, err)
	}
	if !isWithinRoot(resolved, s.realBase) {
		return fmt.Errorf("%w: %q", ErrPathOutsideSandbox, raw)
	}
	return nil
}

// normalizeInputsAlias mirrors the native inputs/ alias stripping when no
// inputs directory exists under base_directory.
func (s *sandbox) normalizeInputsAlias(relativePath string) string {
	trimmed := strings.TrimSpace(relativePath)
	if s.hasInputsDir {
		return trimmed
	}
	slashed := filepath.ToSlash(trimmed)
	const prefix = inputsDirName + "/"
	if slashed == inputsDirName {
		return ""
	}
	if strings.HasPrefix(slashed, prefix) {
		return filepath.FromSlash(strings.TrimPrefix(slashed, prefix))
	}
	return trimmed
}

// normalizeReadRoots converts configured read roots to deduplicated canonical
// absolute directories and refuses missing or non-directory entries.
func normalizeReadRoots(roots []string) ([]string, error) {
	out := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, raw := range roots {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		realRoot, err := canonicalDir(trimmed)
		if err != nil {
			return nil, fmt.Errorf("file: open the read root %q: %w", raw, err)
		}
		if _, exists := seen[realRoot]; exists {
			continue
		}
		seen[realRoot] = struct{}{}
		out = append(out, realRoot)
	}
	return out, nil
}

// canonicalDir resolves dir to a clean absolute path with symlinks expanded
// and verifies it refers to an existing directory.
func canonicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(resolved)
	info, err := os.Stat(clean)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", dir)
	}
	return clean, nil
}

// resolveCanonical expands symlinks along path, including dangling symlinks
// whose final target does not exist yet.
func resolveCanonical(path string) (string, error) {
	return resolveCanonicalDepth(filepath.Clean(path), 0)
}

// resolveCanonicalDepth recursively resolves symlinks with a depth cap.
func resolveCanonicalDepth(clean string, depth int) (string, error) {
	if depth > maxSymlinkDepth {
		return "", errors.New("too many levels of symbolic links")
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	current := clean
	var suffix []string
	for {
		info, lerr := os.Lstat(current)
		if lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				target, rerr := os.Readlink(current)
				if rerr != nil {
					return "", rerr
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(current), target)
				}
				return resolveCanonicalDepth(joinWithSuffix(target, suffix), depth+1)
			}
			resolved, rerr := filepath.EvalSymlinks(current)
			if rerr != nil {
				return "", rerr
			}
			return joinWithSuffix(resolved, suffix), nil
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", lerr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return clean, nil
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

// joinWithSuffix appends reversed path components onto base.
func joinWithSuffix(base string, suffix []string) string {
	result := base
	for i := len(suffix) - 1; i >= 0; i-- {
		result = filepath.Join(result, suffix[i])
	}
	return filepath.Clean(result)
}

// isWithinAnyRoot reports whether candidate is inside base or any read root.
func isWithinAnyRoot(candidate, base string, readRoots []string) bool {
	if isWithinRoot(candidate, base) {
		return true
	}
	for _, root := range readRoots {
		if isWithinRoot(candidate, root) {
			return true
		}
	}
	return false
}

// isWithinRoot reports whether candidate equals root or lies beneath it.
func isWithinRoot(candidate, root string) bool {
	if candidate == "" || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// isRemoteRef reports whether raw names a non-local workspace or artifact ref.
func isRemoteRef(raw string) bool {
	return strings.HasPrefix(raw, "workspace://") || strings.HasPrefix(raw, "artifact://")
}

// hasGlob reports whether pattern carries glob metacharacters.
func hasGlob(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[{")
}

// staticGlobPrefix returns the directory prefix preceding the first glob
// metacharacter in pattern.
func staticGlobPrefix(pattern string) string {
	idx := strings.IndexAny(pattern, "*?[{")
	if idx < 0 {
		return pattern
	}
	prefix := pattern[:idx]
	sepIdx := strings.LastIndexAny(prefix, `/\`)
	if sepIdx < 0 {
		return ""
	}
	return prefix[:sepIdx]
}

// selectTools resolves the granted names: no declaration grants all seven in
// Names order when hasBaseDir is true, or only the read-only tools when
// hasBaseDir is false. A written declaration grants its entries in its own
// order and refuses write tools when hasBaseDir is false.
func selectTools(declared []string, hasBaseDir bool) ([]string, error) {
	if len(declared) == 0 {
		if hasBaseDir {
			return Names(), nil
		}
		return readOnlyNames(), nil
	}
	granted := make([]string, 0, len(declared))
	seen := make(map[string]bool, len(declared))
	for _, raw := range declared {
		name := strings.TrimSpace(raw)
		if !known(name) {
			return nil, fmt.Errorf("%w: %q", ErrUnknownTool, raw)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateTool, name)
		}
		if !hasBaseDir && isWriteTool(name) {
			return nil, fmt.Errorf("%w: %q", ErrWriteRequiresBaseDir, name)
		}
		seen[name] = true
		granted = append(granted, name)
	}
	return granted, nil
}

// isWriteTool reports whether name mutates files on disk.
func isWriteTool(name string) bool {
	return name == SaveFileToolName || name == ReplaceContentToolName
}

// readOnlyNames returns the non-mutating tool names in Names order.
func readOnlyNames() []string {
	all := Names()
	out := make([]string, 0, len(all))
	for _, name := range all {
		if !isWriteTool(name) {
			out = append(out, name)
		}
	}
	return out
}

// known reports whether one name belongs to the seven tool names.
func known(name string) bool {
	for _, candidate := range Names() {
		if candidate == name {
			return true
		}
	}
	return false
}

// declaredName reports the name one native tool declares.
func declaredName(tool trpctool.Tool) string {
	if tool == nil || tool.Declaration() == nil {
		return ""
	}
	return tool.Declaration().Name
}

// Tools implements the tool set interface: the granted tools in declaration
// order.
func (s *Surface) Tools(context.Context) []trpctool.Tool {
	return s.tools
}

// Close implements the tool set interface: the surface holds no resource the
// native tool set does not already release.
func (s *Surface) Close() error {
	if s.inner == nil {
		return nil
	}
	return s.inner.Close()
}

// Name implements the tool set interface.
func (s *Surface) Name() string {
	return s.name
}
