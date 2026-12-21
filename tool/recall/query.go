// The retrieval tool of the recall surface: one query runs through MemoryIndex
// inside the exact authorized durable scopes, and every candidate hit is
// verified and hydrated through search.HydrateAuthorizedHits before delivery.
package recall

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/memory/search"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// queryArgs is the declared argument shape of one retrieval call: the content
// to retrieve for, the type and time filters, and the page it asks for.
type queryArgs struct {
	// Text is the retrieval content of the query.
	Text string `json:"text"`
	// Types restricts the query to the given frozen event types.
	Types []string `json:"types"`
	// Since is the inclusive lower time bound in Unix milliseconds.
	Since int64 `json:"since"`
	// Until is the inclusive upper time bound in Unix milliseconds.
	Until int64 `json:"until"`
	// Limit caps how many references one page carries.
	Limit int `json:"limit"`
	// Cursor is the continuation token a previous page answered with.
	Cursor string `json:"cursor"`
}

// queryAnswer is the answer of one retrieval call: the hydrated page, the
// granted scope names, and how many candidate hits hydration dropped.
type queryAnswer struct {
	// Tool is the name of the tool that answered.
	Tool string `json:"tool"`
	// Partitions is the granted agent name set the query ran in.
	Partitions []string `json:"partitions"`
	// Since is the lower time bound the query ran under, in Unix milliseconds.
	Since int64 `json:"since,omitempty"`
	// Until is the upper time bound the query ran under, in Unix milliseconds.
	Until int64 `json:"until,omitempty"`
	// Count is how many items the page carries.
	Count int `json:"count"`
	// Items is the reference set of the page, best hit first.
	Items []eventItem `json:"items"`
	// Dropped is how many candidate hits failed authorization, integrity, or lookup checks.
	Dropped int `json:"dropped"`
	// NextCursor is the continuation token of the page after this one.
	NextCursor string `json:"next_cursor,omitempty"`
}

// queryTool is the model-facing retrieval tool.
type queryTool struct{ base }

// Declaration reports the retrieval tool's declaration.
func (t *queryTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{
		Name: QueryToolName,
		Description: "按语义检索已落地的记忆事件：手里只有模糊线索（“上次聊到部署那次”）时用它。" +
			"结果只含引用（事件键、类型、摘要、时间），原文用 recall_get 按事件键读取；" +
			"时间范围用 Unix 毫秒；可读范围由宿主授予，不由参数指定。",
		InputSchema: &trpctool.Schema{
			Type: "object",
			Properties: map[string]*trpctool.Schema{
				"text": {
					Type:        "string",
					Description: "要检索的线索或问题，不能为空",
				},
				"types": {
					Type:        "array",
					Items:       &trpctool.Schema{Type: "string"},
					Description: "只保留这些事件类型；省略表示不限类型",
				},
				"since": {
					Type:        "integer",
					Description: "时间下界（含），Unix 毫秒；省略表示不设下界",
				},
				"until": {
					Type:        "integer",
					Description: "时间上界（含），Unix 毫秒；省略表示不设上界",
				},
				"limit": {
					Type:        "integer",
					Description: "本页条数上限，缺省 20，最大 100",
				},
				"cursor": {
					Type:        "string",
					Description: "上一页返回的续页标记；首页省略",
				},
			},
			Required: []string{"text"},
		},
	}
}

// Call runs one retrieval over the exact authorized durable scopes through
// MemoryIndex and re-verifies every candidate hit through
// search.HydrateAuthorizedHits against FactReader. An empty authorized scope
// set returns zero hits without calling the index.
func (t *queryTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	if t.reads.Facts == nil || t.reads.Index == nil {
		return nil, unwired(QueryToolName)
	}
	var args queryArgs
	if err := json.Unmarshal(jsonArgs, &args); err != nil {
		return nil, fmt.Errorf("%s: malformed arguments: %w", QueryToolName, err)
	}
	query := t.query(args)
	if err := query.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", QueryToolName, err)
	}
	authorizedScopes, err := t.authorizedScopes(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", QueryToolName, err)
	}
	answer := queryAnswer{
		Tool:       QueryToolName,
		Partitions: t.names,
		Since:      args.Since,
		Until:      args.Until,
		Items:      []eventItem{},
	}
	if len(authorizedScopes) == 0 {
		return encode(QueryToolName, answer)
	}
	hits, nextCursor, err := t.reads.Index.Search(ctx, authorizedScopes, query)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", QueryToolName, err)
	}
	hydrated, dropped, err := search.HydrateAuthorizedHits(ctx, t.reads.Facts, authorizedScopes, hits)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", QueryToolName, err)
	}
	answer.Items = make([]eventItem, 0, len(hydrated))
	answer.Dropped = dropped
	answer.NextCursor = string(nextCursor)
	for _, hit := range hydrated {
		body, visible, err := decodeAuthorizedRecord(hit.Scope, hit.Record)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", QueryToolName, err)
		}
		if !visible {
			answer.Dropped++
			continue
		}
		answer.Items = append(answer.Items, itemOf(referenceOf(hit.Record.Header, body)))
	}
	answer.Count = len(answer.Items)
	return encode(QueryToolName, answer)
}

// query maps one call onto the search.Query executed over authorized scopes.
func (t *queryTool) query(args queryArgs) search.Query {
	query := search.Query{
		Text:     strings.TrimSpace(args.Text),
		Strategy: search.StrategyHybrid,
		Cursor:   search.Cursor(args.Cursor),
		Types:    args.Types,
		Limit:    clampPage(args.Limit),
	}
	if args.Since > 0 {
		query.Since = time.UnixMilli(args.Since)
	}
	if args.Until > 0 {
		query.Until = time.UnixMilli(args.Until)
	}
	return query
}
