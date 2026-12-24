// Package compress implements deterministic age-based request folding and
// fold-window configuration for the compress plugin module.
package compress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/replay"
)

const (
	// ModuleName is the plugin registry name of the compress module.
	ModuleName = "compress"

	paramCompressThreshold = "compress_threshold"
	paramKeepRecentTasks   = "keep_recent_tasks"

	foldedSnippetRunes     = 48
	summarySnippetRunes    = 96
	maxHistorySummaryBytes = 4096
	foldedPrefix           = "[folded] "
	bareFoldedMarker       = "[folded]"
)

// ErrInvalidParams reports module parameters outside the declared fields.
var ErrInvalidParams = errors.New("compress: invalid module params")

type moduleParams struct {
	threshold       float64
	hasThreshold    bool
	keepRecentTasks int
	hasKeep         bool
}

// Module is the standard plugin module registered under the compress name. It
// validates fold-window mount parameters and answers a bundle carrying the
// deterministic age-folding request hook.
type Module struct{}

var _ plugin.Module = (*Module)(nil)

// NewModule constructs the compress module.
func NewModule() *Module {
	return &Module{}
}

// Name answers the plugin registry name of the compress module.
func (m *Module) Name() string { return ModuleName }

// Build validates env.ContextWindow and params and builds the compress bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	if m == nil {
		m = NewModule()
	}
	if env.ContextWindow < 0 {
		return plugin.Bundle{}, fmt.Errorf("%w: context_window %d must be non-negative", ErrInvalidParams, env.ContextWindow)
	}
	parsed, err := decodeModuleParams(params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	var window FoldWindow
	if parsed.hasThreshold || parsed.hasKeep || env.ContextWindow > 0 {
		if env.ContextWindow > 0 {
			window.ContextWindow = env.ContextWindow
		}
		if parsed.hasThreshold {
			window.CompressThreshold = parsed.threshold
		}
		if parsed.hasKeep {
			window.KeepRecentTasks = parsed.keepRecentTasks
		}
		window = window.Normalized()
	}
	return plugin.Bundle{
		Name:         ModuleName,
		RequestHooks: []plugin.RequestHook{ageFoldHook(env.Facts, window)},
		Diagnostics: func(diagCtx context.Context) (any, error) {
			if err := diagCtx.Err(); err != nil {
				return nil, err
			}
			return window, nil
		},
	}, nil
}

const maxCachedCompressSessions = 64

type cachedConvItem struct {
	isOutput bool
	valid    bool
	key      event.EventID
	entry    replay.ProjectionEntry
	msg      trpcmodel.Message
}

type sessionFoldCache struct {
	scannedCount int
	lastSeq      int64
	lastID       event.EventID
	items        []cachedConvItem
}

type foldCacheBook struct {
	mu       sync.Mutex
	sessions map[event.Address]*sessionFoldCache
	order    []event.Address
}

func decodeConvItem(rec plugin.CommittedFact) cachedConvItem {
	item := cachedConvItem{isOutput: rec.Type == event.TypeAgentOutput}
	if isNonConversationalFactType(rec.Type) || rec.Meta["delegated_part"] == "instruction" ||
		(rec.Type == event.TypeGovernance && rec.Meta["subtype"] == "audit") {
		return item
	}
	body, decodeErr := memory.DecodeEventBody(rec.Body)
	if decodeErr != nil || isNonConversationalFactType(body.Type) || body.Meta["delegated_part"] == "instruction" ||
		(body.Type == event.TypeGovernance && body.Meta["subtype"] == "audit") {
		return item
	}
	key := body.Key
	if key == "" {
		key = rec.ID
	}
	msg := normalizedMessage(body)
	item.valid = true
	item.key = key
	item.msg = msg
	item.entry = projectionEntryOf(key, rec, body, msg)
	return item
}

