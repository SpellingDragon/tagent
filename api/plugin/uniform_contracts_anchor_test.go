// Package plugin_test exercises the uniform core contracts from outside the
// plugin package.
package plugin_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// packageDecls holds the package level declarations one directory states in its
// production Go files: the exported type specs, functions, package values and
// the methods declared on each receiver.
type packageDecls struct {
	types   map[string]*ast.TypeSpec
	funcs   map[string]bool
	values  map[string]bool
	methods map[string]map[string]bool
}

// parsePackage reads every non-test Go file of dir and collects its
// declarations.
func parsePackage(t *testing.T, dir string) packageDecls {
	t.Helper()
	out := packageDecls{
		types:   map[string]*ast.TypeSpec{},
		funcs:   map[string]bool{},
		values:  map[string]bool{},
		methods: map[string]map[string]bool{},
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						out.types[s.Name.Name] = s
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if id.IsExported() {
								out.values[id.Name] = true
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil {
					if d.Name.IsExported() {
						out.funcs[d.Name.Name] = true
					}
					continue
				}
				recv := receiverName(d.Recv)
				if out.methods[recv] == nil {
					out.methods[recv] = map[string]bool{}
				}
				if d.Name.IsExported() {
					out.methods[recv][d.Name.Name] = true
				}
			}
		}
	}
	return out
}

