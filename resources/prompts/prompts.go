// Package prompts exposes the read-only builtin markdown templates compiled
// into the binary as fallback instructions when declarations omit custom files.
package prompts

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// BuiltinPrefix marks declaration references targeting an embedded template.
const BuiltinPrefix = "builtin:"

//go:embed *.md
var embeddedTemplates embed.FS

var (
	templatesByFile = map[string]string{}
	sortedFileNames []string
)

func init() {
	entries, err := fs.ReadDir(embeddedTemplates, ".")
	if err != nil {
		panic(fmt.Sprintf("prompts: read embedded templates: %v", err))
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		data, err := embeddedTemplates.ReadFile(entry.Name())
		if err != nil {
			panic(fmt.Sprintf("prompts: read embedded template %q: %v", entry.Name(), err))
		}
		templatesByFile[entry.Name()] = string(data)
		sortedFileNames = append(sortedFileNames, entry.Name())
	}
	sort.Strings(sortedFileNames)
}

// ParseBuiltin splits a builtin:<name> reference into its template name and a
// flag reporting whether ref carries BuiltinPrefix.
func ParseBuiltin(ref string) (name string, isBuiltin bool) {
	trimmed := strings.TrimSpace(ref)
	if !strings.HasPrefix(trimmed, BuiltinPrefix) {
		return "", false
	}
	return strings.TrimPrefix(trimmed, BuiltinPrefix), true
}

// Lookup resolves a builtin template by exact file name, stem without .md, or
// builtin:<name> reference while rejecting traversal paths.
func Lookup(name string) (string, bool) {
	key := strings.TrimSpace(name)
	if stripped, ok := ParseBuiltin(key); ok {
		key = strings.TrimSpace(stripped)
	}
	if key == "" || strings.Contains(key, "/") || strings.Contains(key, `\`) || strings.Contains(key, "..") || strings.ContainsRune(key, 0) {
		return "", false
	}
	if body, ok := templatesByFile[key]; ok {
		return body, true
	}
	if !strings.HasSuffix(key, ".md") {
		body, ok := templatesByFile[key+".md"]
		return body, ok
	}
	return "", false
}

// MustLookup returns the builtin template body for name or panics with name.
func MustLookup(name string) string {
	body, ok := Lookup(name)
	if !ok {
		panic(fmt.Sprintf("prompts: unknown builtin template %q", name))
	}
	return body
}

// Names returns a sorted copy of the embedded template file names.
func Names() []string {
	out := make([]string, len(sortedFileNames))
	copy(out, sortedFileNames)
	return out
}