func (b *foldCacheBook) loadItems(ctx context.Context, facts plugin.ScopedFactReader, addr event.Address) ([]cachedConvItem, error) {
	for {
		b.mu.Lock()
		var (
			scannedCount int
			lastSeq      int64
			lastID       event.EventID
		)
		if cached := b.sessions[addr]; cached != nil {
			scannedCount = cached.scannedCount
			lastSeq = cached.lastSeq
			lastID = cached.lastID
		}
		b.mu.Unlock()

		offset := 0
		if scannedCount > 0 {
			offset = scannedCount - 1
		}
		records, err := facts.Scan(ctx, addr, plugin.FactFilter{Offset: offset})
		if err != nil {
			return nil, err
		}
		ordered := append([]plugin.CommittedFact(nil), records...)
		sort.SliceStable(ordered, func(i, j int) bool {
			return ordered[i].Seq < ordered[j].Seq
		})

		reset := false
		delta := ordered
		if scannedCount > 0 {
			if len(ordered) == 0 || ordered[0].ID != lastID || ordered[0].Seq != lastSeq {
				full, fullErr := facts.Scan(ctx, addr, plugin.FactFilter{})
				if fullErr != nil {
					return nil, fullErr
				}
				ordered = append([]plugin.CommittedFact(nil), full...)
				sort.SliceStable(ordered, func(i, j int) bool {
					return ordered[i].Seq < ordered[j].Seq
				})
				delta = ordered
				reset = true
			} else {
				delta = ordered[1:]
			}
		}

		decoded := make([]cachedConvItem, len(delta))
		for i, rec := range delta {
			decoded[i] = decodeConvItem(rec)
		}

		b.mu.Lock()
		if b.sessions == nil {
			b.sessions = map[event.Address]*sessionFoldCache{}
		}
		entry := b.sessions[addr]
		if !reset && ((entry == nil && scannedCount != 0) || (entry != nil && (entry.scannedCount != scannedCount || entry.lastID != lastID || entry.lastSeq != lastSeq))) {
			b.mu.Unlock()
			continue
		}
		if entry == nil || reset {
			entry = &sessionFoldCache{}
			if _, exists := b.sessions[addr]; !exists {
				b.order = append(b.order, addr)
			}
			b.sessions[addr] = entry
			for len(b.sessions) > maxCachedCompressSessions && len(b.order) > 0 {
				delete(b.sessions, b.order[0])
				b.order = b.order[1:]
			}
		}
		if len(delta) > 0 {
			entry.items = append(entry.items, decoded...)
			last := delta[len(delta)-1]
			entry.scannedCount += len(delta)
			entry.lastSeq = last.Seq
			entry.lastID = last.ID
		}
		snapshot := append([]cachedConvItem(nil), entry.items...)
		b.mu.Unlock()
		return snapshot, nil
	}
}

// ageFoldHook returns a deterministic request hook that folds older task turns
// once the rendered request byte volume exceeds window.VolumeThresholdBytes.
func ageFoldHook(facts plugin.ScopedFactReader, window FoldWindow) plugin.RequestHook {
	cache := &foldCacheBook{}
	return func(ctx context.Context, payload plugin.RequestPayload) (plugin.RequestPayload, plugin.Verdict, error) {
		if err := ctx.Err(); err != nil {
			return payload, plugin.Verdict{}, err
		}
		if window.ContextWindow <= 0 {
			return payload, plugin.Allow(), nil
		}
		threshold := window.VolumeThresholdBytes()
		if requestVolumeBytes(payload) <= threshold {
			return payload, plugin.Allow(), nil
		}
		if facts != nil && payload.Address.IsComplete() {
			folded, handled, err := foldFromFacts(ctx, cache, facts, payload, window, threshold)
			if err != nil {
				return payload, plugin.Verdict{}, err
			}
			if handled {
				return folded, plugin.Allow(), nil
			}
		}
		return foldInMemory(payload, window, threshold), plugin.Allow(), nil
	}
}