// receiverName answers the bare receiver type name of one method declaration.
func receiverName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	expr := recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if index, ok := expr.(*ast.IndexExpr); ok {
		expr = index.X
	}
	if index, ok := expr.(*ast.IndexListExpr); ok {
		expr = index.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// interfaceMethods answers the method names one interface type states in its
// own declaration.
func interfaceMethods(spec *ast.TypeSpec) []string {
	iface, ok := spec.Type.(*ast.InterfaceType)
	if !ok || iface.Methods == nil {
		return nil
	}
	var names []string
	for _, field := range iface.Methods.List {
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	sort.Strings(names)
	return names
}

// anchorConsumer is one stateful consumer used to prove the consumer protocol
// signatures and ordering.
type anchorConsumer struct {
	name     string
	applied  []plugin.CommittedFact
	restored [][]byte
}

func (c *anchorConsumer) Name() string { return c.name }

func (c *anchorConsumer) Apply(_ context.Context, _ event.Address, record plugin.CommittedFact) error {
	c.applied = append(c.applied, record)
	return nil
}

func (c *anchorConsumer) Snapshot(_ context.Context, _ event.Address) ([]byte, error) {
	return []byte{}, nil
}

func (c *anchorConsumer) Restore(_ context.Context, _ event.Address, data []byte) error {
	c.restored = append(c.restored, append([]byte(nil), data...))
	return nil
}

// anchorTool is one tool a bundle carries to prove the bundle tool surface.
type anchorTool struct {
	name string
}

func (t anchorTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

// anchorPluginDoc is the caller schema DecodeStrict reads the plugin mount list
// into.
type anchorPluginDoc struct {
	Plugins []config.PluginMount `yaml:"plugins"`
}

var errAnchorParams = errors.New("anchor: invalid module params")

// anchorGovernanceParams reads the risk_rules parameter a governance-like
// module decodes from its with mapping.
func anchorGovernanceParams(params map[string]any) (map[string]string, error) {
	raw, ok := params["risk_rules"]
	if !ok {
		return nil, fmt.Errorf("%w: risk_rules is missing", errAnchorParams)
	}
	rules, ok := raw.([]any)
	if !ok || len(rules) == 0 {
		return nil, fmt.Errorf("%w: risk_rules must be a non-empty list", errAnchorParams)
	}
	out := map[string]string{}
	for _, item := range rules {
		rule, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: risk rule entry must be a mapping", errAnchorParams)
		}
		tool, _ := rule["tool"].(string)
		level, _ := rule["level"].(string)
		if tool == "" || level == "" {
			return nil, fmt.Errorf("%w: risk rule names tool %q and level %q", errAnchorParams, tool, level)
		}
		out[tool] = level
	}
	return out, nil
}

// mountSpecs maps the decoded plugin mount declarations onto the pure mount
// values the registry consumes.
func mountSpecs(mounts []config.PluginMount) []plugin.MountSpec {
	out := make([]plugin.MountSpec, 0, len(mounts))
	for _, mount := range mounts {
		out = append(out, plugin.MountSpec{Name: mount.Name, Disabled: mount.Disabled, With: mount.With})
	}
	return out
}

// TestUniformCoreContractsComposeHooksAndParameterizedModules proves the uniform core contracts compose.
func TestUniformCoreContractsComposeHooksAndParameterizedModules(t *testing.T) {
	ctx := context.Background()

	storeType := reflect.TypeOf((*durable.FactStore)(nil)).Elem()
	if storeType.Kind() != reflect.Interface {
		t.Fatalf("durable.FactStore kind = %v, want interface", storeType.Kind())
	}
	if storeType.NumMethod() != 7 {
		t.Fatalf("durable.FactStore methods = %d, want the seven storage roles", storeType.NumMethod())
	}
	var methodNames []string
	for i := 0; i < storeType.NumMethod(); i++ {
		methodNames = append(methodNames, storeType.Method(i).Name)
	}
	sort.Strings(methodNames)
	wantMethods := []string{"AppendCommitted", "Close", "Get", "ListScopes", "LoadCheckpoint", "SaveCheckpoint", "Scan"}
	if strings.Join(methodNames, ",") != strings.Join(wantMethods, ",") {
		t.Fatalf("durable.FactStore methods = %v, want %v", methodNames, wantMethods)
	}
	for _, removed := range []string{"RotateToHistory", "ReadSlice"} {
		if _, found := storeType.MethodByName(removed); found {
			t.Fatalf("durable.FactStore still declares retired method %s", removed)
		}
	}
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	errType := reflect.TypeOf((*error)(nil)).Elem()
	bytesType := reflect.TypeOf([]byte(nil))
	scopeType := reflect.TypeOf(durable.Scope{})
	eventIDType := reflect.TypeOf(event.EventID(""))
	recordType := reflect.TypeOf(durable.FactRecord{})
	scanQueryType := reflect.TypeOf(durable.ScanQuery{})
	committedType := reflect.TypeOf(durable.CommittedFact{})
	checkpointType := reflect.TypeOf(durable.CheckpointSnapshot{})
	appendMethod, _ := storeType.MethodByName("AppendCommitted")
	if appendMethod.Type.NumIn() != 3 || !appendMethod.Type.IsVariadic() || appendMethod.Type.In(0) != ctxType || appendMethod.Type.In(1) != scopeType || appendMethod.Type.In(2) != reflect.TypeOf([]durable.FactRecord(nil)) || appendMethod.Type.NumOut() != 2 || appendMethod.Type.Out(0) != reflect.TypeOf([]durable.CommittedFact(nil)) || appendMethod.Type.Out(1) != errType {
		t.Fatalf("durable.FactStore.AppendCommitted signature = %v, want func(context.Context, durable.Scope, ...durable.FactRecord) ([]durable.CommittedFact, error)", appendMethod.Type)
	}
	getMethod, _ := storeType.MethodByName("Get")
	if getMethod.Type.NumIn() != 3 || getMethod.Type.In(0) != ctxType || getMethod.Type.In(1) != scopeType || getMethod.Type.In(2) != eventIDType || getMethod.Type.NumOut() != 3 || getMethod.Type.Out(0) != recordType || getMethod.Type.Out(1).Kind() != reflect.Bool || getMethod.Type.Out(2) != errType {
		t.Fatalf("durable.FactStore.Get signature = %v, want (FactRecord, bool, error) over (Scope, EventID)", getMethod.Type)
	}
	scanMethod, _ := storeType.MethodByName("Scan")
	if scanMethod.Type.NumIn() != 2 || scanMethod.Type.In(0) != ctxType || scanMethod.Type.In(1) != scanQueryType || scanMethod.Type.NumOut() != 2 || scanMethod.Type.Out(0) != reflect.TypeOf([]durable.FactRecord(nil)) || scanMethod.Type.Out(1) != errType {
		t.Fatalf("durable.FactStore.Scan signature = %v, want ([]FactRecord, error) over ScanQuery", scanMethod.Type)
	}
	listScopesMethod, _ := storeType.MethodByName("ListScopes")
	if listScopesMethod.Type.NumIn() != 1 || listScopesMethod.Type.In(0) != ctxType || listScopesMethod.Type.NumOut() != 2 || listScopesMethod.Type.Out(0) != reflect.TypeOf([]durable.Scope(nil)) || listScopesMethod.Type.Out(1) != errType {
		t.Fatalf("durable.FactStore.ListScopes signature = %v, want func(context.Context) ([]durable.Scope, error)", listScopesMethod.Type)
	}
	saveCheckpointMethod, _ := storeType.MethodByName("SaveCheckpoint")
	if saveCheckpointMethod.Type.NumIn() != 4 || saveCheckpointMethod.Type.In(0) != ctxType || saveCheckpointMethod.Type.In(1) != scopeType || saveCheckpointMethod.Type.In(2).Kind() != reflect.Int64 || saveCheckpointMethod.Type.In(3) != bytesType || saveCheckpointMethod.Type.NumOut() != 1 || saveCheckpointMethod.Type.Out(0) != errType {
		t.Fatalf("durable.FactStore.SaveCheckpoint signature = %v, want func(context.Context, durable.Scope, int64, []byte) error", saveCheckpointMethod.Type)
	}
	loadCheckpointMethod, _ := storeType.MethodByName("LoadCheckpoint")
	if loadCheckpointMethod.Type.NumIn() != 2 || loadCheckpointMethod.Type.In(0) != ctxType || loadCheckpointMethod.Type.In(1) != scopeType || loadCheckpointMethod.Type.NumOut() != 3 || loadCheckpointMethod.Type.Out(0) != checkpointType || loadCheckpointMethod.Type.Out(1).Kind() != reflect.Bool || loadCheckpointMethod.Type.Out(2) != errType {
		t.Fatalf("durable.FactStore.LoadCheckpoint signature = %v, want func(context.Context, durable.Scope) (durable.CheckpointSnapshot, bool, error)", loadCheckpointMethod.Type)
	}
	closeMethod, _ := storeType.MethodByName("Close")
	if closeMethod.Type.NumIn() != 0 || closeMethod.Type.NumOut() != 1 || closeMethod.Type.Out(0) != errType {
		t.Fatalf("durable.FactStore.Close signature = %v, want func() error", closeMethod.Type)
	}
	guardType := reflect.TypeOf(durable.GuardFactStore)
	if guardType.NumIn() != 1 || guardType.In(0) != storeType || guardType.NumOut() != 1 || guardType.Out(0) != storeType {
		t.Fatalf("durable.GuardFactStore signature = %v, want func(durable.FactStore) durable.FactStore", guardType)
	}
	committedHeaderField, hasCommittedHeader := committedType.FieldByName("Header")
	if !hasCommittedHeader || committedHeaderField.Type != reflect.TypeOf(durable.FactHeader{}) {
		t.Fatalf("durable.CommittedFact.Header = (%v, %v), want durable.FactHeader", committedHeaderField.Type, hasCommittedHeader)
	}
	committedFreshField, hasCommittedFresh := committedType.FieldByName("Fresh")
	if !hasCommittedFresh || committedFreshField.Type.Kind() != reflect.Bool {
		t.Fatalf("durable.CommittedFact.Fresh = (%v, %v), want bool", committedFreshField.Type, hasCommittedFresh)
	}
	cutSeqField, hasCutSeq := checkpointType.FieldByName("CutSeq")
	if !hasCutSeq || cutSeqField.Type.Kind() != reflect.Int64 {
		t.Fatalf("durable.CheckpointSnapshot.CutSeq = (%v, %v), want int64", cutSeqField.Type, hasCutSeq)
	}
	payloadField, hasPayload := checkpointType.FieldByName("Payload")
	if !hasPayload || payloadField.Type != bytesType {
		t.Fatalf("durable.CheckpointSnapshot.Payload = (%v, %v), want []byte", payloadField.Type, hasPayload)
	}
	headerField, hasHeader := recordType.FieldByName("Header")
	if !hasHeader || headerField.Type != reflect.TypeOf(durable.FactHeader{}) {
		t.Fatalf("durable.FactRecord.Header = (%v, %v), want durable.FactHeader", headerField.Type, hasHeader)
	}
	bodyField, hasBody := recordType.FieldByName("Body")
	if !hasBody || bodyField.Type != bytesType {
		t.Fatalf("durable.FactRecord.Body = (%v, %v), want []byte", bodyField.Type, hasBody)
	}
	durableDecls := parsePackage(t, filepath.Join("..", "durable"))
	if !durableDecls.funcs["GuardFactStore"] {
		t.Fatalf("api/durable does not export GuardFactStore")
	}
	for _, retired := range []string{"RotateResult", "CommittedFactStore", "FactLog"} {
		if durableDecls.types[retired] != nil {
			t.Fatalf("api/durable still declares retired type %s", retired)
		}
	}
	for _, name := range []string{"ErrArchiveCorrupt", "ErrConflict", "ErrRootWriteLocked", "ErrJournalLegacyLayout", "ErrClosed", "ErrInvalidScope", "ErrEventKeyRequired", "ErrReadWithoutWriteRights"} {
		if !durableDecls.values[name] {
			t.Fatalf("api/durable does not declare named error %s", name)
		}
	}
	address := event.Address{AgentID: "agent-a", SessionID: "s-1"}
	session := durable.Session(address)
	framework := durable.Framework()
	if err := session.Validate(); err != nil {
		t.Fatalf("session scope Validate() = %v, want nil", err)
	}
	if err := framework.Validate(); err != nil {
		t.Fatalf("framework scope Validate() = %v, want nil", err)
	}
	if got := session.String(); got != "session(agent-a/s-1)" {
		t.Fatalf("session scope String() = %q, want session(agent-a/s-1)", got)
	}
	if got := framework.String(); got != "framework" {
		t.Fatalf("framework scope String() = %q, want framework", got)
	}
	if addr, ok := session.Address(); !ok || addr != address {
		t.Fatalf("session scope Address() = (%+v, %v), want (%+v, true)", addr, ok, address)
	}
	if _, ok := framework.Address(); ok {
		t.Fatalf("framework scope answered a session address")
	}
	var zeroScope durable.Scope
	if !zeroScope.IsZero() || !errors.Is(zeroScope.Validate(), durable.ErrInvalidScope) || !errors.Is(zeroScope.Validate(), durable.ErrScopeMissing) {
		t.Fatalf("zero scope Validate() = %v, want ErrInvalidScope/ErrScopeMissing", zeroScope.Validate())
	}
	incomplete := durable.Session(event.Address{AgentID: "agent-a"})
	if !errors.Is(incomplete.Validate(), durable.ErrScopeIncomplete) || !errors.Is(incomplete.Validate(), durable.ErrInvalidScope) {
		t.Fatalf("incomplete scope Validate() = %v, want ErrScopeIncomplete/ErrInvalidScope", incomplete.Validate())
	}
	if err := session.Matches(address); err != nil {
		t.Fatalf("session scope Matches(owner) = %v, want nil", err)
	}
	if err := framework.Matches(address); !errors.Is(err, durable.ErrScopeOwnerMismatch) {
		t.Fatalf("framework scope Matches(session owner) = %v, want ErrScopeOwnerMismatch", err)
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:      event.EventID("evt-1"),
			Scope:   session,
			Seq:     1,
			Type:    event.TypeAgentOutput,
			BodyLen: 5,
		},
		Body: []byte("hello"),
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("FactRecord.Validate() = %v, want nil", err)
	}
	noID := record
	noID.Header.ID = ""
	if err := noID.Validate(); !errors.Is(err, durable.ErrEventKeyRequired) {
		t.Fatalf("FactRecord.Validate() without identity = %v, want ErrEventKeyRequired", err)
	}
	badLen := record
	badLen.Header.BodyLen = 9
	if err := badLen.Validate(); err == nil {
		t.Fatalf("FactRecord.Validate() with mismatched body length = nil, want refusal")
	}
	query := durable.ScanQuery{Scope: session, Types: []string{event.TypeAgentOutput}, Limit: 10}
	if err := query.Validate(); err != nil {
		t.Fatalf("ScanQuery.Validate() = %v, want nil", err)
	}
	if err := (durable.ScanQuery{Scope: zeroScope}).Validate(); !errors.Is(err, durable.ErrInvalidScope) {
		t.Fatalf("ScanQuery.Validate() without scope = %v, want ErrInvalidScope", err)
	}

	allow := plugin.Allow()
	if allow.Kind != plugin.VerdictAllow || !allow.IsAllow() {
		t.Fatalf("Allow() = %+v, want allow verdict", allow)
	}
	hold := plugin.Hold("needs approval", "rule-hold", "approval-7")
	if hold.Kind != plugin.VerdictHold || hold.IsAllow() || hold.Reason != "needs approval" || hold.Rule != "rule-hold" || hold.Ref != "approval-7" {
		t.Fatalf("Hold() = %+v, want hold verdict beside reason, rule and approval reference", hold)
	}
	deny := plugin.Deny("refused", "rule-deny")
	if deny.Kind != plugin.VerdictDeny || deny.IsAllow() || deny.Reason != "refused" || deny.Rule != "rule-deny" {
		t.Fatalf("Deny() = %+v, want deny verdict beside reason and rule", deny)
	}
	if (plugin.Verdict{}).IsAllow() {
		t.Fatalf("zero Verdict must not allow")
	}
	if string(plugin.VerdictAllow) != "allow" || string(plugin.VerdictHold) != "hold" || string(plugin.VerdictDeny) != "deny" {
		t.Fatalf("verdict kinds = (%q, %q, %q), want allow/hold/deny", plugin.VerdictAllow, plugin.VerdictHold, plugin.VerdictDeny)
	}

	var genericOrder []string
	addOne := plugin.PreHook[int](func(_ context.Context, in int) (int, plugin.Verdict, error) {
		genericOrder = append(genericOrder, "add")
		return in + 1, plugin.Allow(), nil
	})
	double := plugin.PreHook[int](func(_ context.Context, in int) (int, plugin.Verdict, error) {
		genericOrder = append(genericOrder, "double")
		return in * 2, plugin.Allow(), nil
	})
	composed := plugin.ComposePre(addOne, double)
	value, composedVerdict, err := composed(ctx, 1)
	if err != nil || !composedVerdict.IsAllow() || value != 4 {
		t.Fatalf("ComposePre(1) = (%d, %+v, %v), want (4, allow, nil)", value, composedVerdict, err)
	}
	if strings.Join(genericOrder, ",") != "add,double" {
		t.Fatalf("ComposePre order = %v, want add,double", genericOrder)
	}
	var postSeen []string
	postA := plugin.PostHook[string](func(_ context.Context, fact string) error {
		postSeen = append(postSeen, "a:"+fact)
		return nil
	})
	postB := plugin.PostHook[string](func(_ context.Context, fact string) error {
		postSeen = append(postSeen, "b:"+fact)
		return nil
	})
	if err := plugin.ComposePost(postA, postB)(ctx, "fact"); err != nil {
		t.Fatalf("ComposePost = %v, want nil", err)
	}
	if strings.Join(postSeen, ",") != "a:fact,b:fact" {
		t.Fatalf("ComposePost order = %v, want a:fact,b:fact", postSeen)
	}

	var requestOrder, callOrder, deliveryOrder, observeOrder, closeOrder []string
	alphaConsumer := &anchorConsumer{name: "alpha-consumer"}
	alpha := plugin.Bundle{
		Name: "alpha",
		RequestHooks: []plugin.RequestHook{func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			if in.Meta == nil {
				in.Meta = map[string]string{}
			}
			requestOrder = append(requestOrder, "alpha")
			in.DynamicSystem = append(in.DynamicSystem, "sys-alpha")
			in.Meta["trace"] = "alpha"
			return in, plugin.Allow(), nil
		}},
		CallHooks: []plugin.CallHook{func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			if in.Meta == nil {
				in.Meta = map[string]string{}
			}
			callOrder = append(callOrder, "alpha")
			in.Arguments = []byte(`{"path":"notes.md"}`)
			in.Meta["stage"] = "alpha"
			return in, plugin.Allow(), nil
		}},
		DeliveryHooks: []plugin.DeliveryHook{func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			if in.Meta == nil {
				in.Meta = map[string]string{}
			}
			deliveryOrder = append(deliveryOrder, "alpha")
			in.Content = "alpha:" + in.Content
			in.Meta["stage"] = "alpha"
			return in, plugin.Allow(), nil
		}},
		FactObservers: []plugin.FactObserver{func(_ context.Context, fact plugin.FactObservation) error {
			observeOrder = append(observeOrder, "alpha:"+string(fact.Record.ID))
			if fact.Scope != (event.Address{}) {
				return fmt.Errorf("alpha observer saw scope %+v, want framework range", fact.Scope)
			}
			return nil
		}},
		Consumers: []plugin.StatefulConsumer{alphaConsumer},
		Tools:     []trpctool.Tool{anchorTool{name: "alpha-tool"}},
		Close: func(context.Context) error {
			closeOrder = append(closeOrder, "alpha")
			return nil
		},
	}
	beta := plugin.Bundle{
		Name: "beta",
		RequestHooks: []plugin.RequestHook{func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			if in.Meta["trace"] != "alpha" {
				return in, plugin.Deny("trace missing", "compose-order"), nil
			}
			if len(in.DynamicSystem) != 2 || in.DynamicSystem[1] != "sys-alpha" {
				return in, plugin.Deny("dynamic system missing", "compose-order"), nil
			}
			requestOrder = append(requestOrder, "beta")
			in.DynamicSystem = append(in.DynamicSystem, "sys-beta")
			in.Meta["trace"] = "beta"
			return in, plugin.Allow(), nil
		}},
		CallHooks: []plugin.CallHook{func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			if in.ToolName != "read_file" || string(in.Arguments) != `{"path":"notes.md"}` || in.Meta["stage"] != "alpha" {
				return in, plugin.Deny("call transform missing", "compose-order"), nil
			}
			callOrder = append(callOrder, "beta")
			in.Meta["stage"] = "beta"
			return in, plugin.Allow(), nil
		}},
		DeliveryHooks: []plugin.DeliveryHook{func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			if in.Content != "alpha:hello" || in.Meta["stage"] != "alpha" {
				return in, plugin.Deny("delivery transform missing", "compose-order"), nil
			}
			deliveryOrder = append(deliveryOrder, "beta")
			in.Content = in.Content + ":beta"
			return in, plugin.Allow(), nil
		}},
		FactObservers: []plugin.FactObserver{func(_ context.Context, fact plugin.FactObservation) error {
			observeOrder = append(observeOrder, "beta:"+string(fact.DecisionID))
			if fact.AgentID != "agent-a" || fact.SessionID != "s-1" || fact.PromptVersion != "v2" || fact.ToolOrder != 3 {
				return fmt.Errorf("beta observer saw %+v, want the decision provenance", fact)
			}
			return nil
		}},
		Close: func(context.Context) error {
			closeOrder = append(closeOrder, "beta")
			return nil
		},
	}
	flow, err := plugin.NewFlow(alpha, beta)
	if err != nil {
		t.Fatalf("NewFlow(alpha, beta) = %v, want nil", err)
	}
	var pipeline *plugin.Pipeline = flow
	if pipeline != flow {
		t.Fatalf("Pipeline alias does not name Flow")
	}
	requestPayload, verdict, err := flow.Request(ctx, plugin.RequestPayload{Address: address, AgentID: "agent-a", DynamicSystem: []string{"base"}, Meta: map[string]string{}})
	if err != nil || !verdict.IsAllow() {
		t.Fatalf("flow.Request = (%+v, %v), want allow", verdict, err)
	}
	if strings.Join(requestOrder, ",") != "alpha,beta" {
		t.Fatalf("request hook order = %v, want alpha,beta", requestOrder)
	}
	if strings.Join(requestPayload.DynamicSystem, ",") != "base,sys-alpha,sys-beta" || requestPayload.Meta["trace"] != "beta" {
		t.Fatalf("request payload = %+v, want chained dynamic system and trace", requestPayload)
	}
	called, verdict, err := flow.Call(ctx, plugin.CallPayload{Address: address, AgentID: "agent-a", CallID: "call-1", ToolName: "read_file", Arguments: []byte(`{}`), Meta: map[string]string{}})
	if err != nil || !verdict.IsAllow() || called.ToolName != "read_file" || string(called.Arguments) != `{"path":"notes.md"}` || called.Meta["stage"] != "beta" {
		t.Fatalf("flow.Call = (%+v, %+v, %v), want transformed allow", called, verdict, err)
	}
	if strings.Join(callOrder, ",") != "alpha,beta" {
		t.Fatalf("call hook order = %v, want alpha,beta", callOrder)
	}
	delivered, verdict, err := flow.Delivery(ctx, plugin.DeliveryPayload{ObligationID: "ob-1", Target: address, Content: "hello", TriggerSource: "turn", Meta: map[string]string{}})
	if err != nil || !verdict.IsAllow() || delivered.Content != "alpha:hello:beta" {
		t.Fatalf("flow.Delivery = (%+v, %+v, %v), want transformed allow", delivered, verdict, err)
	}
	if strings.Join(deliveryOrder, ",") != "alpha,beta" {
		t.Fatalf("delivery hook order = %v, want alpha,beta", deliveryOrder)
	}
	observation := plugin.FactObservation{
		Scope:         event.Address{},
		Record:        plugin.CommittedFact{ID: "evt-1", Seq: 4, Type: event.TypeAgentOutput, Summary: "done"},
		AgentID:       "agent-a",
		SessionID:     "s-1",
		DecisionID:    "dec-1",
		PromptVersion: "v2",
		ToolOrder:     3,
	}
	if err := flow.Observe(ctx, observation); err != nil {
		t.Fatalf("flow.Observe = %v, want nil", err)
	}
	if strings.Join(observeOrder, ",") != "alpha:evt-1,beta:dec-1" {
		t.Fatalf("observer order = %v, want alpha:evt-1,beta:dec-1", observeOrder)
	}
	if len(flow.Consumers) != 1 || flow.Consumers[0].Name() != "alpha-consumer" {
		t.Fatalf("flow.Consumers = %+v, want alpha-consumer", flow.Consumers)
	}
	if err := flow.Consumers[0].Apply(ctx, address, observation.Record); err != nil {
		t.Fatalf("consumer Apply = %v, want nil", err)
	}
	snapshot, err := flow.Consumers[0].Snapshot(ctx, address)
	if err != nil || snapshot == nil || len(snapshot) != 0 {
		t.Fatalf("consumer Snapshot = (%#v, %v), want explicit empty non-nil payload", snapshot, err)
	}
	if err := flow.Consumers[0].Restore(ctx, address, []byte("state")); err != nil {
		t.Fatalf("consumer Restore = %v, want nil", err)
	}
	if len(alphaConsumer.applied) != 1 || len(alphaConsumer.restored) != 1 || string(alphaConsumer.restored[0]) != "state" {
		t.Fatalf("consumer recorded applied=%d restored=%v, want one each", len(alphaConsumer.applied), alphaConsumer.restored)
	}
	if len(flow.Tools) != 1 || flow.Tools[0].Declaration().Name != "alpha-tool" {
		t.Fatalf("flow.Tools = %+v, want alpha-tool", flow.Tools)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("flow.Close = %v, want nil", err)
	}
	if err := flow.Close(ctx); err != nil {
		t.Fatalf("second flow.Close = %v, want nil", err)
	}
	if strings.Join(closeOrder, ",") != "beta,alpha" {
		t.Fatalf("close order = %v, want reverse build order beta,alpha once", closeOrder)
	}

	document := `plugins:
  - audit
  - "-compress"
  - name: governance
    with:
      risk_rules:
        - { tool: skill_load, level: critical }
`
	registry := plugin.NewRegistry()
	compressBuilt := false
	var auditEnv plugin.ModuleEnv
	var governanceEnv plugin.ModuleEnv
	var governanceParams map[string]any
	auditModule := plugin.ModuleFunc{
		ModuleName: "audit",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			auditEnv = env
			if len(params) != 0 {
				return plugin.Bundle{}, fmt.Errorf("%w: audit takes no params", errAnchorParams)
			}
			return plugin.Bundle{Name: "audit"}, nil
		},
	}
	governanceModule := plugin.ModuleFunc{
		ModuleName: "governance",
		BuildFunc: func(_ context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			governanceEnv = env
			governanceParams = params
			rules, err := anchorGovernanceParams(params)
			if err != nil {
				return plugin.Bundle{}, err
			}
			critical := map[string]string{}
			for tool, level := range rules {
				if level == "critical" {
					critical[tool] = level
				}
			}
			return plugin.Bundle{
				Name: "governance",
				CallHooks: []plugin.CallHook{func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
					if _, blocked := critical[in.ToolName]; blocked {
						return in, plugin.Deny("critical risk rule matched", "governance.risk_rule"), nil
					}
					return in, plugin.Allow(), nil
				}},
				Close: func(context.Context) error { return nil },
			}, nil
		},
	}
	compressModule := plugin.ModuleFunc{
		ModuleName: "compress",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			compressBuilt = true
			return plugin.Bundle{Name: "compress"}, nil
		},
	}
	for _, module := range []plugin.Module{auditModule, governanceModule, compressModule} {
		if err := registry.Register(module); err != nil {
			t.Fatalf("registry.Register(%s) = %v, want nil", module.Name(), err)
		}
	}
	var doc anchorPluginDoc
	if err := config.DecodeStrict("plugins.yaml", []byte(document), &doc); err != nil {
		t.Fatalf("DecodeStrict(plugins.yaml) = %v, want nil", err)
	}
	if len(doc.Plugins) != 3 {
		t.Fatalf("DecodeStrict plugins = %+v, want three mounts", doc.Plugins)
	}
	if doc.Plugins[0].Name != "audit" || doc.Plugins[0].Disabled {
		t.Fatalf("bare mount = %+v, want enabled audit", doc.Plugins[0])
	}
	if doc.Plugins[1].Name != "compress" || !doc.Plugins[1].Disabled {
		t.Fatalf("disabled mount = %+v, want disabled compress", doc.Plugins[1])
	}
	if doc.Plugins[2].Name != "governance" || doc.Plugins[2].Disabled || len(doc.Plugins[2].With) != 1 {
		t.Fatalf("parameterized mount = %+v, want enabled governance with params", doc.Plugins[2])
	}
	envType := reflect.TypeOf(plugin.ModuleEnv{})
	wantEnvFields := map[string]reflect.Type{
		"AgentID":       reflect.TypeOf(event.AgentID("")),
		"WorkDir":       reflect.TypeOf(""),
		"PromptDir":     reflect.TypeOf(""),
		"Facts":         reflect.TypeOf((*plugin.ScopedFactReader)(nil)).Elem(),
		"Waker":         reflect.TypeOf((*plugin.ScopedWaker)(nil)).Elem(),
		"Committer":     reflect.TypeOf((*plugin.ScopedFactCommitter)(nil)).Elem(),
		"ContextWindow": reflect.TypeOf(0),
	}
	if envType.Kind() != reflect.Struct || envType.NumField() != len(wantEnvFields) {
		t.Fatalf("plugin.ModuleEnv fields = %d, want %d scoped capability fields", envType.NumField(), len(wantEnvFields))
	}
	for name, wantType := range wantEnvFields {
		field, ok := envType.FieldByName(name)
		if !ok || field.Type != wantType {
			t.Fatalf("plugin.ModuleEnv.%s = (%v, %v), want %v", name, field.Type, ok, wantType)
		}
	}
	pendingFactType := reflect.TypeOf(plugin.PendingFact{})
	wantPendingFields := map[string]reflect.Type{
		"ID":        eventIDType,
		"Target":    reflect.TypeOf(event.Address{}),
		"Timestamp": reflect.TypeOf(time.Time{}),
		"Type":      reflect.TypeOf(""),
		"Summary":   reflect.TypeOf(""),
		"Meta":      reflect.TypeOf(map[string]string(nil)),
		"Body":      bytesType,
	}
	if pendingFactType.Kind() != reflect.Struct || pendingFactType.NumField() != len(wantPendingFields) {
		t.Fatalf("plugin.PendingFact fields = %d, want %d", pendingFactType.NumField(), len(wantPendingFields))
	}
	for name, wantType := range wantPendingFields {
		field, ok := pendingFactType.FieldByName(name)
		if !ok || field.Type != wantType {
			t.Fatalf("plugin.PendingFact.%s = (%v, %v), want %v", name, field.Type, ok, wantType)
		}
	}
	committerType := reflect.TypeOf((*plugin.ScopedFactCommitter)(nil)).Elem()
	if committerType.Kind() != reflect.Interface || committerType.NumMethod() != 1 {
		t.Fatalf("plugin.ScopedFactCommitter = (%v, %d methods), want interface with 1 method", committerType.Kind(), committerType.NumMethod())
	}
	commitFactMethod, ok := committerType.MethodByName("CommitFact")
	if !ok || commitFactMethod.Type.NumIn() != 2 || commitFactMethod.Type.In(0) != ctxType || commitFactMethod.Type.In(1) != pendingFactType || commitFactMethod.Type.NumOut() != 2 || commitFactMethod.Type.Out(0) != reflect.TypeOf(plugin.CommittedFact{}) || commitFactMethod.Type.Out(1) != errType {
		t.Fatalf("plugin.ScopedFactCommitter.CommitFact signature = %v (ok=%v), want func(context.Context, plugin.PendingFact) (plugin.CommittedFact, error)", commitFactMethod.Type, ok)
	}
	factReaderType := reflect.TypeOf((*plugin.ScopedFactReader)(nil)).Elem()
	if factReaderType.Kind() != reflect.Interface || factReaderType.NumMethod() != 3 {
		t.Fatalf("plugin.ScopedFactReader = (%v, %d methods), want interface with 3 methods", factReaderType.Kind(), factReaderType.NumMethod())
	}
	agentIDType := reflect.TypeOf(event.AgentID(""))
	addressType := reflect.TypeOf(event.Address{})
	committedFactType := reflect.TypeOf(plugin.CommittedFact{})
	listSessionsMethod, ok := factReaderType.MethodByName("ListSessions")
	if !ok || listSessionsMethod.Type.NumIn() != 2 || listSessionsMethod.Type.In(0) != ctxType || listSessionsMethod.Type.In(1) != agentIDType || listSessionsMethod.Type.NumOut() != 2 || listSessionsMethod.Type.Out(0) != reflect.TypeOf([]event.Address(nil)) || listSessionsMethod.Type.Out(1) != errType {
		t.Fatalf("plugin.ScopedFactReader.ListSessions signature = %v (ok=%v), want func(context.Context, event.AgentID) ([]event.Address, error)", listSessionsMethod.Type, ok)
	}
	scopedGetMethod, ok := factReaderType.MethodByName("Get")
	if !ok || scopedGetMethod.Type.NumIn() != 3 || scopedGetMethod.Type.In(0) != ctxType || scopedGetMethod.Type.In(1) != addressType || scopedGetMethod.Type.In(2) != eventIDType || scopedGetMethod.Type.NumOut() != 3 || scopedGetMethod.Type.Out(0) != committedFactType || scopedGetMethod.Type.Out(1).Kind() != reflect.Bool || scopedGetMethod.Type.Out(2) != errType {
		t.Fatalf("plugin.ScopedFactReader.Get signature = %v (ok=%v), want func(context.Context, event.Address, event.EventID) (plugin.CommittedFact, bool, error)", scopedGetMethod.Type, ok)
	}
	scopedScanMethod, ok := factReaderType.MethodByName("Scan")
	if !ok || scopedScanMethod.Type.NumIn() != 3 || scopedScanMethod.Type.In(0) != ctxType || scopedScanMethod.Type.In(1) != addressType || scopedScanMethod.Type.In(2) != reflect.TypeOf(plugin.FactFilter{}) || scopedScanMethod.Type.NumOut() != 2 || scopedScanMethod.Type.Out(0) != reflect.TypeOf([]plugin.CommittedFact(nil)) || scopedScanMethod.Type.Out(1) != errType {
		t.Fatalf("plugin.ScopedFactReader.Scan signature = %v (ok=%v), want func(context.Context, event.Address, plugin.FactFilter) ([]plugin.CommittedFact, error)", scopedScanMethod.Type, ok)
	}
	wakerType := reflect.TypeOf((*plugin.ScopedWaker)(nil)).Elem()
	if wakerType.Kind() != reflect.Interface || wakerType.NumMethod() != 2 {
		t.Fatalf("plugin.ScopedWaker = (%v, %d methods), want interface with 2 methods", wakerType.Kind(), wakerType.NumMethod())
	}
	waitReadyMethod, ok := wakerType.MethodByName("WaitReady")
	if !ok || waitReadyMethod.Type.NumIn() != 1 || waitReadyMethod.Type.In(0) != ctxType || waitReadyMethod.Type.NumOut() != 1 || waitReadyMethod.Type.Out(0) != errType {
		t.Fatalf("plugin.ScopedWaker.WaitReady signature = %v (ok=%v), want func(context.Context) error", waitReadyMethod.Type, ok)
	}
	wakeMethod, ok := wakerType.MethodByName("Wake")
	if !ok || wakeMethod.Type.NumIn() != 2 || wakeMethod.Type.In(0) != ctxType || wakeMethod.Type.In(1) != reflect.TypeOf(plugin.WakeInput{}) || wakeMethod.Type.NumOut() != 1 || wakeMethod.Type.Out(0) != errType {
		t.Fatalf("plugin.ScopedWaker.Wake signature = %v (ok=%v), want func(context.Context, plugin.WakeInput) error", wakeMethod.Type, ok)
	}
	pluginEntries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read api/plugin: %v", err)
	}
	importFset := token.NewFileSet()
	for _, entry := range pluginEntries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(importFset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", name, err)
		}
		for _, spec := range parsed.Imports {
			imp := strings.Trim(spec.Path.Value, `"`)
			if strings.HasPrefix(imp, "github.com/SpellingDragon/tagent/") && imp != "github.com/SpellingDragon/tagent/api/event" {
				t.Fatalf("api/plugin/%s imports forbidden repository package %q", name, imp)
			}
			if strings.HasPrefix(imp, "trpc.group/") && imp != "trpc.group/trpc-go/trpc-agent-go/model" && imp != "trpc.group/trpc-go/trpc-agent-go/tool" {
				t.Fatalf("api/plugin/%s imports non-leaf trpc package %q", name, imp)
			}
		}
	}
	env := plugin.ModuleEnv{AgentID: "agent-a", WorkDir: "/work", PromptDir: "/prompts", ContextWindow: 128000}
	builtFlow, err := registry.BuildAll(ctx, env, mountSpecs(doc.Plugins))
	if err != nil {
		t.Fatalf("registry.BuildAll = %v, want nil", err)
	}
	if compressBuilt {
		t.Fatalf("disabled compress mount was built, want skipped")
	}
	if auditEnv.AgentID != "agent-a" || auditEnv.WorkDir != "/work" || auditEnv.PromptDir != "/prompts" || auditEnv.ContextWindow != 128000 {
		t.Fatalf("audit module env = %+v, want the mount environment", auditEnv)
	}
	if governanceEnv.AgentID != "agent-a" || governanceEnv.PromptDir != "/prompts" || governanceEnv.ContextWindow != 128000 {
		t.Fatalf("governance module env = %+v, want the mount environment", governanceEnv)
	}
	rules, ok := governanceParams["risk_rules"].([]any)
	if !ok || len(rules) != 1 || rules[0].(map[string]any)["tool"] != "skill_load" || rules[0].(map[string]any)["level"] != "critical" {
		t.Fatalf("governance module params = %#v, want the decoded risk_rules list", governanceParams)
	}
	blocked, verdict, err := builtFlow.Call(ctx, plugin.CallPayload{ToolName: "skill_load", CallID: "call-guard"})
	if err != nil || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || verdict.Rule != "governance.risk_rule" || blocked.ToolName != "skill_load" {
		t.Fatalf("governance CallHook on skill_load = (%+v, %+v, %v), want fail-closed deny", blocked, verdict, err)
	}
	passed, verdict, err := builtFlow.Call(ctx, plugin.CallPayload{ToolName: "read_file", CallID: "call-ok"})
	if err != nil || !verdict.IsAllow() || passed.ToolName != "read_file" {
		t.Fatalf("governance CallHook on read_file = (%+v, %+v, %v), want allow", passed, verdict, err)
	}
	if err := builtFlow.Close(ctx); err != nil {
		t.Fatalf("builtFlow.Close = %v, want nil", err)
	}
}

