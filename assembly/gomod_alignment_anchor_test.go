// 契约: docs/wiki/agent/agent-architecture.md#module-position
package assembly

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const trpcAgentGoModulePath = "trpc.group/trpc-go/trpc-agent-go"

func parseTrpcVersionFromGoMod(content string) (requireVer, replaceVer string) {
	inRequire := false
	inReplace := false
	for _, rawLine := range strings.Split(content, "\n") {
		if idx := strings.Index(rawLine, "//"); idx >= 0 {
			rawLine = rawLine[:idx]
		}
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inRequire = true
			continue
		}
		if strings.HasPrefix(line, "replace (") || line == "replace(" {
			inReplace = true
			continue
		}
		if line == ")" {
			inRequire = false
			inReplace = false
			continue
		}
		if strings.HasPrefix(line, "replace ") || inReplace {
			trimmed := strings.TrimSpace(strings.TrimPrefix(line, "replace "))
			parts := strings.SplitN(trimmed, "=>", 2)
			if len(parts) == 2 {
				leftFields := strings.Fields(parts[0])
				rightFields := strings.Fields(parts[1])
				if len(leftFields) >= 1 && leftFields[0] == trpcAgentGoModulePath && len(rightFields) >= 2 {
					replaceVer = rightFields[len(rightFields)-1]
				}
			}
			continue
		}
		if strings.HasPrefix(line, "require ") || inRequire {
			trimmed := strings.TrimSpace(strings.TrimPrefix(line, "require "))
			fields := strings.Fields(trimmed)
			if len(fields) >= 2 && fields[0] == trpcAgentGoModulePath {
				requireVer = fields[1]
			}
		}
	}
	return requireVer, replaceVer
}

func effectiveTrpcVersionFromGoMod(content string) string {
	reqVer, repVer := parseTrpcVersionFromGoMod(content)
	if repVer != "" {
		return repVer
	}
	return reqVer
}

func checkHostGoModAlignment(modules map[string]string) error {
	rootContent, ok := modules["go.mod"]
	if !ok {
		return fmt.Errorf("missing root go.mod")
	}
	rootVer := effectiveTrpcVersionFromGoMod(rootContent)
	if rootVer == "" {
		return fmt.Errorf("root go.mod carries no version for %s", trpcAgentGoModulePath)
	}
	for name, content := range modules {
		ver := effectiveTrpcVersionFromGoMod(content)
		if ver == "" {
			return fmt.Errorf("%s carries no version for %s", name, trpcAgentGoModulePath)
		}
		if ver != rootVer {
			return fmt.Errorf("%s effective %s version = %q, want root %q", name, trpcAgentGoModulePath, ver, rootVer)
		}
	}
	return nil
}

func readHostGoMods(t *testing.T) map[string]string {
	t.Helper()
	repo := repoRootFromAssemblyTest(t)
	paths := []string{
		"go.mod",
		filepath.Join("examples", "cli-host", "go.mod"),
		filepath.Join("examples", "wechat-bot", "go.mod"),
	}
	out := make(map[string]string, len(paths))
	for _, rel := range paths {
		raw, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		out[filepath.ToSlash(rel)] = string(raw)
	}
	return out
}

func TestAllHostGoModsAlignOnIdenticalTrpcForkVersion(t *testing.T) {
	if _, err := Boot(""); err == nil {
		t.Fatal("Boot on empty config path unexpectedly succeeded")
	}

	mods := readHostGoMods(t)
	rootVer := effectiveTrpcVersionFromGoMod(mods["go.mod"])
	if rootVer != "v1.11.2-tagent.3" {
		t.Fatalf("root go.mod effective trpc-agent-go version = %q, want v1.11.2-tagent.3", rootVer)
	}
	if err := checkHostGoModAlignment(mods); err != nil {
		t.Fatalf("host go.mod alignment failed: %v", err)
	}
}

func TestGoModAlignmentRejectsVersionDriftAcrossHostModules(t *testing.T) {
	drifted := map[string]string{
		"go.mod":                   "module root\nrequire trpc.group/trpc-go/trpc-agent-go v1.11.2\nreplace trpc.group/trpc-go/trpc-agent-go => github.com/SpellingDragon/trpc-agent-go v1.11.2-tagent.3\n",
		"examples/cli-host/go.mod": "module cli\nrequire trpc.group/trpc-go/trpc-agent-go v1.11.2\nreplace trpc.group/trpc-go/trpc-agent-go => github.com/SpellingDragon/trpc-agent-go v1.11.2-tagent.2\n",
	}
	if err := checkHostGoModAlignment(drifted); err == nil {
		t.Fatal("drift detector failed to reject v1.11.2-tagent.2 vs v1.11.2-tagent.3")
	}

	mods := readHostGoMods(t)
	if err := checkHostGoModAlignment(mods); err != nil {
		t.Fatalf("repository host go.mod files exhibit version drift: %v", err)
	}
}
