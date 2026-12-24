// Package recall is the model-facing recall surface of the memory axis: three
// tools for semantic retrieval, exact event reads, and recent event paging over
// the durable fact ledger.
//
// The tools consume the read faces one runtime wires; they own no store and
// keep no copy of an event. A face a deployment leaves unwired refuses the tool
// that needs it by name, so a call never answers an empty set in place of a
// capability the deployment does not carry.
package recall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/search"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// QueryToolName, GetToolName and RecentToolName are the frozen tool names
// shared by prompts and declarations.
const (
	// QueryToolName is the name of the semantic retrieval tool.
	QueryToolName = "recall_query"
	// GetToolName is the name of the exact read tool.
	GetToolName = "recall_get"
	// RecentToolName is the name of the recent page tool.
	RecentToolName = "recall_recent"
)

// maxPage is the page bound retrieval and recent paging clamp to, so one call
// never turns into an unbounded walk of the store.
const maxPage = 100

// defaultReadBytes and maxReadBytes bound the bytes one exact read returns.
const (
	defaultReadBytes int64 = 8 << 10
	maxReadBytes     int64 = 32 << 10
)

// ErrRecallUnwired reports a tool whose read face the deployment did not wire:
// the call is refused by name rather than answered as an empty result, so the
// caller can tell "nothing matched" apart from "nothing could be read".
var ErrRecallUnwired = errors.New("recall: the deployment wires no read face for this tool")

// ErrRecallKey reports a call that names no event key: neither a ticket nor a
// key could be read out of the argument, so no event is addressed.
var ErrRecallKey = errors.New("recall: the call names no event key")

// reasonMissing and reasonOutOfScope name why an answer serves no text for a
// key: no visible event with that key exists in the authorized scopes, or the
// caller holds an empty granted scope allowlist.
const (
	reasonMissing    = "missing"
	reasonOutOfScope = "out_of_scope"
)

// FactReader is the read-only durable fact contract consumed by recall tools.
// durable.FactStore satisfies this interface directly.
type FactReader interface {
	Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error)
	Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error)
	ListScopes(ctx context.Context) ([]durable.Scope, error)
}

var _ FactReader = durable.FactStore(nil)

// Reads is the read face the three recall tools consume.
//   - Index is the derived retrieval port answering candidate reference hits bounded to authorized scopes.
//   - Facts enumerates durable scopes, reads authoritative records, and scans recent events.
type Reads struct {
	// Index answers candidate reference hits over authorized durable scopes.
	Index search.MemoryIndex
	// Facts backs scope enumeration, authoritative point reads, and recent scans.
	Facts FactReader
}

// base holds the wired read faces and the exact agent allowlist fixed at
// construction, so no tool argument can widen what these tools may read.
type base struct {
	reads   Reads
	names   []string
	granted map[string]struct{}
}

// newBase captures the granted agent allowlist in declaration order without
// duplicates or blank entries.
func newBase(reads Reads, granted []string) base {
	names := make([]string, 0, len(granted))
	allow := make(map[string]struct{}, len(granted))
	for _, raw := range granted {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, dup := allow[name]; dup {
			continue
		}
		allow[name] = struct{}{}
		names = append(names, name)
	}
	return base{reads: reads, names: names, granted: allow}
}

// admitsScope reports whether a durable session scope belongs to an exact
// granted AgentID. Framework scopes, zero scopes, and an empty allowlist are
// never admitted.
func (b base) admitsScope(scope durable.Scope) bool {
	addr, session := scope.Address()
	if !session {
		return false
	}
	_, allowed := b.granted[string(addr.AgentID)]
	return allowed
}

// New returns the three recall tools over one read face in a fixed order:
// recall_query, recall_get, recall_recent. The granted list names the exact
// AgentID values this caller may read; an empty list grants zero scopes.
func New(reads Reads, granted []string) []trpctool.CallableTool {
	b := newBase(reads, granted)
	return []trpctool.CallableTool{
		&queryTool{base: b},
		&getTool{base: b},
		&recentTool{base: b},
	}
}

// eventItem is one event reference rendered in a recall answer.
type eventItem struct {
	// Key is the canonical identity of the event.
	Key event.EventID `json:"key"`
	// Type is the frozen event type of the event.
	Type string `json:"type"`
	// Summary is the stored summary of the event.
	Summary string `json:"summary"`
	// Time is the event time in Unix milliseconds.
	Time int64 `json:"time"`
}

// itemOf renders one event reference as the item an answer carries.
func itemOf(ref memory.EventReference) eventItem {
	return eventItem{
		Key:     ref.Key,
		Type:    ref.Type,
		Summary: ref.Summary,
		Time:    ref.Timestamp,
	}
}

// unwired refuses one tool whose read face the deployment left unwired.
func unwired(tool string) error {
	return fmt.Errorf("%s: %w", tool, ErrRecallUnwired)
}

// decodeArgs rejects unknown JSON fields and trailing tokens.
func decodeArgs[T any](jsonArgs []byte) (T, error) {
	var args T
	dec := json.NewDecoder(bytes.NewReader(jsonArgs))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return args, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return args, fmt.Errorf("unexpected trailing JSON value")
		}
		return args, err
	}
	return args, nil
}

// encode renders one answer as the JSON text a tool call returns.
func encode(tool string, answer any) (any, error) {
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, fmt.Errorf("%s: encode the answer: %w", tool, err)
	}
	return string(body), nil
}

// clampPage resolves the page bound one call runs under: the default when it
// names none, and the ceiling when it names more than one page may carry.
func clampPage(limit int) int {
	switch {
	case limit <= 0:
		return search.DefaultLimit
	case limit > maxPage:
		return maxPage
	default:
		return limit
	}
}