// foldFromFacts incrementally replays closed conversational turns from the
// scoped fact reader through replay.ReplayProjection.FoldByAge and reattaches
// the in-flight tail.
func foldFromFacts(ctx context.Context, cache *foldCacheBook, facts plugin.ScopedFactReader, payload plugin.RequestPayload, window FoldWindow, threshold int) (plugin.RequestPayload, bool, error) {
	items, err := cache.loadItems(ctx, facts, payload.Address)
	if err != nil {
		return payload, false, err
	}
	if len(items) == 0 {
		return payload, false, nil
	}
	lastOut := -1
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].isOutput {
			lastOut = i
			break
		}
	}
	if lastOut < 0 {
		return payload, false, nil
	}
	proj := replay.NewReplayProjection()
	msgByKey := make(map[event.EventID]trpcmodel.Message, lastOut+1)
	closedMsgs := make([]trpcmodel.Message, 0, lastOut+1)
	for _, item := range items[:lastOut+1] {
		if !item.valid {
			continue
		}
		if proj.Append(ctx, item.entry) {
			if item.key != "" {
				msgByKey[item.key] = item.msg
			}
			if item.msg.Role != trpcmodel.RoleSystem {
				closedMsgs = append(closedMsgs, item.msg)
			}
		}
	}
	if len(closedMsgs) == 0 {
		return payload, false, nil
	}

	keepRecent := window.KeepRecentTasks
	if keepRecent < 1 {
		keepRecent = DefaultKeepRecentTasks
	}
	summaryLimit := historySummaryLimitBytes(threshold)
	leadingSys, bodyMsgs := splitLeadingSystem(payload.Messages)
	tail := extractInFlightTail(bodyMsgs, closedMsgs)

	triggered := false
	for range 2 {
		report, foldErr := proj.FoldByAge(ctx, replay.AgeFoldPlan{
			KeepRecent:      keepRecent,
			VolumeThreshold: 1,
		})
		if foldErr != nil {
			return payload, false, foldErr
		}
		if !report.Triggered {
			break
		}
		triggered = true
		candidate := rebuildFoldedPayload(payload, leadingSys, proj.Entries(), msgByKey, tail, summaryLimit)
		if requestVolumeBytes(candidate) <= threshold {
			return candidate, true, nil
		}
	}
	if !triggered {
		return payload, true, nil
	}
	return rebuildFoldedPayload(payload, leadingSys, proj.Entries(), msgByKey, tail, summaryLimit), true, nil
}

// foldInMemory partitions payload messages into turns, keeps the in-flight tail
// and the most recent completed turns whole, and folds older completed turns.
func foldInMemory(payload plugin.RequestPayload, window FoldWindow, threshold int) plugin.RequestPayload {
	if len(payload.Messages) == 0 {
		return payload
	}
	var leading []trpcmodel.Message
	var turns [][]trpcmodel.Message
	for _, msg := range payload.Messages {
		if msg.Role == trpcmodel.RoleUser {
			turns = append(turns, []trpcmodel.Message{msg})
			continue
		}
		if len(turns) == 0 {
			leading = append(leading, msg)
			continue
		}
		last := len(turns) - 1
		turns[last] = append(turns[last], msg)
	}
	if len(turns) == 0 {
		return payload
	}

	var tail []trpcmodel.Message
	completed := turns
	if lastTurn := turns[len(turns)-1]; !turnHasFinalAssistant(lastTurn) {
		tail = lastTurn
		completed = turns[:len(turns)-1]
	}

	keep := window.KeepRecentTasks
	if keep < 1 {
		keep = DefaultKeepRecentTasks
	}
	if len(completed) <= keep {
		return payload
	}

	older := completed[:len(completed)-keep]
	recent := completed[len(completed)-keep:]

	summaryLimit := historySummaryLimitBytes(threshold)
	foldedSummaries := make([]string, 0, len(older))
	totalSummaryBytes := 0
	for _, turn := range older {
		s := foldTurnSummary(turn)
		foldedSummaries = append(foldedSummaries, s)
		totalSummaryBytes += len(s)
	}

	out := make([]trpcmodel.Message, 0, len(leading)+len(older)+len(payload.Messages))
	out = append(out, leading...)
	if totalSummaryBytes <= summaryLimit {
		for _, s := range foldedSummaries {
			out = append(out, trpcmodel.Message{
				Role:    trpcmodel.RoleUser,
				Content: s,
			})
		}
	} else {
		bodies := make([]string, 0, len(foldedSummaries))
		for _, s := range foldedSummaries {
			body := strings.TrimPrefix(s, foldedPrefix)
			body = strings.TrimPrefix(body, bareFoldedMarker)
			body = strings.TrimSpace(body)
			if body != "" {
				bodies = append(bodies, body)
			}
		}
		merged := bareFoldedMarker
		if len(bodies) > 0 {
			merged = capFoldedText(foldedPrefix, strings.Join(bodies, "; "), summaryLimit)
		}
		out = append(out, trpcmodel.Message{
			Role:    trpcmodel.RoleUser,
			Content: merged,
		})
	}
	for _, turn := range recent {
		out = append(out, turn...)
	}
	out = append(out, tail...)

	next := payload
	next.Messages = out
	return next
}

