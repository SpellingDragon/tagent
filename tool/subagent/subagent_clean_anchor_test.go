package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/tool/recall"
	"github.com/SpellingDragon/tagent/tool/spec"

	"trpc.group/trpc-go/trpc-agent-go/skill"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// c8ToolPackages are the seven tool adapters the anchor audits for reverse
// imports and retained capability.
var c8ToolPackages = []string{"exec", "file", "knowledge", "mcp", "recall", "spec", "subagent"}

// c8RepoRoot locates the repository root from the package test directory.
func c8RepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	return filepath.Dir(filepath.Dir(wd))
}

// c8ForbiddenImports parses every Go source under tool/ (production and test)
// and answers the paths importing features/* or assembly.
func c8ForbiddenImports(t *testing.T, root string) []string {
	t.Helper()
	base := filepath.Join(root, "tool")
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read tool directory: %v", err)
	}
	present := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			present[entry.Name()] = true
		}
	}
	for _, name := range c8ToolPackages {
		if !present[name] {
			t.Errorf("tool package %q is missing from tool/", name)
		}
	}
	fset := token.NewFileSet()
	var bad []string
	err = filepath.Walk(base, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		parsed, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", path, parseErr)
		}
		for _, imp := range parsed.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(impPath, "github.com/SpellingDragon/tagent/features/") ||
				impPath == "github.com/SpellingDragon/tagent/assembly" ||
				strings.HasPrefix(impPath, "github.com/SpellingDragon/tagent/assembly/") {
				rel, relErr := filepath.Rel(root, path)
				if relErr != nil {
					rel = path
				}
				bad = append(bad, fmt.Sprintf("%s imports %s", rel, impPath))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk tool sources: %v", err)
	}
	return bad
}

// c8SpecBackend is the plan backend the retained spec tool is driven over.
type c8SpecBackend struct {
	mu       sync.Mutex
	requests []spec.Request
}

// Run records one operation and answers a successful result.
func (b *c8SpecBackend) Run(_ context.Context, req spec.Request) (spec.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, req)
	return spec.Result{Op: req.Op, ExitCode: 0, Output: "listed", OK: true}, nil
}

// Name reports the backend name.
func (b *c8SpecBackend) Name() string { return "c8-plans" }

// WorkspaceRoot reports the backend workspace root.
func (b *c8SpecBackend) WorkspaceRoot() string { return "c8-plans-root" }

// c8CountingReader wraps the in-memory FactStore and counts the ReadSlice reads
// and Scan reads the recall surface pays.
type c8CountingReader struct {
	inner      durable.FactReader
	lister     ledger.ScopeLister
	mu         sync.Mutex
	readSlices int
	scans      int
	gets       int
}

// Get forwards one identity read and counts it.
func (r *c8CountingReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	r.mu.Lock()
	r.gets++
	r.mu.Unlock()
	return r.inner.Get(ctx, scope, id)
}

// ReadSlice forwards one byte-range read and counts it.
func (r *c8CountingReader) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	r.mu.Lock()
	r.readSlices++
	r.mu.Unlock()
	return r.inner.ReadSlice(ctx, scope, id, offset, limit)
}

// Scan forwards one scope scan and counts it.
func (r *c8CountingReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	r.mu.Lock()
	r.scans++
	r.mu.Unlock()
	return r.inner.Scan(ctx, query)
}

// ListScopes forwards the scope listing so partition authorization resolves.
func (r *c8CountingReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return r.lister.ListScopes(ctx)
}

// c8FaultReader answers a fixed archive failure for one key on the identity
// read.
type c8FaultReader struct {
	inner      durable.FactReader
	lister     ledger.ScopeLister
	failKey    event.EventID
	archiveErr error
}

// Get answers the injected failure for the named key and forwards the rest.
func (r *c8FaultReader) Get(ctx context.Context, scope durable.Scope, id event.EventID) (durable.FactRecord, bool, error) {
	if id == r.failKey {
		return durable.FactRecord{}, false, r.archiveErr
	}
	return r.inner.Get(ctx, scope, id)
}

// ReadSlice forwards one byte-range read to the inner reader.
func (r *c8FaultReader) ReadSlice(ctx context.Context, scope durable.Scope, id event.EventID, offset, limit int64) ([]byte, int64, bool, error) {
	return r.inner.ReadSlice(ctx, scope, id, offset, limit)
}

// Scan forwards one scope scan to the inner reader.
func (r *c8FaultReader) Scan(ctx context.Context, query durable.ScanQuery) ([]durable.FactRecord, error) {
	return r.inner.Scan(ctx, query)
}

// ListScopes forwards the scope listing.
func (r *c8FaultReader) ListScopes(ctx context.Context) ([]durable.Scope, error) {
	return r.lister.ListScopes(ctx)
}

// c8Embedder maps needle-bearing texts onto one axis and every other text onto
// the orthogonal axis.
type c8Embedder struct{}

// Embed returns the deterministic vector of text.
func (c8Embedder) Embed(_ context.Context, text string) ([]float32, error) {
	if strings.Contains(strings.ToLower(text), "needle") {
		return []float32{1, 0}, nil
	}
	return []float32{0, 1}, nil
}

// c8Trace answers fixed parent links.
type c8Trace struct {
	parents map[event.EventID]event.EventID
}

// GetParent returns the configured parent of key.
func (t c8Trace) GetParent(key event.EventID) (event.EventID, error) {
	return t.parents[key], nil
}

