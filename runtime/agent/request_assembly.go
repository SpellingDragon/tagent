package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// RequestChain is the causal chain identity one assembled request belongs to: the
// agent session chain the projected facts were replayed under, stated as the one
// address it is. One user's session chain is never joined into another's, and one
// agent's chain is never joined into the chain of another agent that shares the
// session id, because the address names both.
//
// The address is the whole identity: the partition a chain is filed under is
// derived from its agent, so no second field restates what the address answers.
type RequestChain struct {
	// Address is the agent session chain the request replays.
	Address event.Address
}

// ErrRequestChainSessionRequired reports a request assembly under a chain that
// names no session: assembling one would join every user of the partition into
// one transcript.
var ErrRequestChainSessionRequired = errors.New("agent: projected request assembly needs a named session chain")

// RequestBoundary is the material one request boundary assembles its prefix
// from: the agent whose request it is, the causal chain the replay is read
// under, the borrowed binding the fixed file contents are read for and whether
// the request is the closing round of its drive.
type RequestBoundary struct {
	// Agent is the agent whose request is being assembled.
	Agent event.AgentID
	// Chain is the causal chain the projected replay belongs to.
	Chain RequestChain
	// Binding is the borrowed binding generation the request runs on.
	Binding state.AgentBinding
	// FinalRound marks the request of a drive's closing round: the round the
	// model delivers in after its budget is spent, whose tool calls are admitted
	// nowhere. It stands false for every ordinary request.
	FinalRound bool
}

// BoundaryView is what the request boundary settled on: the stable session
// history projection prefix ahead of the current turn transcript, the trailing
// dynamic system section carrying prompt instructions, visible skill bodies,
// contributed environment blocks and the runtime environment inventory, the
// content version fixed at this boundary, and the visible skill names.
type BoundaryView struct {
	// Messages are the stable history projection messages ahead of the transcript.
	Messages []model.Message
	// DynamicSystem is the trailing dynamic system section appended as the final
	// RoleSystem message of the request so dynamic updates preserve the cached
	// leading history prefix.
	DynamicSystem string
	// DelegatedInstruction carries the explicit system instruction resolved for a
	// delegated sub-session at the request boundary.
	DelegatedInstruction string
	// DelegatedInstructionResolved reports that the request boundary already
	// resolved DelegatedInstruction (including when empty).
	DelegatedInstructionResolved bool
	// PromptVersion is the content version the request boundary fixed.
	PromptVersion string
	// VisibleSkills lists the skill names visible to the request in name order.
	VisibleSkills []string
}

// WithDynamicPrompt appends system prompt material to the trailing dynamic section.
func (v BoundaryView) WithDynamicPrompt(body string) BoundaryView {
	v.DynamicSystem += body
	return v
}

// RequestFace assembles the request-boundary material of one decision: the
// fixed file contents read fresh at this boundary, the skill bodies already
// loaded on the binding beside them and the replayed projection of the named
// session chain. The prefix follows one fixed layout: the fixed file contents
// first — the prompt and skill bodies the binding names, in the structural
// order the binding carries — then the skill bodies already loaded on the
// binding's tool resources beside them (skill-name order, once each), then
// the replayed projection of the session chain (each presented entry under
// the frozen event-type→role table), then the transcript the drive
// accumulates behind the prefix. An agent declaring the environment block
// receives the block itself, and the loop appends it as the last message
// behind the transcript, so the dynamic material trails the request instead
// of entering the prefix. The boundary material enters the actual
// GenerateContent request at the loop, and no projection entry shape is
// mirrored into this package: the face crosses built-in, event, model and
// state types only, so the composition root attaches it with no package edge
// into the projection layer, the same stitching the recording face uses. A
// chain that names no session is refused by name through
// ErrRequestChainSessionRequired; a nil face keeps the request at its
// transcript alone.
// The redline list (3 rules):
// MUST assemble the prefix in the fixed layout from contents read fresh at this boundary.
// MUST refuse a chain that names no session by name.
// MUST NOT cross any package edge into the projection layer.
type RequestFace func(ctx context.Context, boundary RequestBoundary) (BoundaryView, error)

// ErrProjectionTypeUnmapped reports a projection entry whose frozen type the
// role table does not declare: the table routes the declared types onto roles
// deterministically — every declared type names exactly one role, and several
// types may share one role — so a type outside that table is refused by name
// instead of rendering under a role no declaration gave it.
var ErrProjectionTypeUnmapped = errors.New("agent: the projection type maps to no message role")