// turnHasFinalAssistant reports whether a turn closes with a plain assistant reply.
func turnHasFinalAssistant(turn []trpcmodel.Message) bool {
	if len(turn) == 0 {
		return false
	}
	last := turn[len(turn)-1]
	return isFinalAssistantMessage(last)
}

// isFinalAssistantMessage reports whether msg is a non-tool assistant text reply.
func isFinalAssistantMessage(msg trpcmodel.Message) bool {
	return msg.Role == trpcmodel.RoleAssistant && len(msg.ToolCalls) == 0 && strings.TrimSpace(msg.Content) != ""
}

// foldTurnSummary produces a deterministic compact summary of one completed turn.
func foldTurnSummary(turn []trpcmodel.Message) string {
	snippet := ""
	for _, msg := range turn {
		if msg.Role == trpcmodel.RoleUser {
			if s := compactSnippet(msg.Content, foldedSnippetRunes); s != "" {
				snippet = s
				break
			}
		}
	}
	if snippet == "" {
		for _, msg := range turn {
			if s := compactSnippet(msg.Content, foldedSnippetRunes); s != "" {
				snippet = s
				break
			}
		}
	}
	if snippet == "" {
		return "[folded]"
	}
	return "[folded] " + snippet
}

// rebuildFoldedPayload maps surviving projection entries back to model messages
// and concatenates leading system messages, folded history, and the in-flight tail.
func rebuildFoldedPayload(
	payload plugin.RequestPayload,
	leadingSys []trpcmodel.Message,
	entries []replay.ProjectionEntry,
	msgByKey map[event.EventID]trpcmodel.Message,
	tail []trpcmodel.Message,
	summaryLimit int,
) plugin.RequestPayload {
	foldedMsgs := make([]trpcmodel.Message, 0, len(entries))
	for _, entry := range entries {
		if orig, ok := msgByKey[entry.Key]; ok {
			if orig.Role != trpcmodel.RoleSystem {
				foldedMsgs = append(foldedMsgs, orig)
			}
			continue
		}
		msg := messageFromEntry(entry)
		if entry.Type == replay.ProjectionTypeHistorySummary && len(msg.Content) > summaryLimit {
			raw := entry.Content
			if raw == "" {
				raw = entry.Summary
			}
			msg.Content = capFoldedText(foldedPrefix, raw, summaryLimit)
		}
		foldedMsgs = append(foldedMsgs, msg)
	}
	out := make([]trpcmodel.Message, 0, len(leadingSys)+len(foldedMsgs)+len(tail))
	out = append(out, leadingSys...)
	out = append(out, foldedMsgs...)
	out = append(out, tail...)

	next := payload
	next.Messages = out
	return next
}