// c8EventRecord builds one single-layer fact record holding an encoded event
// body under a session scope.
func c8EventRecord(t *testing.T, scope durable.Scope, key event.EventID, typ string, at time.Time, summary, content string) durable.FactRecord {
	t.Helper()
	addr, complete := scope.Address()
	if !complete {
		t.Fatalf("c8EventRecord needs a session scope, got %s", scope)
	}
	evt := event.Event{
		Key:       key,
		Type:      typ,
		Timestamp: at,
		Meta:      map[string]string{event.MetaKeyEventSummary: summary},
		Message:   model.Message{Role: model.RoleAssistant, Content: content},
		Owner:     addr,
		Source:    addr,
		Target:    addr,
	}
	body, err := memory.BodyFromEvent(evt, "text/plain")
	if err != nil {
		t.Fatalf("derive event body of %s: %v", key, err)
	}
	encoded, err := body.Encode()
	if err != nil {
		t.Fatalf("encode event body of %s: %v", key, err)
	}
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        key,
			Scope:     scope,
			Timestamp: at,
			Type:      typ,
			Summary:   summary,
			BodyLen:   int64(len(encoded)),
		},
		Body: encoded,
	}
}

// c8ToolCall builds one native tool call of the scripted model.
func c8ToolCall(id, name, args string) model.ToolCall {
	return model.ToolCall{
		ID:       id,
		Type:     "function",
		Function: model.FunctionDefinitionParam{Name: name, Arguments: []byte(args)},
	}
}

// c8ScriptModel answers a scripted sequence of responses and records every
// request it receives.
type c8ScriptModel struct {
	name   string
	mu     sync.Mutex
	steps  []func(model.Request) model.Message
	sent   []model.Request
	called chan struct{}
}

// newC8ScriptModel returns the scripted model over the given steps.
func newC8ScriptModel(name string, steps ...func(model.Request) model.Message) *c8ScriptModel {
	return &c8ScriptModel{name: name, steps: steps, called: make(chan struct{}, 32)}
}

// GenerateContent records the request and streams the next scripted message.
func (m *c8ScriptModel) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.sent = append(m.sent, *req)
	step := func(model.Request) model.Message {
		return model.Message{Role: model.RoleAssistant, Content: "c8 default answer"}
	}
	if len(m.steps) > 0 {
		step = m.steps[0]
		m.steps = m.steps[1:]
	}
	m.mu.Unlock()
	select {
	case m.called <- struct{}{}:
	default:
	}
	msg := step(*req)
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Choices: []model.Choice{{Message: msg}}, Done: true}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *c8ScriptModel) Info() model.Info { return model.Info{Name: m.name} }

// requests reports the requests the model received, in call order.
func (m *c8ScriptModel) requests() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]model.Request(nil), m.sent...)
}

// c8StaticModel streams one fixed answer and records nothing.
type c8StaticModel struct {
	name   string
	answer string
}

// GenerateContent streams the fixed answer.
func (m *c8StaticModel) GenerateContent(context.Context, *model.Request) (<-chan *model.Response, error) {
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{Done: true, Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: m.answer}}}}
	close(ch)
	return ch, nil
}

// Info reports the model descriptor.
func (m *c8StaticModel) Info() model.Info { return model.Info{Name: m.name} }

// c8MessagesContain reports whether any message of one request carries marker.
func c8MessagesContain(msgs []model.Message, marker string) bool {
	for _, msg := range msgs {
		if strings.Contains(msg.Content, marker) {
			return true
		}
	}
	return false
}

// c8Chain is the in-memory fact chain and transcript face the resident loop
// commits through: facts are appended in commit order and read back by address.
type c8Chain struct {
	mu    sync.Mutex
	next  int
	facts []event.Event
}

// commit stores one fact, minting a key for a fact carrying none and keeping an
// idempotent repeat of an existing key as the fact already stored.
func (c *c8Chain) commit(evt event.Event) (event.EventID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if evt.Key != "" {
		for _, held := range c.facts {
			if held.Key == evt.Key {
				return evt.Key, nil
			}
		}
	} else {
		c.next++
		evt.Key = event.EventID(fmt.Sprintf("c8-fact-%d", c.next))
	}
	c.facts = append(c.facts, evt)
	return evt.Key, nil
}

// SessionHistory reports no separate transcript: the drive reads its material
// off the fact chain.
func (c *c8Chain) SessionHistory(event.Address) []model.Message { return nil }

// CommitHistory keeps no second transcript copy.
func (c *c8Chain) CommitHistory(event.Address, []model.Message) {}

// SessionFacts reports the facts of one address in commit order.
func (c *c8Chain) SessionFacts(addr event.Address) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]event.Event, 0, len(c.facts))
	for _, evt := range c.facts {
		if evt.Owner == addr {
			out = append(out, evt)
		}
	}
	return out
}

// governanceCount reports how many governance facts the chain holds.
func (c *c8Chain) governanceCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, evt := range c.facts {
		if evt.Type == event.TypeGovernance {
			count++
		}
	}
	return count
}

// c8RawTool is a raw native tool that counts its executions.
type c8RawTool struct {
	name   string
	answer string
	calls  atomic.Int64
}