// projectionTypeRecoveryHint, projectionTypeSegmentFold and
// projectionTypeHistorySummary are the projection product words the replay layer
// mints for the material it renders itself: a recovery hint answering a budget
// cut, the folded process detail of the newest band, and the history summary of
// the older bands. They name presented entries of the projection, never a frozen
// event type, and they are spelled here as the frozen words they are so this
// package stays clear of the projection layer.
const (
	projectionTypeRecoveryHint   = "recovery_hint"
	projectionTypeSegmentFold    = "segment_fold"
	projectionTypeHistorySummary = "history_summary"
	// projectionTypeDeliverySettlement is the frozen event type of the delivery
	// settlement fact family (F13). It is spelled here as the frozen word it is
	// so this package stays clear of the composition root: the family is defined
	// by assembly/host_delivery.go (deliverySettlementType), and the two spellings
	// must stay byte-identical or a settlement fact is refused by the projection
	// instead of presented. Only the settlement type is mapped for the family:
	// the owed declaration rides on the agent_output fact itself and takes the
	// assistant role that fact already has, so it has no visible face of its own.
	projectionTypeDeliverySettlement = "delivery.settlement"
)

// RoleOf reports the native message role one presented projection entry renders
// as on the replay path, keeping the transcript shape the event loop speaks. The
// table is the whole of the routing and it is deterministic: every declared entry
// type names exactly one role, several types may name the same role, and a type
// the table does not declare is refused by ErrProjectionTypeUnmapped rather than
// rendered under a fallback role. The table routes what one consumption reads and
// binds the reading side only: the core logic of a consumption may mint several
// events from the one projection it read — the calls it admits beside the answer it
// gives — and those products owe no traceability, because a new fact is its own
// source.
//
// The settled result and the replay products each render under the one role their
// entry type declares:
// - a replayed settled fact is history replayed as it stood, so it renders under the tool role its result fact answered a call with
// - the recovery hint, the folded segment and the history summary render as user input material, the history a range reads
func RoleOf(eventType string) (model.Role, error) {
	switch eventType {
	case event.TypeExternalInput, event.TypeContextCompress, event.TypeFeedback, event.TypeGovernance,
		projectionTypeRecoveryHint, projectionTypeSegmentFold, projectionTypeHistorySummary,
		projectionTypeDeliverySettlement:
		return model.RoleUser, nil
	case event.TypeThinkingPlan, event.TypeAgentOutput:
		return model.RoleAssistant, nil
	case event.TypeActionCommand, event.TypeTaskSettled:
		return model.RoleTool, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrProjectionTypeUnmapped, eventType)
	}
}

// ErrRequestRefused reports a PreHook[plugin.RequestPayload] verdict that
// refused the request before the model call was built.
var ErrRequestRefused = errors.New("agent: the request hook refused the request")

// AssembleRequest is the value the kernel request assembly consumes: the
// address and binding of the round, the base messages before the dynamic tail,
// the dynamic system segments, the visible tool order and auxiliary metadata.
type AssembleRequest struct {
	// Address is the session address the request runs for.
	Address event.Address
	// DecisionID identifies the decision this assembled request belongs to.
	DecisionID event.DecisionID
	// Model names the declared model serving this decision.
	Model string
	// Binding is the agent binding the round executes on.
	Binding state.AgentBinding
	// Messages is the base message list before the trailing dynamic system
	// message is appended.
	Messages []model.Message
	// DynamicSystem lists the trailing dynamic system segments the request
	// carries before PreRequest runs.
	DynamicSystem []string
	// Tools lists the visible tool names in request order.
	Tools []string
	// ToolDeclarations carries the read-only tool declarations in request order.
	ToolDeclarations []*trpctool.Declaration
	// Sampling carries the effective generation configuration for this request.
	Sampling model.GenerationConfig
	// Meta carries auxiliary request metadata the hooks may read or extend.
	Meta map[string]string
}

// AssembleRequest runs the binding's PreRequest chain over one request payload.
// A nil flow answers the payload unchanged with an allow verdict; a flow with
// no hooks does the same through ComposePre.
func (l *Loop) AssembleRequest(ctx context.Context, in AssembleRequest) (plugin.RequestPayload, plugin.Verdict, error) {
	meta := make(map[string]string, len(in.Meta))
	for key, value := range in.Meta {
		meta[key] = value
	}
	payload := plugin.RequestPayload{
		Address:          in.Address,
		AgentID:          in.Address.AgentID,
		DecisionID:       in.DecisionID,
		Model:            in.Model,
		Messages:         append([]model.Message(nil), in.Messages...),
		DynamicSystem:    append([]string(nil), in.DynamicSystem...),
		Tools:            append([]string(nil), in.Tools...),
		ToolDeclarations: cloneToolDeclarations(in.ToolDeclarations),
		Sampling:         in.Sampling,
		Meta:             meta,
	}
	if in.Binding.Flow == nil {
		return payload, plugin.Allow(), nil
	}
	return in.Binding.Flow.Request(ctx, payload)
}

