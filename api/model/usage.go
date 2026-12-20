package model

import "strings"

type choiceDeltaFold struct {
	hasDelta     bool
	role         Role
	content      strings.Builder
	reasoning    strings.Builder
	reasoningSig string
	toolCalls    []ToolCall
	toolCallByID map[string]int
}

// usageFold is the single usage and body ledger of one terminal reduction. Every
// observed response deposits its usage here, while only a response carrying valid
// content may retain the body slot.
type usageFold struct {
	usage      Usage
	body       *Response
	deltaModel string
	deltas     []choiceDeltaFold
	hasDelta   bool
}

// merge adds one response's usage to the accumulated totals, including the
// generation timing durations.
func (f *usageFold) merge(resp *Response) {
	if resp == nil || resp.Usage == nil {
		return
	}
	f.usage.PromptTokens += resp.Usage.PromptTokens
	f.usage.CompletionTokens += resp.Usage.CompletionTokens
	f.usage.TotalTokens += resp.Usage.TotalTokens
	f.usage.PromptTokensDetails.CachedTokens += resp.Usage.PromptTokensDetails.CachedTokens
	f.usage.PromptTokensDetails.CacheCreationTokens += resp.Usage.PromptTokensDetails.CacheCreationTokens
	f.usage.PromptTokensDetails.CacheReadTokens += resp.Usage.PromptTokensDetails.CacheReadTokens
	f.usage.CompletionTokensDetails.ReasoningTokens += resp.Usage.CompletionTokensDetails.ReasoningTokens
	if resp.Usage.TimingInfo != nil {
		if f.usage.TimingInfo == nil {
			f.usage.TimingInfo = &TimingInfo{}
		}
		f.usage.TimingInfo.FirstTokenDuration += resp.Usage.TimingInfo.FirstTokenDuration
		f.usage.TimingInfo.ReasoningDuration += resp.Usage.TimingInfo.ReasoningDuration
	}
}

// retain keeps one response as the retained body. A response without valid
// content, such as a usage-only tail packet, cannot take the slot, so retained
// content survives every tail packet.
func (f *usageFold) retain(resp *Response) {
	if resp.IsValidContent() {
		f.body = resp
	}
}

// totals returns the accumulated usage with its timing record copied out.
func (f *usageFold) totals() Usage {
	total := f.usage
	if f.usage.TimingInfo != nil {
		timing := *f.usage.TimingInfo
		total.TimingInfo = &timing
	}
	return total
}

// retained returns the response held in the body slot, or nil when no response
// carried valid content.
func (f *usageFold) retained() *Response {
	if f.body == nil {
		return nil
	}
	if !f.hasDelta {
		return f.body
	}
	return f.mergeBody(f.body)
}

func (f *usageFold) hasAnyDelta() bool {
	return f.hasDelta
}

func (f *usageFold) accumulateDelta(resp *Response) {
	if resp == nil {
		return
	}
	if resp.Model != "" && f.deltaModel == "" {
		f.deltaModel = resp.Model
	}
	for i, ch := range resp.Choices {
		d := ch.Delta
		if d.Role == "" && d.Content == "" && d.ReasoningContent == "" && d.ReasoningSignature == "" && len(d.ToolCalls) == 0 {
			continue
		}
		idx := ch.Index
		if idx < 0 || (idx == 0 && i > 0) {
			idx = i
		}
		for len(f.deltas) <= idx {
			f.deltas = append(f.deltas, choiceDeltaFold{})
		}
		slot := &f.deltas[idx]
		slot.hasDelta = true
		f.hasDelta = true
		if d.Role != "" && slot.role == "" {
			slot.role = d.Role
		}
		if d.Content != "" {
			slot.content.WriteString(d.Content)
		}
		if d.ReasoningContent != "" {
			slot.reasoning.WriteString(d.ReasoningContent)
		}
		if d.ReasoningSignature != "" {
			slot.reasoningSig = d.ReasoningSignature
		}
		for _, tc := range d.ToolCalls {
			mergeDeltaToolCall(slot, tc)
		}
	}
}