// Declaration reports the tool declaration.
func (t *c8RawTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

// Call counts the execution and answers the fixed text.
func (t *c8RawTool) Call(context.Context, []byte) (any, error) {
	t.calls.Add(1)
	return t.answer, nil
}

// c8ToolSet is one MCP tool set that counts its closes.
type c8ToolSet struct {
	name   string
	tools  []trpctool.Tool
	closes *atomic.Int64
}

// Name reports the tool set name.
func (s *c8ToolSet) Name() string { return s.name }

// Tools reports the tools the set carries.
func (s *c8ToolSet) Tools(context.Context) []trpctool.Tool { return s.tools }

// Close counts one close and answers nil.
func (s *c8ToolSet) Close() error {
	if s.closes != nil {
		s.closes.Add(1)
	}
	return nil
}

// c8Skills is the skill repository the delegated skill load reads through and
// counts its Get calls per skill name.
type c8Skills struct {
	mu     sync.Mutex
	bodies map[string]string
	gets   map[string]int
}

// Summaries reports the held skills.
func (s *c8Skills) Summaries() []skill.Summary {
	out := make([]skill.Summary, 0, len(s.bodies))
	for name := range s.bodies {
		out = append(out, skill.Summary{Name: name, Description: "c8 skill " + name})
	}
	return out
}

// Get returns the named skill body and counts the read.
func (s *c8Skills) Get(name string) (*skill.Skill, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gets == nil {
		s.gets = map[string]int{}
	}
	s.gets[name]++
	body, held := s.bodies[name]
	if !held {
		return nil, fmt.Errorf("unknown skill %s", name)
	}
	return &skill.Skill{Summary: skill.Summary{Name: name, Description: "c8 skill " + name}, Body: body}, nil
}

// Path reports the skill directory path.
func (s *c8Skills) Path(name string) (string, error) { return "/c8/skills/" + name, nil }

// getCount reports how many times one skill was read.
func (s *c8Skills) getCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets[name]
}

// c8Delegation is the delegation stub the anchors drive: it admits fresh tasks,
// records every settlement, and hands each round to the resident loop when one
// is attached.
type c8Delegation struct {
	mu          sync.Mutex
	next        int
	resident    *agent.Loop
	admissions  []agent.Delegation
	terminals   []task.Status
	bodies      []string
	answers     []agent.DelegatedAnswer
	rounds      []agent.DelegatedInput
	settleErr   error
	delegateErr error
}

// Delegate admits one fresh task for the call.
func (d *c8Delegation) Delegate(_ context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.delegateErr != nil {
		return task.AdmissionReceipt{}, d.delegateErr
	}
	d.admissions = append(d.admissions, req)
	d.next++
	return task.AdmissionReceipt{
		CallID:   req.CallID,
		TaskID:   event.TaskID(fmt.Sprintf("c8-task-%d", d.next)),
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}, nil
}

// Complete records one terminal without a result body.
func (d *c8Delegation) Complete(_ context.Context, _ event.TaskID, status task.Status, _ event.EventID) (task.Notice, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.terminals = append(d.terminals, status)
	return task.Notice{}, d.settleErr
}

// CompleteWithResult records one terminal beside the body it produced.
func (d *c8Delegation) CompleteWithResult(_ context.Context, _ event.TaskID, status task.Status, _ event.EventID, text string) (task.Notice, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.terminals = append(d.terminals, status)
	d.bodies = append(d.bodies, text)
	return task.Notice{}, d.settleErr
}

// Submit serves one round on the resident loop when one is attached, or answers
// the fixed settled round otherwise.
func (d *c8Delegation) Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	d.mu.Lock()
	d.rounds = append(d.rounds, in)
	resident := d.resident
	d.mu.Unlock()
	var (
		answer agent.DelegatedAnswer
		err    error
	)
	if resident != nil {
		answer, err = resident.SubmitDelegated(ctx, in)
	} else {
		answer = agent.DelegatedAnswer{Body: "c8 round settled", Status: task.StatusSettled}
	}
	d.mu.Lock()
	d.answers = append(d.answers, answer)
	d.mu.Unlock()
	return answer, err
}

// SubmitBeside serves one round and reports its first commit to started.
func (d *c8Delegation) SubmitBeside(ctx context.Context, in agent.DelegatedInput, started func(error)) (agent.DelegatedAnswer, error) {
	d.mu.Lock()
	d.rounds = append(d.rounds, in)
	resident := d.resident
	d.mu.Unlock()
	if resident != nil {
		answer, err := resident.SubmitDelegatedBeside(ctx, in, started)
		d.mu.Lock()
		d.answers = append(d.answers, answer)
		d.mu.Unlock()
		return answer, err
	}
	if started != nil {
		started(nil)
	}
	answer := agent.DelegatedAnswer{Body: "c8 round settled", Status: task.StatusSettled}
	d.mu.Lock()
	d.answers = append(d.answers, answer)
	d.mu.Unlock()
	return answer, nil
}

// admissionCount reports how many tasks the stub admitted.
func (d *c8Delegation) admissionCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.admissions)
}

// terminalCount reports how many settlement writes the stub received.
func (d *c8Delegation) terminalCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.terminals)
}

// terminalAt reports the status of the n-th settlement write.
func (d *c8Delegation) terminalAt(n int) task.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n < 0 || n >= len(d.terminals) {
		return task.StatusUnknown
	}
	return d.terminals[n]
}

// bodyAt reports the result body of the n-th settlement write.
func (d *c8Delegation) bodyAt(n int) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n < 0 || n >= len(d.bodies) {
		return ""
	}
	return d.bodies[n]
}

// roundsCopy reports the rounds the stub received.
func (d *c8Delegation) roundsCopy() []agent.DelegatedInput {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]agent.DelegatedInput(nil), d.rounds...)
}

// setSettleErr fixes the error the next settlement writes answer.
func (d *c8Delegation) setSettleErr(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.settleErr = err
}

// c8FrameContext builds the call frame context of one delegating call.
func c8FrameContext(callID string) context.Context {
	return task.WithCallFrame(context.Background(), task.CallFrame{
		Identity: task.CallIdentity{
			InstanceID:   "c8-instance",
			InvocationID: "c8-invocation",
			DecisionID:   "c8-decision",
			CallID:       callID,
		},
		Address:   event.Address{AgentID: "agent-caller", SessionID: "session-caller"},
		Execution: "session-serialized",
	})
}