// dynamicRequestMaterial builds the kernel trailing dynamic segments of one
// round: the PromptSource files read fresh at this boundary first, then the
// loaded skills of the current instance skill ledger for this exact address in
// skill-name order.
func (l *Loop) dynamicRequestMaterial(ctx context.Context, addr event.Address, binding state.AgentBinding) ([]string, string, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", nil, err
	}
	var segments []string
	version := ""
	if binding.PromptSource.Root != "" && len(binding.PromptSource.Files) > 0 {
		sum := sha256.New()
		for _, ref := range binding.PromptSource.Files {
			raw, err := os.ReadFile(filepath.Join(binding.PromptSource.Root, filepath.FromSlash(ref.Path)))
			if err != nil {
				return nil, "", nil, state.NewCause(ref.Path, 0, "read the file content at the request boundary", err)
			}
			text := string(raw)
			fmt.Fprintf(sum, "%s\n%s\n%d\n%s\n", ref.Path, ref.Kind, len(text), text)
			if content := strings.TrimSpace(text); content != "" {
				segments = append(segments, content)
			}
		}
		version = hex.EncodeToString(sum.Sum(nil))
	}
	if version == "" {
		version = binding.PromptSource.Version
	}
	var skillNames []string
	if l != nil && l.bindings != nil {
		if ledger := l.bindings.SkillLedger(); ledger != nil {
			for _, skill := range ledger.SkillsFor(addr) {
				body := strings.TrimSpace(skill.Body)
				if body == "" {
					continue
				}
				segments = append(segments, fmt.Sprintf("## Skill: %s\n%s", skill.Name, body))
				skillNames = append(skillNames, skill.Name)
			}
		}
	}
	sort.Strings(skillNames)
	return segments, version, skillNames, nil
}

// collapseSystemMessages moves every RoleSystem message out of messages and
// prepends unique non-empty system bodies before dynamic segments so one
// request always emits a single trailing RoleSystem message.
func collapseSystemMessages(messages []model.Message, segments []string) ([]model.Message, []string) {
	hasSystem := false
	for _, msg := range messages {
		if msg.Role == model.RoleSystem {
			hasSystem = true
			break
		}
	}
	if !hasSystem {
		return append([]model.Message(nil), messages...), append([]string(nil), segments...)
	}
	clean := make([]model.Message, 0, len(messages))
	collected := make([]string, 0, len(segments)+1)
	seen := make(map[string]bool, len(segments)+1)
	for _, msg := range messages {
		if msg.Role != model.RoleSystem {
			clean = append(clean, msg)
			continue
		}
		if trimmed := strings.TrimSpace(msg.Content); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			collected = append(collected, trimmed)
		}
	}
	for _, segment := range segments {
		if trimmed := strings.TrimSpace(segment); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			collected = append(collected, trimmed)
		}
	}
	return clean, collected
}