// historySummaryLimitBytes returns the deterministic byte ceiling for folded
// history summaries, bounded by both maxHistorySummaryBytes and the window threshold.
func historySummaryLimitBytes(threshold int) int {
	limit := maxHistorySummaryBytes
	if threshold > 0 {
		share := threshold * 3 / 4
		if share < limit {
			limit = share
		}
	}
	if limit < len(bareFoldedMarker) {
		return len(bareFoldedMarker)
	}
	return limit
}

// capFoldedText formats prefix+body within maxBytes on UTF-8 rune boundaries.
func capFoldedText(prefix, body string, maxBytes int) string {
	if maxBytes <= len(prefix) {
		return bareFoldedMarker
	}
	if len(prefix)+len(body) <= maxBytes {
		return prefix + body
	}
	return prefix + truncateUTF8Bytes(body, maxBytes-len(prefix))
}

// truncateUTF8Bytes trims s to at most maxBytes without splitting multi-byte UTF-8 runes.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	useEllipsis := maxBytes > len(ellipsis)
	budget := maxBytes
	if useEllipsis {
		budget -= len(ellipsis)
	}
	end := 0
	for end < len(s) {
		_, size := utf8.DecodeRuneInString(s[end:])
		if end+size > budget {
			break
		}
		end += size
	}
	if useEllipsis {
		return s[:end] + ellipsis
	}
	return s[:end]
}

// splitLeadingSystem separates leading system messages from conversational messages.
func splitLeadingSystem(messages []trpcmodel.Message) (leadingSys, rest []trpcmodel.Message) {
	idx := 0
	for idx < len(messages) && messages[idx].Role == trpcmodel.RoleSystem {
		idx++
	}
	if idx == 0 {
		return nil, messages
	}
	return append([]trpcmodel.Message(nil), messages[:idx]...), messages[idx:]
}

// extractInFlightTail returns the trailing messages belonging to an unclosed turn.
// Positional slicing runs only when messages starts with the exact replayed closed
// sequence ending in an assistant message; otherwise it scans backward for the last
// final assistant message so filtered or shifted histories never lose in-flight messages.
func extractInFlightTail(messages, closed []trpcmodel.Message) []trpcmodel.Message {
	if closedPrefixAligned(messages, closed) {
		return append([]trpcmodel.Message(nil), messages[len(closed):]...)
	}
	lastFinal := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if isFinalAssistantMessage(messages[i]) {
			lastFinal = i
			break
		}
	}
	if lastFinal >= 0 {
		if lastFinal+1 >= len(messages) {
			return nil
		}
		return append([]trpcmodel.Message(nil), messages[lastFinal+1:]...)
	}
	if len(messages) > 0 {
		lastRole := messages[len(messages)-1].Role
		if lastRole == trpcmodel.RoleUser || lastRole == trpcmodel.RoleTool {
			return append([]trpcmodel.Message(nil), messages...)
		}
	}
	return nil
}

// closedPrefixAligned reports whether messages begins with the exact replayed closed
// prefix and terminates that prefix with an assistant message.
func closedPrefixAligned(messages, closed []trpcmodel.Message) bool {
	if len(closed) == 0 || len(messages) < len(closed) {
		return false
	}
	if closed[len(closed)-1].Role != trpcmodel.RoleAssistant || messages[len(closed)-1].Role != trpcmodel.RoleAssistant {
		return false
	}
	for i, want := range closed {
		got := messages[i]
		if got.Role != want.Role || got.Content != want.Content || got.ToolName != want.ToolName || got.ToolID != want.ToolID || len(got.ToolCalls) != len(want.ToolCalls) {
			return false
		}
		for j := range want.ToolCalls {
			if got.ToolCalls[j].ID != want.ToolCalls[j].ID ||
				got.ToolCalls[j].Function.Name != want.ToolCalls[j].Function.Name ||
				!bytes.Equal(got.ToolCalls[j].Function.Arguments, want.ToolCalls[j].Function.Arguments) {
				return false
			}
		}
	}
	return true
}

