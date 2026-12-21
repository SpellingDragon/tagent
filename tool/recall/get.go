// The exact read tool of the recall surface: one event key is read from the
// durable fact reader and sliced safely in memory over its stored body bytes.
package recall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/SpellingDragon/tagent/api/event"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// getArgs is the declared argument shape of one exact read: the key to read,
// the resume byte offset, and the byte limit for the returned segment.
type getArgs struct {
	// Key is the ticket or key of the event to read.
	Key string `json:"key"`
	// Offset is the byte position the segment starts at.
	Offset int64 `json:"offset"`
	// MaxBytes bounds the bytes this read answers with.
	MaxBytes int64 `json:"max_bytes"`
}

// getAnswer is the answer of one exact read: one bounded segment sliced from
// the stored event body beside its total length and truncation flag, or the
// named reason no text came back.
type getAnswer struct {
	// Tool is the name of the tool that answered.
	Tool string `json:"tool"`
	// Key is the event the call named, in its canonical form.
	Key event.EventID `json:"key"`
	// Found reports that the read served text for the key.
	Found bool `json:"found"`
	// Reason is why no text came back, empty when Found is true.
	Reason string `json:"reason,omitempty"`
	// Type is the frozen event type of the event.
	Type string `json:"type,omitempty"`
	// Summary is the stored summary of the event.
	Summary string `json:"summary,omitempty"`
	// Time is the event time in Unix milliseconds.
	Time int64 `json:"time,omitempty"`
	// Partition is retained for wire compatibility.
	Partition int `json:"partition,omitempty"`
	// Body is the segment of the stored event body this read served.
	Body string `json:"body,omitempty"`
	// Offset is the byte position this segment started at.
	Offset int64 `json:"offset,omitempty"`
	// Next is the byte position the segment after this one resumes from.
	Next int64 `json:"next,omitempty"`
	// TotalLen is the total byte length of the stored event body.
	TotalLen int64 `json:"total_len"`
	// Truncated reports that bytes remain after this segment.
	Truncated bool `json:"truncated"`
	// EOF reports that this segment reached the end of the stored body.
	EOF bool `json:"eof,omitempty"`
}

// getTool is the model-facing exact read tool.
type getTool struct{ base }

// Declaration reports the exact read tool's declaration.
func (t *getTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{
		Name: GetToolName,
		Description: "按事件键取回落盘正文：手里已有事件键（卡片行里的 [evt_…] 票据）时用它，比语义检索精确。" +
			"返回该事件存储正文的一段原文、总字节长度、是否截断、下一段的续读位置与是否读到底。" +
			"键不存在或不在授予范围内时如实标出 missing/out_of_scope，正文损坏则具名报错，不补、不猜。",
		InputSchema: &trpctool.Schema{
			Type: "object",
			Properties: map[string]*trpctool.Schema{
				"key": {
					Type:        "string",
					Description: "事件键：[evt_KEY|type]、evt_KEY 或裸键三种写法都接受；也可直接贴材料里的整行，行内票据会被取出",
				},
				"offset": {
					Type:        "integer",
					Description: "续读起点（字节），缺省从头开始",
				},
				"max_bytes": {
					Type:        "integer",
					Description: "本次返回的字节上限，缺省 8KiB，最大 32KiB",
				},
			},
			Required: []string{"key"},
		},
	}
}

// Call decodes getArgs strictly, reads one event once through FactReader.Get
// inside the granted agent allowlist, and slices its stored body in memory.
// Missing or unauthorized keys return their named reason; archive and decode
// errors propagate unchanged.
func (t *getTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	if t.reads.Facts == nil {
		return nil, unwired(GetToolName)
	}
	args, err := decodeGetArgs(jsonArgs)
	if err != nil {
		return nil, fmt.Errorf("%s: malformed arguments: %w", GetToolName, err)
	}
	if args.Offset < 0 {
		return nil, fmt.Errorf("%s: negative offset %d", GetToolName, args.Offset)
	}
	key, err := parseKey(args.Key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", GetToolName, err)
	}
	answer := getAnswer{Tool: GetToolName, Key: key}
	hit, held, outOfScope, err := t.lookupEvent(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", GetToolName, err)
	}
	if !held {
		if outOfScope {
			answer.Reason = reasonOutOfScope
		} else {
			answer.Reason = reasonMissing
		}
		return encode(GetToolName, answer)
	}
	reference := hit.reference()
	bodySlice, next, eof := sliceBody(hit.rawBody, args.Offset, clampRead(args.MaxBytes))
	answer.Type, answer.Summary = reference.Type, reference.Summary
	answer.Time, answer.Partition = reference.Timestamp, reference.PartitionID
	answer.Found = true
	answer.Body = string(bodySlice)
	answer.Offset = args.Offset
	answer.Next = next
	answer.TotalLen = int64(len(hit.rawBody))
	answer.EOF = eof
	answer.Truncated = !eof
	return encode(GetToolName, answer)
}

// decodeGetArgs rejects unknown fields and trailing JSON tokens.
func decodeGetArgs(jsonArgs []byte) (getArgs, error) {
	var args getArgs
	dec := json.NewDecoder(bytes.NewReader(jsonArgs))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return getArgs{}, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return getArgs{}, fmt.Errorf("unexpected trailing JSON value")
		}
		return getArgs{}, err
	}
	return args, nil
}

// sliceBody returns one overflow-safe byte window from raw beside its resume
// offset and EOF flag.
func sliceBody(raw []byte, offset, limit int64) ([]byte, int64, bool) {
	total := int64(len(raw))
	if offset >= total {
		return nil, total, true
	}
	end := total
	if limit < total-offset {
		end = offset + limit
	}
	return raw[offset:end], end, end >= total
}

// clampRead resolves the byte bound one read runs under: the default when it
// names none, and the ceiling when it names more than one read may serve.
func clampRead(limit int64) int64 {
	switch {
	case limit <= 0:
		return defaultReadBytes
	case limit > maxReadBytes:
		return maxReadBytes
	default:
		return limit
	}
}