// joinDynamicSystem renders the trailing dynamic segments as the one RoleSystem
// message body.
func joinDynamicSystem(segments []string) string {
	parts := make([]string, 0, len(segments))
	seen := make(map[string]bool, len(segments))
	for _, segment := range segments {
		if trimmed := strings.TrimSpace(segment); trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

// mergeSkillNames merges two skill-name lists into one sorted deduplicated list.
func mergeSkillNames(left, right []string) []string {
	seen := map[string]bool{}
	for _, name := range left {
		if name != "" {
			seen[name] = true
		}
	}
	for _, name := range right {
		if name != "" {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// cloneToolDeclarations returns deep copies of every declaration so Request
// PreHooks cannot mutate shared static binding schemas.
func cloneToolDeclarations(decls []*trpctool.Declaration) []*trpctool.Declaration {
	if decls == nil {
		return nil
	}
	out := make([]*trpctool.Declaration, len(decls))
	for i, decl := range decls {
		out[i] = cloneToolDeclaration(decl)
	}
	return out
}

// cloneToolDeclaration deep-copies one tool declaration and its nested schemas.
func cloneToolDeclaration(decl *trpctool.Declaration) *trpctool.Declaration {
	if decl == nil {
		return nil
	}
	visited := map[*trpctool.Schema]*trpctool.Schema{}
	return &trpctool.Declaration{
		Name:         decl.Name,
		Description:  decl.Description,
		InputSchema:  cloneSchema(decl.InputSchema, visited),
		OutputSchema: cloneSchema(decl.OutputSchema, visited),
	}
}

// cloneSchema deep-copies one JSON schema node while guarding against cycles.
func cloneSchema(schema *trpctool.Schema, visited map[*trpctool.Schema]*trpctool.Schema) *trpctool.Schema {
	if schema == nil {
		return nil
	}
	if cached, ok := visited[schema]; ok {
		return cached
	}
	copied := &trpctool.Schema{
		Type:        schema.Type,
		Description: schema.Description,
		Pattern:     schema.Pattern,
		Ref:         schema.Ref,
	}
	visited[schema] = copied
	if schema.Required != nil {
		copied.Required = append([]string(nil), schema.Required...)
	}
	if schema.Properties != nil {
		copied.Properties = make(map[string]*trpctool.Schema, len(schema.Properties))
		for k, v := range schema.Properties {
			copied.Properties[k] = cloneSchema(v, visited)
		}
	}
	if schema.Defs != nil {
		copied.Defs = make(map[string]*trpctool.Schema, len(schema.Defs))
		for k, v := range schema.Defs {
			copied.Defs[k] = cloneSchema(v, visited)
		}
	}
	copied.Items = cloneSchema(schema.Items, visited)
	copied.AdditionalProperties = cloneSchemaAny(schema.AdditionalProperties, visited)
	copied.Default = cloneSchemaAny(schema.Default, visited)
	if schema.Enum != nil {
		copied.Enum = make([]any, len(schema.Enum))
		for i, item := range schema.Enum {
			copied.Enum[i] = cloneSchemaAny(item, visited)
		}
	}
	return copied
}

// cloneSchemaAny deep-copies arbitrary nested JSON schema values.
func cloneSchemaAny(value any, visited map[*trpctool.Schema]*trpctool.Schema) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case *trpctool.Schema:
		return cloneSchema(typed, visited)
	case trpctool.Schema:
		copied := cloneSchema(&typed, visited)
		return *copied
	case map[string]any:
		if typed == nil {
			return map[string]any(nil)
		}
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = cloneSchemaAny(v, visited)
		}
		return out
	case []any:
		if typed == nil {
			return []any(nil)
		}
		out := make([]any, len(typed))
		for i, v := range typed {
			out[i] = cloneSchemaAny(v, visited)
		}
		return out
	case []string:
		if typed == nil {
			return []string(nil)
		}
		return append([]string(nil), typed...)
	case []byte:
		if typed == nil {
			return []byte(nil)
		}
		return append([]byte(nil), typed...)
	default:
		rv := reflect.ValueOf(value)
		switch rv.Kind() {
		case reflect.Map, reflect.Slice, reflect.Pointer:
			return cloneReflectValue(rv, visited).Interface()
		default:
			return value
		}
	}
}

// cloneReflectValue deep-copies composite map, slice, and pointer values.
func cloneReflectValue(rv reflect.Value, visited map[*trpctool.Schema]*trpctool.Schema) reflect.Value {
	if !rv.IsValid() {
		return rv
	}
	switch rv.Kind() {
	case reflect.Interface:
		if rv.IsNil() {
			return reflect.Zero(rv.Type())
		}
		elem := rv.Elem()
		copied := cloneSchemaAny(elem.Interface(), visited)
		out := reflect.New(rv.Type()).Elem()
		if copied != nil {
			out.Set(reflect.ValueOf(copied))
		}
		return out
	case reflect.Map:
		if rv.IsNil() {
			return reflect.Zero(rv.Type())
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out.SetMapIndex(cloneReflectValue(iter.Key(), visited), cloneReflectValue(iter.Value(), visited))
		}
		return out
	case reflect.Slice:
		if rv.IsNil() {
			return reflect.Zero(rv.Type())
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out.Index(i).Set(cloneReflectValue(rv.Index(i), visited))
		}
		return out
	case reflect.Pointer:
		if rv.IsNil() {
			return reflect.Zero(rv.Type())
		}
		if rv.Type() == reflect.TypeOf((*trpctool.Schema)(nil)) {
			return reflect.ValueOf(cloneSchema(rv.Interface().(*trpctool.Schema), visited))
		}
		out := reflect.New(rv.Type().Elem())
		out.Elem().Set(cloneReflectValue(rv.Elem(), visited))
		return out
	default:
		return rv
	}
}