func mergeDeltaToolCall(d *choiceDeltaFold, tc ToolCall) {
	slotIdx := -1
	switch {
	case tc.Index != nil && *tc.Index >= 0:
		slotIdx = *tc.Index
		for len(d.toolCalls) <= slotIdx {
			d.toolCalls = append(d.toolCalls, ToolCall{})
		}
	case tc.ID != "":
		if d.toolCallByID != nil {
			if pos, ok := d.toolCallByID[tc.ID]; ok {
				slotIdx = pos
			}
		}
	}
	if slotIdx < 0 {
		slotIdx = len(d.toolCalls)
		d.toolCalls = append(d.toolCalls, ToolCall{})
	}
	cur := &d.toolCalls[slotIdx]
	if tc.Index != nil {
		idxCopy := *tc.Index
		cur.Index = &idxCopy
	}
	if tc.ID != "" {
		cur.ID = tc.ID
		if d.toolCallByID == nil {
			d.toolCallByID = map[string]int{}
		}
		d.toolCallByID[tc.ID] = slotIdx
	}
	if tc.Type != "" {
		cur.Type = tc.Type
	}
	if tc.Function.Name != "" {
		if cur.Function.Name == "" {
			cur.Function.Name = tc.Function.Name
		} else if cur.Function.Name != tc.Function.Name {
			cur.Function.Name += tc.Function.Name
		}
	}
	if len(tc.Function.Arguments) > 0 {
		cur.Function.Arguments = append(cur.Function.Arguments, tc.Function.Arguments...)
	}
	if len(tc.ExtraFields) > 0 {
		if cur.ExtraFields == nil {
			cur.ExtraFields = make(map[string]any, len(tc.ExtraFields))
		}
		for k, v := range tc.ExtraFields {
			cur.ExtraFields[k] = v
		}
	}
}

func (f *usageFold) mergeBody(resp *Response) *Response {
	if !f.hasDelta {
		return resp
	}
	var out Response
	if resp != nil {
		out = *resp
	}
	if out.Model == "" {
		out.Model = f.deltaModel
	}
	maxLen := len(f.deltas)
	if resp != nil {
		for i, ch := range resp.Choices {
			idx := ch.Index
			if idx < 0 || (idx == 0 && i > 0) {
				idx = i
			}
			if idx+1 > maxLen {
				maxLen = idx + 1
			}
		}
	}
	choices := make([]Choice, maxLen)
	if resp != nil {
		for i, ch := range resp.Choices {
			idx := ch.Index
			if idx < 0 || (idx == 0 && i > 0) {
				idx = i
			}
			ch.Message.ToolCalls = cloneToolCalls(ch.Message.ToolCalls)
			ch.Delta.ToolCalls = cloneToolCalls(ch.Delta.ToolCalls)
			choices[idx] = ch
		}
	}
	for i := range f.deltas {
		d := &f.deltas[i]
		if !d.hasDelta {
			continue
		}
		choices[i].Index = i
		msg := &choices[i].Message
		if msg.Role == "" {
			if d.role != "" {
				msg.Role = d.role
			} else {
				msg.Role = RoleAssistant
			}
		}
		if msg.Content == "" && d.content.Len() > 0 {
			msg.Content = d.content.String()
		}
		if msg.ReasoningContent == "" && d.reasoning.Len() > 0 {
			msg.ReasoningContent = d.reasoning.String()
		}
		if msg.ReasoningSignature == "" && d.reasoningSig != "" {
			msg.ReasoningSignature = d.reasoningSig
		}
		if len(msg.ToolCalls) == 0 && len(d.toolCalls) > 0 {
			msg.ToolCalls = cloneToolCalls(d.toolCalls)
		}
	}
	out.Choices = choices
	return &out
}

func cloneToolCalls(in []ToolCall) []ToolCall {
	if len(in) == 0 {
		return nil
	}
	out := make([]ToolCall, len(in))
	for i, tc := range in {
		dup := tc
		if tc.Index != nil {
			idx := *tc.Index
			dup.Index = &idx
		}
		if len(tc.Function.Arguments) > 0 {
			dup.Function.Arguments = append([]byte(nil), tc.Function.Arguments...)
		}
		if len(tc.ExtraFields) > 0 {
			dup.ExtraFields = make(map[string]any, len(tc.ExtraFields))
			for k, v := range tc.ExtraFields {
				dup.ExtraFields[k] = v
			}
		}
		out[i] = dup
	}
	return out
}
