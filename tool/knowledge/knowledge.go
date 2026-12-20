// Package knowledge is the model-facing skill tool surface of a knowledge
// agent: skill search over the deployment's skill repository and skill load
// that puts one skill's body in context. The two tools own no repository of
// their own: the skill face is the tRPC skill repository, so this package only
// adapts it onto the declaration the model reads.
package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
	toolskill "trpc.group/trpc-go/trpc-agent-go/tool/skill"
)

// SkillSearchToolName and SkillLoadToolName are the tool names the knowledge
// prompt and the declaration share.
const (
	// SkillSearchToolName is the name of the skill search tool.
	SkillSearchToolName = "skill_search"
	// SkillLoadToolName is the name of the skill load tool.
	SkillLoadToolName = "skill_load"
)

// defaultSearchLimit and maxSearchLimit bound how many skills one search
// answers with: a search is a shortlist, not the repository.
const (
	defaultSearchLimit = 10
	maxSearchLimit     = 50
)

// ErrSkillsMissing reports a surface assembled beside no skill repository: the
// search and the load refuse by name instead of answering an empty list.
var ErrSkillsMissing = errors.New("knowledge: the deployment wires no skill repository")

// LoadedSkill is one skill body a load tool fixed at a request boundary: the
// name the load answered beside the body fixed with it.
type LoadedSkill struct {
	// Name is the skill name the load was asked for.
	Name string
	// Body is the body the load fixed at that boundary.
	Body string
}

// LoadSink receives every skill body a load tool loads: the name the call
// answered beside the body fixed with it, in load order. A surface assembled
// beside no sink loads without publishing its bodies, so the request boundary
// has nothing to inject.
type LoadSink func(name, body string)

// Options configures the skill surface: the skill repository the deployment
// holds and the sink the load tool publishes loaded bodies to.
type Options struct {
	// Skills is the deployment's skill repository; when nil, New returns an
	// empty slice and no error.
	Skills skill.Repository
	// Sink receives the body of every skill the load tool loads. The host
	// mounts the request-side ledger here; nil publishes no body, so a load
	// answers its name-level receipt exactly as before.
	Sink LoadSink
}

// New returns the knowledge skill tools in order: skill_search, skill_load.
// When opts.Skills is nil, it returns an empty slice with a nil error.
func New(ctx context.Context, opts Options) ([]trpctool.CallableTool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Skills == nil {
		return []trpctool.CallableTool{}, nil
	}
	return []trpctool.CallableTool{
		&skillSearchTool{skills: opts.Skills},
		&skillLoadTool{
			inner:  toolskill.NewLoadTool(opts.Skills),
			skills: opts.Skills,
			sink:   opts.Sink,
		},
	}, nil
}

// skillLoadTool is the load face of one skill repository: the framework load
// tool beside the body read that publishes what the load fixed. The framework
// tool keeps its declaration and its "loaded: <name>" answer; this wrapper adds
// only the body the request boundary injects into the next request.
type skillLoadTool struct {
	inner  *toolskill.LoadTool
	skills skill.Repository
	sink   LoadSink
}

// The load tool satisfies the native callable tool port.
var _ trpctool.CallableTool = (*skillLoadTool)(nil)

// Declaration reports the framework load declaration unchanged.
func (t *skillLoadTool) Declaration() *trpctool.Declaration {
	return t.inner.Declaration()
}

// Call answers the load the framework tool answers and publishes the body it
// fixed. The answer text stays exactly the framework "loaded: <name>" answer:
// the body travels through the sink the request boundary reads rather than
// through the result. A name the repository does not hold is refused by the
// framework tool's own words, and no body is published.
func (t *skillLoadTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	var in struct {
		Skill string `json:"skill"`
	}
	if err := json.Unmarshal(jsonArgs, &in); err != nil || in.Skill == "" {
		return t.inner.Call(ctx, jsonArgs)
	}
	got, err := skill.GetForContext(ctx, t.skills, in.Skill)
	if err != nil {
		return t.inner.Call(ctx, jsonArgs)
	}
	answer, err := t.inner.Call(ctx, jsonArgs)
	if err != nil {
		return answer, err
	}
	if t.sink != nil {
		t.sink(in.Skill, got.Body)
	}
	return answer, nil
}