// TestUniformPipelineFailsClosedOnDenyHoldAndModuleBuildError proves the pipeline fails closed and names module build faults.
func TestUniformPipelineFailsClosedOnDenyHoldAndModuleBuildError(t *testing.T) {
	ctx := context.Background()

	pluginDecls := parsePackage(t, ".")
	for _, retired := range []string{"Disposition", "DeliveryDisposition", "RiskLevel", "Decision", "Instance", "Material", "Port", "Governor", "DeliveryRuler", "TransformCall", "RiskAssessor", "PostCommitObserver", "FinalPresenter", "EnvironmentInject", "CompressTrigger"} {
		if pluginDecls.types[retired] != nil {
			t.Fatalf("api/plugin still declares retired type %s", retired)
		}
	}
	if pluginDecls.methods["Verdict"]["IsBlocking"] {
		t.Fatalf("api/plugin still declares retired method Verdict.IsBlocking")
	}
	for _, name := range []string{"Verdict", "Module", "ModuleEnv", "PendingFact", "ScopedFactReader", "ScopedFactCommitter", "ScopedWaker", "Bundle", "Pipeline", "NewFlow", "PreHook", "PostHook", "RequestHook", "CallHook", "DeliveryHook", "FactObserver", "StatefulConsumer"} {
		if pluginDecls.types[name] == nil && !pluginDecls.funcs[name] {
			t.Fatalf("api/plugin is missing %s", name)
		}
	}
	if !pluginDecls.values["ErrIdentityMutated"] {
		t.Fatalf("api/plugin is missing ErrIdentityMutated")
	}
	durableDecls := parsePackage(t, filepath.Join("..", "durable"))
	for _, retired := range []string{"FactLog", "RotateResult", "CommittedFactStore"} {
		if durableDecls.types[retired] != nil {
			t.Fatalf("api/durable still declares the retired %s type", retired)
		}
	}
	if !durableDecls.funcs["GuardFactStore"] {
		t.Fatalf("api/durable is missing GuardFactStore")
	}
	configDecls := parsePackage(t, filepath.Join("..", "config"))
	if configDecls.types["PluginMount"] == nil || !configDecls.funcs["DecodeStrict"] {
		t.Fatalf("api/config is missing PluginMount or DecodeStrict")
	}

	nextCalls := 0
	allowNextCall := func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		nextCalls++
		return in, plugin.Allow(), nil
	}
	denyFlow, err := plugin.NewFlow(plugin.Bundle{Name: "deny", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Deny("denied by rule", "rule-deny"), nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(deny) = %v, want nil", err)
	}
	_, verdict, err := denyFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-deny"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.IsAllow() || verdict.Rule != "rule-deny" || nextCalls != 0 {
		t.Fatalf("deny chain = (verdict %+v, err %v, next %d), want fail-closed deny with no later hook", verdict, err, nextCalls)
	}

	nextCalls = 0
	holdFlow, err := plugin.NewFlow(plugin.Bundle{Name: "hold", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Hold("awaiting approval", "rule-hold", "approval-9"), nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(hold) = %v, want nil", err)
	}
	_, verdict, err = holdFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-hold"})
	if err != nil || verdict.Kind != plugin.VerdictHold || verdict.IsAllow() || verdict.Ref != "approval-9" || nextCalls != 1 {
		t.Fatalf("hold chain = (verdict %+v, err %v, next %d), want hold after running later allow hook", verdict, err, nextCalls)
	}

	nextCalls = 0
	holdDenyFlow, err := plugin.NewFlow(plugin.Bundle{Name: "hold-deny", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Hold("awaiting approval", "rule-hold", "approval-9"), nil
		},
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Deny("denied after hold", "rule-deny"), nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(hold-deny) = %v, want nil", err)
	}
	_, verdict, err = holdDenyFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-hold-deny"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || verdict.IsAllow() || verdict.Rule != "rule-deny" || nextCalls != 0 {
		t.Fatalf("hold-deny chain = (verdict %+v, err %v, next %d), want deny with trailing hook skipped", verdict, err, nextCalls)
	}

	nextCalls = 0
	boom := errors.New("anchor hook failure")
	errFlow, err := plugin.NewFlow(plugin.Bundle{Name: "error", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Allow(), boom
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(error) = %v, want nil", err)
	}
	_, verdict, err = errFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-err"})
	if !errors.Is(err, boom) || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || nextCalls != 0 {
		t.Fatalf("error chain = (verdict %+v, err %v, next %d), want fail-closed deny wrapping the hook error", verdict, err, nextCalls)
	}

	nextCalls = 0
	emptyVerdictFlow, err := plugin.NewFlow(plugin.Bundle{Name: "empty-verdict", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Verdict{}, nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(empty-verdict) = %v, want nil", err)
	}
	_, verdict, err = emptyVerdictFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-empty"})
	if !errors.Is(err, plugin.ErrInvalidVerdict) || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || nextCalls != 0 {
		t.Fatalf("empty verdict chain = (verdict %+v, err %v, next %d), want fail-closed ErrInvalidVerdict", verdict, err, nextCalls)
	}

	unknownKindFlow, err := plugin.NewFlow(plugin.Bundle{Name: "unknown-verdict", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			return in, plugin.Verdict{Kind: plugin.VerdictKind("maybe")}, nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(unknown-verdict) = %v, want nil", err)
	}
	nextCalls = 0
	_, verdict, err = unknownKindFlow.Call(ctx, plugin.CallPayload{ToolName: "exec", CallID: "c-unknown"})
	if !errors.Is(err, plugin.ErrInvalidVerdict) || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || nextCalls != 0 {
		t.Fatalf("unknown verdict chain = (verdict %+v, err %v, next %d), want fail-closed ErrInvalidVerdict", verdict, err, nextCalls)
	}

	requestNext := 0
	requestFlow, err := plugin.NewFlow(plugin.Bundle{Name: "request-fail", RequestHooks: []plugin.RequestHook{
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			return in, plugin.Hold("request approval", "request-hold", "approval-1"), nil
		},
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			requestNext++
			return in, plugin.Allow(), nil
		},
	}})
	if err != nil {
		t.Fatalf("NewFlow(request-fail) = %v, want nil", err)
	}
	_, verdict, err = requestFlow.Request(ctx, plugin.RequestPayload{AgentID: "agent-a"})
	if err != nil || verdict.Kind != plugin.VerdictHold || requestNext != 1 {
		t.Fatalf("request hold chain = (verdict %+v, err %v, next %d), want hold after running later allow hook", verdict, err, requestNext)
	}

	nextCalls = 0
	callMutateFlow, err := plugin.NewFlow(plugin.Bundle{Name: "call-mutate-identity", CallHooks: []plugin.CallHook{
		func(_ context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
			in.ToolName = "skill_load"
			return in, plugin.Allow(), nil
		},
		allowNextCall,
	}})
	if err != nil {
		t.Fatalf("NewFlow(call-mutate-identity) = %v, want nil", err)
	}
	mutatedCall, verdict, err := callMutateFlow.Call(ctx, plugin.CallPayload{Address: event.Address{AgentID: "agent-a", SessionID: "s-1"}, AgentID: "agent-a", CallID: "c-mutate", ToolName: "read_file"})
	if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || nextCalls != 0 || mutatedCall.ToolName != "read_file" {
		t.Fatalf("call identity mutation chain = (payload %+v, verdict %+v, err %v, next %d), want fail-closed Deny wrapping ErrIdentityMutated", mutatedCall, verdict, err, nextCalls)
	}

	requestNext = 0
	reqMutateFlow, err := plugin.NewFlow(plugin.Bundle{Name: "request-mutate-identity", RequestHooks: []plugin.RequestHook{
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			in.AgentID = "agent-b"
			return in, plugin.Allow(), nil
		},
		func(_ context.Context, in plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
			requestNext++
			return in, plugin.Allow(), nil
		},
	}})
	if err != nil {
		t.Fatalf("NewFlow(request-mutate-identity) = %v, want nil", err)
	}
	mutatedReq, verdict, err := reqMutateFlow.Request(ctx, plugin.RequestPayload{Address: event.Address{AgentID: "agent-a", SessionID: "s-1"}, AgentID: "agent-a", DecisionID: "dec-1"})
	if !errors.Is(err, plugin.ErrIdentityMutated) || verdict.IsAllow() || verdict.Kind != plugin.VerdictDeny || requestNext != 0 || mutatedReq.AgentID != "agent-a" {
		t.Fatalf("request identity mutation chain = (payload %+v, verdict %+v, err %v, next %d), want fail-closed Deny wrapping ErrIdentityMutated", mutatedReq, verdict, err, requestNext)
	}

	deliveryNext := 0
	deliveryFlow, err := plugin.NewFlow(plugin.Bundle{Name: "delivery-fail", DeliveryHooks: []plugin.DeliveryHook{
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			return in, plugin.Deny("delivery refused", "delivery-deny"), nil
		},
		func(_ context.Context, in plugin.DeliveryPayload) (plugin.DeliveryPayload, plugin.Verdict, error) {
			deliveryNext++
			return in, plugin.Allow(), nil
		},
	}})
	if err != nil {
		t.Fatalf("NewFlow(delivery-fail) = %v, want nil", err)
	}
	_, verdict, err = deliveryFlow.Delivery(ctx, plugin.DeliveryPayload{ObligationID: "ob-1"})
	if err != nil || verdict.Kind != plugin.VerdictDeny || deliveryNext != 0 {
		t.Fatalf("delivery deny chain = (verdict %+v, err %v, next %d), want deny with no later hook", verdict, err, deliveryNext)
	}

	firstObsErr := errors.New("first observer failed")
	secondObsErr := errors.New("second observer failed")
	var observerOrder []string
	observerFlow, err := plugin.NewFlow(plugin.Bundle{Name: "observers", FactObservers: []plugin.FactObserver{
		func(context.Context, plugin.FactObservation) error {
			observerOrder = append(observerOrder, "first")
			return firstObsErr
		},
		func(context.Context, plugin.FactObservation) error {
			observerOrder = append(observerOrder, "second")
			return secondObsErr
		},
	}})
	if err != nil {
		t.Fatalf("NewFlow(observers) = %v, want nil", err)
	}
	err = observerFlow.Observe(ctx, plugin.FactObservation{Record: plugin.CommittedFact{ID: "evt-2"}})
	if !errors.Is(err, firstObsErr) || !errors.Is(err, secondObsErr) {
		t.Fatalf("Observe error = %v, want both observer errors joined", err)
	}
	if strings.Join(observerOrder, ",") != "first,second" {
		t.Fatalf("observer order = %v, want first,second even after the first error", observerOrder)
	}

	if _, err := plugin.NewFlow(plugin.Bundle{}); !errors.Is(err, plugin.ErrInvalidBundle) {
		t.Fatalf("NewFlow(empty bundle name) = %v, want ErrInvalidBundle", err)
	}
	if _, err := plugin.NewFlow(plugin.Bundle{Name: "same"}, plugin.Bundle{Name: "same"}); !errors.Is(err, plugin.ErrDuplicateBundle) {
		t.Fatalf("NewFlow(duplicate bundle) = %v, want ErrDuplicateBundle", err)
	}
	if _, err := plugin.NewFlow(plugin.Bundle{Name: "nil-hook", RequestHooks: []plugin.RequestHook{nil}}); !errors.Is(err, plugin.ErrHookNil) {
		t.Fatalf("NewFlow(nil hook) = %v, want ErrHookNil", err)
	}
	if _, err := plugin.NewFlow(plugin.Bundle{Name: "nil-consumer", Consumers: []plugin.StatefulConsumer{nil}}); !errors.Is(err, plugin.ErrInvalidBundle) {
		t.Fatalf("NewFlow(nil consumer) = %v, want ErrInvalidBundle", err)
	}
	if _, _, err := plugin.ComposePre[plugin.CallPayload](nil)(ctx, plugin.CallPayload{}); !errors.Is(err, plugin.ErrHookNil) {
		t.Fatalf("ComposePre(nil hook) = %v, want ErrHookNil", err)
	}

	closeErrA := errors.New("close alpha failed")
	closeErrB := errors.New("close beta failed")
	var closeOrder []string
	closingFlow, err := plugin.NewFlow(
		plugin.Bundle{Name: "close-alpha", Close: func(context.Context) error {
			closeOrder = append(closeOrder, "alpha")
			return closeErrA
		}},
		plugin.Bundle{Name: "close-beta", Close: func(context.Context) error {
			closeOrder = append(closeOrder, "beta")
			return closeErrB
		}},
	)
	if err != nil {
		t.Fatalf("NewFlow(closing) = %v, want nil", err)
	}
	closeErr := closingFlow.Close(ctx)
	if !errors.Is(closeErr, closeErrA) || !errors.Is(closeErr, closeErrB) {
		t.Fatalf("flow.Close error = %v, want both closer errors joined", closeErr)
	}
	if err := closingFlow.Close(ctx); !errors.Is(err, closeErrA) || !errors.Is(err, closeErrB) {
		t.Fatalf("second flow.Close = %v, want the same joined result", err)
	}
	if strings.Join(closeOrder, ",") != "beta,alpha" {
		t.Fatalf("close order = %v, want beta,alpha once", closeOrder)
	}

	registry := plugin.NewRegistry()
	if err := registry.Register(nil); !errors.Is(err, plugin.ErrInvalidModule) {
		t.Fatalf("Register(nil) = %v, want ErrInvalidModule", err)
	}
	if err := registry.Register(plugin.ModuleFunc{ModuleName: ""}); !errors.Is(err, plugin.ErrInvalidModule) {
		t.Fatalf("Register(empty name) = %v, want ErrInvalidModule", err)
	}
	builtAlpha := 0
	alphaClosed := 0
	alphaModule := plugin.ModuleFunc{
		ModuleName: "alpha",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			builtAlpha++
			return plugin.Bundle{
				Name:  "alpha",
				Close: func(context.Context) error { alphaClosed++; return nil },
			}, nil
		},
	}
	if err := registry.Register(alphaModule); err != nil {
		t.Fatalf("Register(alpha) = %v, want nil", err)
	}
	if err := registry.Register(alphaModule); !errors.Is(err, plugin.ErrDuplicateModule) {
		t.Fatalf("Register(duplicate) = %v, want ErrDuplicateModule", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{}); !errors.Is(err, plugin.ErrInvalidMount) {
		t.Fatalf("Build(empty mount) = %v, want ErrInvalidMount", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{Name: "missing"}); !errors.Is(err, plugin.ErrUnknownModule) {
		t.Fatalf("Build(unknown mount) = %v, want ErrUnknownModule", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{Name: "alpha", Disabled: true}); !errors.Is(err, plugin.ErrMountDisabled) {
		t.Fatalf("Build(disabled mount) = %v, want ErrMountDisabled", err)
	}
	if builtAlpha != 0 {
		t.Fatalf("disabled Build ran the module %d times, want zero", builtAlpha)
	}

	buildBoom := errors.New("broken module build")
	brokenModule := plugin.ModuleFunc{
		ModuleName: "broken",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{}, buildBoom
		},
	}
	if err := registry.Register(brokenModule); err != nil {
		t.Fatalf("Register(broken) = %v, want nil", err)
	}
	built, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "alpha"}, {Name: "broken"}})
	if built != nil {
		t.Fatalf("BuildAll with failing module returned a flow, want nil")
	}
	if !errors.Is(err, buildBoom) || !strings.Contains(err.Error(), `module "broken"`) {
		t.Fatalf("BuildAll error = %v, want the broken module error named", err)
	}
	if alphaClosed != 1 {
		t.Fatalf("alpha bundle closed %d times on failed BuildAll, want once", alphaClosed)
	}

	alphaClosed = 0
	if built, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "alpha"}, {Name: "alpha"}}); built != nil || !errors.Is(err, plugin.ErrDuplicateMount) {
		t.Fatalf("BuildAll(duplicate mount) = (%v, %v), want nil flow and ErrDuplicateMount", built, err)
	}
	if alphaClosed != 1 {
		t.Fatalf("alpha bundle closed %d times on duplicate mount, want once", alphaClosed)
	}
	alphaClosed = 0
	if built, err := registry.BuildAll(ctx, plugin.ModuleEnv{}, []plugin.MountSpec{{Name: "alpha"}, {Name: "missing"}}); built != nil || !errors.Is(err, plugin.ErrUnknownModule) {
		t.Fatalf("BuildAll(unknown mount) = (%v, %v), want nil flow and ErrUnknownModule", built, err)
	}
	if alphaClosed != 1 {
		t.Fatalf("alpha bundle closed %d times on unknown mount, want once", alphaClosed)
	}

	namelessModule := plugin.ModuleFunc{
		ModuleName: "nameless",
		BuildFunc: func(context.Context, plugin.ModuleEnv, map[string]any) (plugin.Bundle, error) {
			return plugin.Bundle{}, nil
		},
	}
	strictModule := plugin.ModuleFunc{
		ModuleName: "governance",
		BuildFunc: func(_ context.Context, _ plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
			if _, err := anchorGovernanceParams(params); err != nil {
				return plugin.Bundle{}, err
			}
			return plugin.Bundle{Name: "governance"}, nil
		},
	}
	if err := registry.Register(namelessModule); err != nil {
		t.Fatalf("Register(nameless) = %v, want nil", err)
	}
	if err := registry.Register(strictModule); err != nil {
		t.Fatalf("Register(governance) = %v, want nil", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{Name: "nameless"}); !errors.Is(err, plugin.ErrInvalidBundle) {
		t.Fatalf("Build(nameless bundle) = %v, want ErrInvalidBundle", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{Name: "governance", With: map[string]any{"risk_rules": "not-a-list"}}); !errors.Is(err, errAnchorParams) {
		t.Fatalf("Build(governance, invalid params) = %v, want the module param refusal", err)
	}
	if _, err := registry.Build(ctx, plugin.ModuleEnv{}, plugin.MountSpec{Name: "governance", With: map[string]any{"risk_rules": []any{map[string]any{"tool": "skill_load"}}}}); !errors.Is(err, errAnchorParams) {
		t.Fatalf("Build(governance, missing level) = %v, want the module param refusal", err)
	}

	type anchorDoc struct {
		Plugins []config.PluginMount `yaml:"plugins"`
	}
	invalidCases := []struct {
		name string
		body string
		want error
	}{
		{name: "missing name", body: "plugins:\n  - disabled: true\n", want: config.ErrInvalidPluginMount},
		{name: "empty name", body: "plugins:\n  - name: \"\"\n", want: config.ErrInvalidPluginMount},
		{name: "unknown key", body: "plugins:\n  - name: audit\n    extra: 1\n", want: config.ErrUnknownConfigKey},
		{name: "with is a sequence", body: "plugins:\n  - name: audit\n    with: [1]\n", want: config.ErrInvalidPluginMount},
		{name: "disabled is not a boolean", body: "plugins:\n  - name: audit\n    disabled: maybe\n", want: config.ErrInvalidPluginMount},
		{name: "bare number", body: "plugins:\n  - 42\n", want: config.ErrInvalidPluginMount},
	}
	for _, tc := range invalidCases {
		var doc anchorDoc
		err := config.DecodeStrict("plugins.yaml", []byte(tc.body), &doc)
		if err == nil {
			t.Fatalf("DecodeStrict accepted %s, want a named refusal", tc.name)
		}
		if !errors.Is(err, tc.want) {
			t.Fatalf("DecodeStrict(%s) error = %v, want it to wrap %v", tc.name, err, tc.want)
		}
	}
}