// c8Wait waits until cond reports true or the deadline fires.
func c8Wait(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestAllToolAdaptersCleanWithSubagentZeroRLImportAndSpecRetained keeps tool adapters free of features and assembly while spec stays callable.
func TestAllToolAdaptersCleanWithSubagentZeroRLImportAndSpecRetained(t *testing.T) {
	ctx := context.Background()
	root := c8RepoRoot(t)

	if bad := c8ForbiddenImports(t, root); len(bad) > 0 {
		t.Errorf("tool adapters import forbidden reverse edges: %v", bad)
	}

	specBackend := &c8SpecBackend{}
	specTool := spec.NewTool(specBackend)
	if specTool == nil || specTool.Declaration().Name != spec.ToolName {
		t.Errorf("spec tool declaration = %v, want name %q", specTool, spec.ToolName)
	} else if answered, err := specTool.Call(ctx, []byte(`{"op":"list"}`)); err != nil {
		t.Errorf("spec tool list call = %v", err)
	} else {
		result, ok := answered.(spec.Result)
		if !ok || !result.OK || result.Op != spec.OpList {
			t.Errorf("spec tool list call answered %#v, want a successful list result", answered)
		}
	}

	addr := event.Address{AgentID: "agent-a", SessionID: "session-anchor"}
	scope := durable.Session(addr)
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	store := ledger.NewMemoryFactStore()
	recordOne := c8EventRecord(t, scope, "e-1", event.TypeExternalInput, base, "needle alpha", "needle alpha body")
	recordTwo := c8EventRecord(t, scope, "e-2", event.TypeAgentOutput, base.Add(time.Second), "beta", "beta two body")
	if err := store.Append(ctx, recordOne, recordTwo); err != nil {
		t.Fatalf("append recall anchor records: %v", err)
	}
	reader := &c8CountingReader{inner: store, lister: store}
	embedder := c8Embedder{}
	reads := recall.Reads{
		Searcher: search.NewStoreSearcher(reader, embedder, nil),
		Embedder: embedder,
		Facts:    reader,
		Trace:    c8Trace{parents: map[event.EventID]event.EventID{"e-2": "e-1"}},
	}
	recallTools := map[string]trpctool.CallableTool{}
	for _, tool := range recall.New(reads, []string{"agent-a"}) {
		recallTools[tool.Declaration().Name] = tool
	}
	get := recallTools[recall.GetToolName]
	if get == nil {
		t.Errorf("recall surface carries no %s tool", recall.GetToolName)
	} else {
		var rebuilt strings.Builder
		offset := int64(0)
		for step := 0; step < 128; step++ {
			answered, err := get.Call(ctx, []byte(fmt.Sprintf(`{"key":"e-1","offset":%d,"max_bytes":11}`, offset)))
			if err != nil {
				t.Errorf("recall_get at offset %d: %v", offset, err)
				break
			}
			var page struct {
				Found  bool   `json:"found"`
				Reason string `json:"reason"`
				Body   string `json:"body"`
				Next   int64  `json:"next"`
				EOF    bool   `json:"eof"`
			}
			text, ok := answered.(string)
			if !ok || json.Unmarshal([]byte(text), &page) != nil {
				t.Errorf("recall_get answered %#v, want a JSON answer", answered)
				break
			}
			if !page.Found {
				t.Errorf("recall_get at offset %d answered found=false reason=%q", offset, page.Reason)
				break
			}
			rebuilt.WriteString(page.Body)
			if page.EOF {
				break
			}
			offset = page.Next
		}
		if rebuilt.String() != string(recordOne.Body) {
			t.Errorf("segmented recall_get rebuilt %d bytes, want stored body %d bytes", rebuilt.Len(), len(recordOne.Body))
		}
		if reader.readSlices == 0 {
			t.Errorf("segmented recall_get served no segment through FactStore.ReadSlice")
		}
		faulty := &c8FaultReader{inner: store, lister: store, failKey: "e-1", archiveErr: durable.ErrArchiveCorrupt}
		faultTools := map[string]trpctool.CallableTool{}
		for _, tool := range recall.New(recall.Reads{Facts: faulty}, []string{"agent-a"}) {
			faultTools[tool.Declaration().Name] = tool
		}
		if answered, err := faultTools[recall.GetToolName].Call(ctx, []byte(`{"key":"e-1"}`)); !errors.Is(err, durable.ErrArchiveCorrupt) {
			t.Errorf("recall_get under archive corruption answered (%v, %v), want the named %v", answered, err, durable.ErrArchiveCorrupt)
		}
	}
	if queryTool := recallTools[recall.QueryToolName]; queryTool != nil {
		answered, err := queryTool.Call(ctx, []byte(`{"text":"needle"}`))
		if err != nil {
			t.Errorf("recall_query: %v", err)
		} else if text, ok := answered.(string); !ok || !strings.Contains(text, `"e-1"`) {
			t.Errorf("recall_query answered %v, want the needle event e-1", answered)
		}
	}
	if recent := recallTools[recall.RecentToolName]; recent != nil {
		answered, err := recent.Call(ctx, []byte(`{"limit":10}`))
		if err != nil {
			t.Errorf("recall_recent: %v", err)
		} else {
			text, _ := answered.(string)
			if !strings.Contains(text, `"e-2"`) || !strings.Contains(text, `"e-1"`) {
				t.Errorf("recall_recent answered %q, want both stored events", text)
			}
		}
	}
	if traceTool := recallTools[recall.TraceToolName]; traceTool != nil {
		answered, err := traceTool.Call(ctx, []byte(`{"key":"e-2"}`))
		if err != nil {
			t.Errorf("recall_trace: %v", err)
		} else {
			text, _ := answered.(string)
			if !strings.Contains(text, `"complete":true`) || !strings.Contains(text, `"e-1"`) {
				t.Errorf("recall_trace answered %q, want the complete e-2 -> e-1 chain", text)
			}
		}
	}

	mcpBlocked := &c8RawTool{name: "mcp_blocked", answer: "blocked-mcp-should-not-run"}
	mcpEcho := &c8RawTool{name: "mcp_echo", answer: "echo-ok"}
	skills := &c8Skills{bodies: map[string]string{"c8-skill": "C8_SKILL_BODY_MARKER"}}
	var opened, closed atomic.Int64
	callHook := plugin.CallHook(func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		switch in.ToolName {
		case "mcp_blocked":
			return in, plugin.Deny("blocked mcp tool", "c8-governance"), nil
		case "skill_load":
			if strings.Contains(string(in.Arguments), "blocked-skill") {
				return in, plugin.Deny("blocked skill", "c8-governance"), nil
			}
		}
		return in, plugin.Allow(), nil
	})
	flow, err := plugin.NewFlow(plugin.Bundle{Name: "c8-governance", CallHooks: []plugin.CallHook{callHook}})
	if err != nil {
		t.Fatalf("compose the anchor governance flow: %v", err)
	}
	toolModel := newC8ScriptModel("model-tool",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "issuing tool calls", ToolCalls: []model.ToolCall{
				c8ToolCall("call-tool-echo", "mcp_echo", `{}`),
				c8ToolCall("call-tool-blocked", "mcp_blocked", `{}`),
			}}
		},
		func(req model.Request) model.Message {
			closingSeen := c8MessagesContain(req.Messages, "DEFAULT_WINDOW_CLOSING_MARKER")
			blockedSeen := c8MessagesContain(req.Messages, "blocked mcp tool")
			if !closingSeen || !blockedSeen {
				return model.Message{Role: model.RoleAssistant, Content: fmt.Sprintf("missing closing=%v blocked=%v", closingSeen, blockedSeen)}
			}
			return model.Message{Role: model.RoleAssistant, Content: "tool closing answer"}
		},
		func(req model.Request) model.Message {
			if !c8MessagesContain(req.Messages, "tool second round input") {
				return model.Message{Role: model.RoleAssistant, Content: "missing tool second input"}
			}
			return model.Message{Role: model.RoleAssistant, Content: "tool second answer"}
		},
	)
	targetModel := newC8ScriptModel("model-target",
		func(model.Request) model.Message {
			return model.Message{Role: model.RoleAssistant, Content: "issuing target tools", ToolCalls: []model.ToolCall{
				c8ToolCall("call-target-skill", "skill_load", `{"skill":"c8-skill"}`),
				c8ToolCall("call-target-blocked-skill", "skill_load", `{"skill":"blocked-skill"}`),
				c8ToolCall("call-target-blocked-mcp", "mcp_blocked", `{}`),
			}}
		},
		func(req model.Request) model.Message {
			closingSeen := c8MessagesContain(req.Messages, "DEFAULT_WINDOW_CLOSING_MARKER")
			loadedSeen := c8MessagesContain(req.Messages, "loaded: c8-skill")
			blockedSeen := c8MessagesContain(req.Messages, "blocked skill")
			if !closingSeen || !loadedSeen || !blockedSeen {
				return model.Message{Role: model.RoleAssistant, Content: fmt.Sprintf("target missing closing=%v loaded=%v blocked=%v", closingSeen, loadedSeen, blockedSeen)}
			}
			return model.Message{Role: model.RoleAssistant, Content: "target closing answer"}
		},
		func(req model.Request) model.Message {
			if !c8MessagesContain(req.Messages, "target second round input") {
				return model.Message{Role: model.RoleAssistant, Content: "missing target second input"}
			}
			return model.Message{Role: model.RoleAssistant, Content: "target second answer"}
		},
	)
	models := map[string]model.Model{"model-tool": toolModel, "model-target": targetModel}
	builder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			if resolved, held := models[name]; held {
				return resolved, nil
			}
			return nil, fmt.Errorf("unknown anchor model %q", name)
		},
		Skills: func(_ context.Context, _ []string) (skill.Repository, error) { return skills, nil },
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			if len(names) != 1 || names[0] != "mcp-c8" {
				return nil, fmt.Errorf("%w: mcp %v", ErrResolverMissing, names)
			}
			opened.Add(1)
			return []trpctool.ToolSet{&c8ToolSet{name: "mcp-c8", tools: []trpctool.Tool{mcpBlocked, mcpEcho}, closes: &closed}}, nil
		},
		Flow: flow,
	}
	chain := &c8Chain{}
	loop := agent.NewLoop(nil, state.NewOccupancy(), "c8-instance", nil)
	loop.SetHistory(chain)
	loop.SetFactCommit(chain.commit)
	loop.SetFinalRound(agent.FinalRoundPolicy{MaxRounds: 1, Timeout: 5 * time.Second, Prompt: "DEFAULT_WINDOW_CLOSING_MARKER"})
	loop.SetConsumers(agent.NewConsumers(loop, context.Background(), nil))
	t.Cleanup(loop.StopResidents)
	delegation := &c8Delegation{resident: loop}
	parent := &Assembly{Definition: Definition{Name: "c8-caller", Description: "caller", Model: "model-caller"}}

	tool, table, err := NewTool(ToolOptions{Parent: parent, Builder: builder, Delegation: delegation})
	if err != nil {
		t.Fatalf("construct the call_subagent tool: %v", err)
	}
	if table == nil || tool.Continuations() == nil {
		t.Fatalf("the call_subagent tool carries no continuation account")
	}
	toolArgs := `{"name":"c8-tool-sub","description":"tool sub","model":"model-tool","prompt":"tool instruction","mcp":["mcp-c8"],"input":"tool first round request"}`
	toolOut, err := tool.Call(c8FrameContext("call-c8-tool-1"), []byte(toolArgs))
	if err != nil {
		t.Fatalf("call the call_subagent tool: %v", err)
	}
	toolReceipt, ok := toolOut.(task.AdmissionReceipt)
	if !ok || !toolReceipt.Accepted || toolReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("call_subagent answered %#v, want a fresh admission receipt", toolOut)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 1 }, "the tool round settlement")
	if got := delegation.terminalAt(0); got != task.StatusSettled {
		t.Errorf("tool round terminal = %v, want settled", got)
	}
	if got := delegation.bodyAt(0); got != "tool closing answer" {
		t.Errorf("tool round body = %q, want the closing answer from the inherited default window budget", got)
	}
	if got := toolModel.requests(); len(got) < 2 {
		t.Errorf("tool model requests = %d, want the first round and the closing round", len(got))
	}
	if got := mcpEcho.calls.Load(); got != 1 {
		t.Errorf("allowed MCP tool calls = %d, want 1 through the isomorphic kernel dispatch", got)
	}
	if got := mcpBlocked.calls.Load(); got != 0 {
		t.Errorf("blocked MCP tool calls = %d, want 0 under the kernel PreHook governance", got)
	}
	if err := table.Reenter(ctx, toolReceipt.TaskID, "tool second round input"); err != nil {
		t.Fatalf("re-enter the tool task: %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 2 }, "the tool second round settlement")
	if got := delegation.bodyAt(1); got != "tool second answer" {
		t.Errorf("tool second round body = %q, want the re-entered round answer", got)
	}
	if got := delegation.admissionCount(); got != 1 {
		t.Errorf("delegations = %d, want the one task the re-entered round serves", got)
	}

	targetAssembly := &Assembly{
		Definition: Definition{
			Name:        "c8-target-sub",
			Description: "target sub",
			Model:       "model-target",
			Skills:      []string{"c8-skill"},
			MCP:         []string{"mcp-c8"},
		},
		Instruction: "target instruction",
	}
	target, err := NewTarget(TargetOptions{
		Name:        "c8_target_tool",
		Description: "delegates to the c8 target",
		Assembly:    targetAssembly,
		Builder:     builder,
		Delegation:  delegation,
	})
	if err != nil {
		t.Fatalf("construct the target tool: %v", err)
	}
	targetTable := target.Continuations()
	if targetTable == nil {
		t.Fatalf("the target tool carries no continuation account")
	}
	targetOut, err := target.Call(c8FrameContext("call-c8-target-1"), []byte(`{"input":"target first round request"}`))
	if err != nil {
		t.Fatalf("call the target tool: %v", err)
	}
	targetReceipt, ok := targetOut.(task.AdmissionReceipt)
	if !ok || !targetReceipt.Accepted || targetReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("target tool answered %#v, want a fresh admission receipt", targetOut)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 3 }, "the target round settlement")
	if got := delegation.bodyAt(2); got != "target closing answer" {
		t.Errorf("target round body = %q, want the closing answer from the inherited default window budget", got)
	}
	if got := skills.getCount("c8-skill"); got == 0 {
		t.Errorf("the allowed skill load read the skill %d times, want at least 1", got)
	}
	if got := skills.getCount("blocked-skill"); got != 0 {
		t.Errorf("the blocked skill load read the skill %d times, want 0 under kernel governance", got)
	}
	if err := targetTable.Reenter(ctx, targetReceipt.TaskID, "target second round input"); err != nil {
		t.Fatalf("re-enter the target task: %v", err)
	}
	c8Wait(t, func() bool { return delegation.terminalCount() >= 4 }, "the target second round settlement")
	if got := delegation.bodyAt(3); got != "target second answer" {
		t.Errorf("target second round body = %q, want the re-entered round answer", got)
	}
	if got := delegation.admissionCount(); got != 2 {
		t.Errorf("delegations = %d, want the one task per tool entry and none per re-entry", got)
	}
	if got := chain.governanceCount(); got < 2 {
		t.Errorf("governance facts = %d, want the blocked calls recorded by the kernel dispatch", got)
	}
	if opened.Load() == 0 || opened.Load() != closed.Load() {
		t.Errorf("MCP tool set handles opened=%d closed=%d, want every temporary connection closed", opened.Load(), closed.Load())
	}
}