// normalizedMessage returns the event body's message with a deterministic role fallback.
func normalizedMessage(body memory.EventBody) trpcmodel.Message {
	msg := body.Message
	if msg.Role == "" {
		msg.Role = roleOfType(body.Type)
	}
	return msg
}

// projectionEntryOf converts one committed conversational event into a replay projection entry.
func projectionEntryOf(key event.EventID, rec plugin.CommittedFact, body memory.EventBody, msg trpcmodel.Message) replay.ProjectionEntry {
	summary := body.Meta[event.MetaKeyEventSummary]
	if summary == "" {
		summary = rec.Summary
	}
	if summary == "" {
		summary = compactSnippet(msg.Content, foldedSnippetRunes)
	} else {
		summary = compactSnippet(summary, summarySnippetRunes)
	}
	if summary == "" {
		summary = body.Type
	}
	content := msg.Content
	if content == "" && len(msg.ToolCalls) > 0 {
		var b strings.Builder
		for i, tc := range msg.ToolCalls {
			if i > 0 {
				b.WriteString("; ")
			}
			b.WriteString(tc.Function.Name)
			if len(tc.Function.Arguments) > 0 {
				b.WriteByte('(')
				b.Write(tc.Function.Arguments)
				b.WriteByte(')')
			}
		}
		content = b.String()
	}
	ts := rec.Timestamp.UTC()
	if body.Timestamp > 0 {
		ts = time.UnixMilli(body.Timestamp).UTC()
	}
	entry := replay.ProjectionEntry{
		Key:     key,
		Type:    body.Type,
		Summary: summary,
		Content: content,
		Time:    ts,
	}
	if rawInputs := body.Meta[event.MetaKeyInputEvents]; rawInputs != "" {
		entry = replay.WithInputEvents(entry, rawInputs)
	}
	if body.InstanceID != "" {
		entry = replay.WithInstanceID(entry, body.InstanceID)
	}
	return entry
}

// messageFromEntry renders one surviving or folded projection entry as a model message.
func messageFromEntry(entry replay.ProjectionEntry) trpcmodel.Message {
	content := entry.Content
	if content == "" {
		content = entry.Summary
	}
	if entry.Type == replay.ProjectionTypeHistorySummary || entry.Type == replay.ProjectionTypeSegmentFold {
		content = "[folded] " + content
	}
	return trpcmodel.Message{
		Role:    roleOfType(entry.Type),
		Content: content,
	}
}

// roleOfType maps a frozen event or projection entry type to its native message role.
func roleOfType(eventType string) trpcmodel.Role {
	switch eventType {
	case event.TypeThinkingPlan, event.TypeAgentOutput:
		return trpcmodel.RoleAssistant
	case event.TypeActionCommand, event.TypeTaskSettled:
		return trpcmodel.RoleTool
	default:
		return trpcmodel.RoleUser
	}
}

// isNonConversationalFactType reports whether typ names an internal mechanism fact
// excluded from conversational fold replay.
func isNonConversationalFactType(typ string) bool {
	switch typ {
	case "compress.request",
		"compress.product",
		"checkpoint.slice",
		"tagent.task.fact",
		"delivery.settlement",
		"tagent.approval.fact",
		"tagent.approval.request",
		"file_fact",
		"final_round.request":
		return true
	default:
		return false
	}
}