// searchArgs is the declared argument shape of one skill search.
type searchArgs struct {
	// Query is the text one search matches against the skill names and
	// descriptions; an empty query lists the shortlist as it stands.
	Query string `json:"query"`
	// Limit bounds how many skills the answer carries.
	Limit int `json:"limit"`
}

// searchHit is one skill a search answered with.
type searchHit struct {
	// Name is the skill name the load tool takes.
	Name string `json:"name"`
	// Description is the skill description the repository holds.
	Description string `json:"description"`
}

// searchAnswer is the answer of one skill search.
type searchAnswer struct {
	// Tool is the name of the tool that answered.
	Tool string `json:"tool"`
	// Count is how many skills the answer carries.
	Count int `json:"count"`
	// Skills is the shortlist, best match first.
	Skills []searchHit `json:"skills"`
}

// skillSearchTool is the model-facing skill search: it reads the repository the
// deployment already holds and answers the summaries that match, so no second
// index of the skills exists beside that repository.
type skillSearchTool struct {
	skills skill.Repository
}

// The search tool satisfies the native callable tool port.
var _ trpctool.CallableTool = (*skillSearchTool)(nil)

// ErrSearchArguments reports a search argument object that does not decode.
var ErrSearchArguments = errors.New("knowledge: the search arguments do not decode")

// Declaration reports the skill search declaration.
func (t *skillSearchTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{
		Name: SkillSearchToolName,
		Description: "从本部署的技能仓库里按名字与描述检索技能：要判断某个任务有没有现成技能可用时先用它。" +
			"结果是一张短名单（名字＋描述），名字可以直接交给 " + SkillLoadToolName + " 载入正文；不返回技能正文。",
		InputSchema: &trpctool.Schema{
			Type: "object",
			Properties: map[string]*trpctool.Schema{
				"query": {
					Type:        "string",
					Description: "检索词，按名字与描述做不区分大小写的包含匹配；留空则按仓库顺序列出短名单",
				},
				"limit": {
					Type:        "integer",
					Description: "最多返回几条，缺省 10，最大 50",
				},
			},
		},
	}
}

// Call answers one skill search over the repository summaries. The matching is
// a rule and not a retrieval: every summary the terms appear in is answered, in
// repository order, cut to the page the call names.
func (t *skillSearchTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var args searchArgs
	if len(jsonArgs) > 0 {
		if err := json.Unmarshal(jsonArgs, &args); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSearchArguments, err)
		}
	}
	if t.skills == nil {
		return nil, fmt.Errorf("%s: %w", SkillSearchToolName, ErrSkillsMissing)
	}
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(args.Query)))
	limit := clampLimit(args.Limit)
	answer := searchAnswer{Tool: SkillSearchToolName, Skills: make([]searchHit, 0, limit)}
	for _, summary := range t.skills.Summaries() {
		if !matches(summary, terms) {
			continue
		}
		answer.Skills = append(answer.Skills, searchHit{Name: summary.Name, Description: summary.Description})
		if len(answer.Skills) >= limit {
			break
		}
	}
	answer.Count = len(answer.Skills)
	encoded, err := json.Marshal(answer)
	if err != nil {
		return nil, fmt.Errorf("%s: encode the answer: %w", SkillSearchToolName, err)
	}
	return string(encoded), nil
}

// matches reports whether every term of one search appears in the name or the
// description of one summary. A search that names no term matches every skill,
// so an empty query lists the shortlist as it stands.
func matches(summary skill.Summary, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	haystack := strings.ToLower(summary.Name + " " + summary.Description)
	for _, term := range terms {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	return true
}

// clampLimit resolves the page bound one search runs under: the default when it
// names none, the ceiling when it names more than one page may carry.
func clampLimit(limit int) int {
	switch {
	case limit <= 0:
		return defaultSearchLimit
	case limit > maxSearchLimit:
		return maxSearchLimit
	default:
		return limit
	}
}