// TestSubagentPropagatesMCPAndSettlementErrorsFailClosed propagates MCP and settlement errors fail-closed with no orphan state.
func TestSubagentPropagatesMCPAndSettlementErrorsFailClosed(t *testing.T) {
	ctx := context.Background()
	parent := &Assembly{Definition: Definition{Name: "c8-caller", Model: "model-caller"}}

	mcpFailure := errors.New("c8 injected mcp resolution failure")
	var failMCP atomic.Bool
	failMCP.Store(true)
	var retryCloses atomic.Int64
	retryBuilder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "c8 retry answer"}, nil
		},
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			if failMCP.Load() {
				return nil, mcpFailure
			}
			return []trpctool.ToolSet{&c8ToolSet{name: names[0], closes: &retryCloses}}, nil
		},
	}
	retryDelegation := &c8Delegation{}
	retryTool, retryTable, err := NewTool(ToolOptions{Parent: parent, Builder: retryBuilder, Delegation: retryDelegation})
	if err != nil {
		t.Fatalf("construct the retry call_subagent tool: %v", err)
	}
	retryArgs := []byte(`{"name":"c8-worker","description":"worker","model":"model-worker","prompt":"work","mcp":["mcp-c8"],"input":"start"}`)
	out, err := retryTool.Call(c8FrameContext("call-c8-mcp-fail"), retryArgs)
	if err != nil {
		t.Fatalf("call_subagent under MCP failure returned a protocol error: %v", err)
	}
	denial, ok := out.(string)
	if !ok || !strings.HasPrefix(denial, deniedMarker) || !strings.Contains(denial, mcpFailure.Error()) {
		t.Errorf("MCP resolution failure answered %#v, want a named denial carrying %q", out, mcpFailure)
	}
	if got := retryDelegation.admissionCount(); got != 0 {
		t.Errorf("delegations admitted under MCP failure = %d, want 0 orphan task", got)
	}
	if retryTable.Served("c8-task-1") {
		t.Errorf("MCP failure left an in-flight continuation entry for a task that was never admitted")
	}

	nilSetBuilder := retryBuilder
	nilSetBuilder.MCP = func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
		return []trpctool.ToolSet{nil}, nil
	}
	nilSetDelegation := &c8Delegation{}
	nilSetTool, _, err := NewTool(ToolOptions{Parent: parent, Builder: nilSetBuilder, Delegation: nilSetDelegation})
	if err != nil {
		t.Fatalf("construct the nil-set call_subagent tool: %v", err)
	}
	out, err = nilSetTool.Call(c8FrameContext("call-c8-mcp-nil"), retryArgs)
	if err != nil {
		t.Fatalf("call_subagent under a nil MCP tool set returned a protocol error: %v", err)
	}
	if text, ok := out.(string); !ok || !strings.Contains(text, ErrMCPUnresolved.Error()) {
		t.Errorf("nil MCP tool set answered %#v, want the named refusal %q", out, ErrMCPUnresolved)
	}
	if got := nilSetDelegation.admissionCount(); got != 0 {
		t.Errorf("delegations admitted under a nil MCP tool set = %d, want 0", got)
	}

	var partialCloses atomic.Int64
	skillsFailure := errors.New("c8 injected skills resolution failure")
	partialBuilder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "never"}, nil
		},
		MCP: func(_ context.Context, _ []string) ([]trpctool.ToolSet, error) {
			return []trpctool.ToolSet{&c8ToolSet{name: "mcp-partial", closes: &partialCloses}}, nil
		},
		Skills: func(_ context.Context, _ []string) (skill.Repository, error) { return nil, skillsFailure },
	}
	_, bindErr := partialBuilder.Bind(ctx, &Assembly{Definition: Definition{
		Name: "c8-partial", Model: "model-partial", Skills: []string{"c8-skill"}, MCP: []string{"mcp-partial"},
	}})
	if !errors.Is(bindErr, skillsFailure) {
		t.Errorf("Bind under a skills failure = %v, want the named %v", bindErr, skillsFailure)
	}
	if got := partialCloses.Load(); got != 1 {
		t.Errorf("the MCP tool set opened before a refused Bind closed %d times, want 1", got)
	}

	settleFailure := errors.New("c8 injected settlement write failure")
	var settleOpens, settleCloses atomic.Int64
	settleBuilder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "c8 settled answer"}, nil
		},
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			settleOpens.Add(1)
			return []trpctool.ToolSet{&c8ToolSet{name: names[0], closes: &settleCloses}}, nil
		},
	}
	failingDelegation := &c8Delegation{settleErr: settleFailure}
	faces := delegationFaces{delegation: failingDelegation, continuations: newContinuations()}
	settleAssembly := &Assembly{
		Definition:  Definition{Name: "c8-settle-sub", Model: "model-sub", MCP: []string{"mcp-c8"}},
		Instruction: "settle instruction",
	}
	bound, err := settleBuilder.Bind(ctx, settleAssembly)
	if err != nil {
		t.Fatalf("bind the settlement anchor assembly: %v", err)
	}
	settleSite := event.Address{AgentID: "c8-settle-sub", SessionID: DelegatedSiteSession("session-caller", "call-c8-settle")}
	serveErr := faces.serve(ctx, settleBuilder, "task-c8-settle-fail", settleAssembly, settleSite, &bound, "settle input", nil)
	if !errors.Is(serveErr, settleFailure) {
		t.Errorf("serve under settlement failure = %v, want the named %v", serveErr, settleFailure)
	}
	if !strings.Contains(fmt.Sprint(serveErr), "task-c8-settle-fail") {
		t.Errorf("serve under settlement failure = %v, want the failed task named", serveErr)
	}
	if faces.continuations.Served("task-c8-settle-fail") {
		t.Errorf("settlement failure left an in-flight continuation entry for the failed task")
	}
	if settleOpens.Load() == 0 || settleOpens.Load() != settleCloses.Load() {
		t.Errorf("settlement failure left ToolResources handles open: opened=%d closed=%d", settleOpens.Load(), settleCloses.Load())
	}

	// 3) A continuation round whose settlement write fails reports the named
	// error to the caller, gives the in-flight slot back, keeps the input owed
	// and succeeds on retry through the same kernel.
	var contOpens, contCloses atomic.Int64
	contBuilder := Builder{
		Model: func(_ context.Context, name string) (model.Model, error) {
			return &c8StaticModel{name: name, answer: "c8 continuation answer"}, nil
		},
		MCP: func(_ context.Context, names []string) ([]trpctool.ToolSet, error) {
			contOpens.Add(1)
			return []trpctool.ToolSet{&c8ToolSet{name: names[0], closes: &contCloses}}, nil
		},
	}
	contDelegation := &c8Delegation{}
	contTool, contTable, err := NewTool(ToolOptions{Parent: parent, Builder: contBuilder, Delegation: contDelegation})
	if err != nil {
		t.Fatalf("construct the continuation call_subagent tool: %v", err)
	}
	contArgs := []byte(`{"name":"c8-cont","description":"cont","model":"model-cont","prompt":"cont prompt","mcp":["mcp-c8"],"input":"first round"}`)
	contOut, err := contTool.Call(c8FrameContext("call-c8-cont"), contArgs)
	if err != nil {
		t.Fatalf("call the continuation tool: %v", err)
	}
	contReceipt, ok := contOut.(task.AdmissionReceipt)
	if !ok || !contReceipt.Accepted {
		t.Fatalf("continuation tool answered %#v, want an admission receipt", contOut)
	}
	c8Wait(t, func() bool { return contDelegation.terminalCount() >= 1 }, "the first continuation round settlement")
	contDelegation.setSettleErr(settleFailure)
	if err := contTable.Claim(contReceipt.TaskID); err != nil {
		t.Fatalf("claim the continuation round: %v", err)
	}
	ended := make(chan error, 1)
	if err := contTable.Serve(ctx, contReceipt.TaskID, "second round input", func(err error) { ended <- err }); err != nil {
		t.Fatalf("serve the failing continuation round: %v", err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, settleFailure) {
			t.Errorf("continuation settlement failure = %v, want the named %v", err, settleFailure)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("the continuation round never reported its failed settlement")
	}
	if err := contTable.Claim(contReceipt.TaskID); err != nil {
		t.Errorf("the continuation slot was not given back after the failed settlement: %v", err)
	} else {
		contTable.Abandon(contReceipt.TaskID)
	}
	contDelegation.setSettleErr(nil)
	if err := contTable.Reenter(ctx, contReceipt.TaskID, "third round input"); err != nil {
		t.Fatalf("re-enter after the settlement failure was fixed: %v", err)
	}
	c8Wait(t, func() bool { return contDelegation.terminalCount() >= 3 }, "the retried continuation round settlement")
	rounds := contDelegation.roundsCopy()
	if len(rounds) < 3 {
		t.Fatalf("continuation rounds served = %d, want the first round, the failed round and the retried round", len(rounds))
	}
	lastRequest := rounds[len(rounds)-1].Request
	if !strings.Contains(lastRequest, "second round input") || !strings.Contains(lastRequest, "third round input") {
		t.Errorf("the retried round request = %q, want the owed input ahead of the handed input", lastRequest)
	}
	if contOpens.Load() == 0 || contOpens.Load() != contCloses.Load() {
		t.Errorf("continuation rounds left ToolResources handles open: opened=%d closed=%d", contOpens.Load(), contCloses.Load())
	}

	failMCP.Store(false)
	retryOut, err := retryTool.Call(c8FrameContext("call-c8-mcp-retry"), retryArgs)
	if err != nil {
		t.Fatalf("retry call_subagent after fixing MCP: %v", err)
	}
	retryReceipt, ok := retryOut.(task.AdmissionReceipt)
	if !ok || !retryReceipt.Accepted || retryReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("retried call_subagent answered %#v, want a fresh admission receipt", retryOut)
	}
	c8Wait(t, func() bool { return retryDelegation.terminalCount() >= 1 }, "the retried tool settlement")
	if got := retryDelegation.terminalAt(0); got != task.StatusSettled {
		t.Errorf("retried tool terminal = %v, want settled", got)
	}
	if got := retryDelegation.admissionCount(); got != 1 {
		t.Errorf("delegations after MCP fix = %d, want the one admitted task", got)
	}
	if retryCloses.Load() != 1 {
		t.Errorf("retried round closed its MCP tool set %d times, want 1", retryCloses.Load())
	}
	retryTarget, err := NewTarget(TargetOptions{
		Name:        "c8_retry_target",
		Description: "retries the target delegation",
		Assembly: &Assembly{
			Definition:  Definition{Name: "c8-target-retry", Model: "model-target-retry", MCP: []string{"mcp-c8"}},
			Instruction: "retry instruction",
		},
		Builder:    retryBuilder,
		Delegation: retryDelegation,
	})
	if err != nil {
		t.Fatalf("construct the retry target tool: %v", err)
	}
	targetOut, err := retryTarget.Call(c8FrameContext("call-c8-target-retry"), []byte(`{"input":"target retry input"}`))
	if err != nil {
		t.Fatalf("retry target call: %v", err)
	}
	targetReceipt, ok := targetOut.(task.AdmissionReceipt)
	if !ok || !targetReceipt.Accepted || targetReceipt.Kind != task.AdmissionFresh {
		t.Fatalf("retried target answered %#v, want a fresh admission receipt", targetOut)
	}
	c8Wait(t, func() bool { return retryDelegation.terminalCount() >= 2 }, "the retried target settlement")
	if got := retryDelegation.terminalAt(1); got != task.StatusSettled {
		t.Errorf("retried target terminal = %v, want settled", got)
	}
	if got := retryDelegation.admissionCount(); got != 2 {
		t.Errorf("delegations after target retry = %d, want the tool and the target admissions", got)
	}
	if retryCloses.Load() != 2 {
		t.Errorf("retried target closed its MCP tool set %d times, want 2 total", retryCloses.Load())
	}
}