// requestVolumeBytes sums the byte length of messages and dynamic system segments.
func requestVolumeBytes(payload plugin.RequestPayload) int {
	total := 0
	for _, msg := range payload.Messages {
		total += len(msg.Content) + len(msg.ToolName) + len(msg.ToolID)
		for _, tc := range msg.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	for _, seg := range payload.DynamicSystem {
		total += len(seg)
	}
	return total
}

// compactSnippet collapses whitespace and truncates text to at most maxRunes runes.
func compactSnippet(text string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	if collapsed == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return string(runes[:maxRunes]) + "..."
}

// decodeModuleParams validates compress_threshold and keep_recent_tasks and refuses unknown keys.
func decodeModuleParams(params map[string]any) (moduleParams, error) {
	out := moduleParams{
		threshold:       DefaultCompressThreshold,
		keepRecentTasks: DefaultKeepRecentTasks,
	}
	if len(params) == 0 {
		return out, nil
	}
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key != paramCompressThreshold && key != paramKeepRecentTasks {
			return moduleParams{}, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, key)
		}
	}
	for _, key := range keys {
		switch key {
		case paramCompressThreshold:
			value, err := floatParam(key, params[key])
			if err != nil {
				return moduleParams{}, err
			}
			if value <= 0 || value > 1 {
				return moduleParams{}, fmt.Errorf("%w: parameter %q=%v must be in (0, 1]", ErrInvalidParams, key, value)
			}
			out.threshold = value
			out.hasThreshold = true
		case paramKeepRecentTasks:
			value, err := intParam(key, params[key])
			if err != nil {
				return moduleParams{}, err
			}
			if value < 1 {
				return moduleParams{}, fmt.Errorf("%w: parameter %q=%d must be >= 1", ErrInvalidParams, key, value)
			}
			out.keepRecentTasks = value
			out.hasKeep = true
		}
	}
	return out, nil
}

// floatParam decodes one finite floating-point parameter without accepting booleans or strings.
func floatParam(key string, raw any) (float64, error) {
	var value float64
	switch v := raw.(type) {
	case float64:
		value = v
	case float32:
		value = float64(v)
	case int:
		value = float64(v)
	case int8:
		value = float64(v)
	case int16:
		value = float64(v)
	case int32:
		value = float64(v)
	case int64:
		value = float64(v)
	case uint:
		value = float64(v)
	case uint8:
		value = float64(v)
	case uint16:
		value = float64(v)
	case uint32:
		value = float64(v)
	case uint64:
		value = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, fmt.Errorf("%w: parameter %q expects a number: %v", ErrInvalidParams, key, err)
		}
		value = parsed
	default:
		return 0, fmt.Errorf("%w: parameter %q expects a number, got %T", ErrInvalidParams, key, raw)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("%w: parameter %q must be finite", ErrInvalidParams, key)
	}
	return value, nil
}

// intParam decodes one exact integer parameter without accepting fractional floats, booleans or strings.
func intParam(key string, raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case int8:
		return int(v), nil
	case int16:
		return int(v), nil
	case int32:
		return int(v), nil
	case int64:
		if v > math.MaxInt || v < math.MinInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case uint:
		if uint64(v) > math.MaxInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case uint8:
		return int(v), nil
	case uint16:
		return int(v), nil
	case uint32:
		return int(v), nil
	case uint64:
		if v > math.MaxInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(v), nil
	case float32:
		return integralFloat(key, float64(v))
	case float64:
		return integralFloat(key, v)
	case json.Number:
		parsed, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: parameter %q expects an integer: %v", ErrInvalidParams, key, err)
		}
		if parsed > math.MaxInt || parsed < math.MinInt {
			return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("%w: parameter %q expects an integer, got %T", ErrInvalidParams, key, raw)
	}
}

// integralFloat converts one integral finite float64 parameter to int.
func integralFloat(key string, value float64) (int, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return 0, fmt.Errorf("%w: parameter %q expects an integer", ErrInvalidParams, key)
	}
	if value < float64(math.MinInt) || (strconv.IntSize == 64 && value >= 0x1p63) || (strconv.IntSize == 32 && value > math.MaxInt) {
		return 0, fmt.Errorf("%w: parameter %q overflows an integer", ErrInvalidParams, key)
	}
	return int(value), nil
}
