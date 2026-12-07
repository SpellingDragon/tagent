// 契约: docs/FACT-VOCABULARY.md#families
//
// The framework checkpoint family: one fact carrying every recoverable state
// slice of the runtime, stated at one partition-sequence cut. A checkpoint is
// the framework's own fact and never material of a session chain, so it names
// no message the model reads and carries the state of every consumer that
// delegated its state to the framework beside the offset that state corresponds
// to. One family, one offset semantics: the recovery of any consumer is "read
// the newest checkpoint, restore the slices, replay the facts past the offset".
package event

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// TypeCheckpoint is the frozen type of a framework checkpoint fact.
const TypeCheckpoint = "checkpoint"

// CheckpointVersion is the payload layout version of a checkpoint fact: a
// payload of another version is refused by name, because restoring state under a
// layout the reader does not know would invent the slices it cannot read. The
// second layout states each slice's read dependencies beside its payload
// (CheckpointSlice.RequiredFacts); a first-layout payload states no such field
// and is refused rather than read as a cut whose consumers declare no
// dependency.
const CheckpointVersion = 2

// CheckpointOffset is the partition-sequence watermark one checkpoint covers:
// for every partition, the sequence slot the partition had committed when the
// cut was taken. It is the partition sequence the landing path numbers commits
// with, never a process-local counter: a process-local number is neither
// monotonic across restarts nor comparable between partitions, so it can never
// stand for "everything up to here is covered".
type CheckpointOffset map[int]int64

// CheckpointSlice is the recoverable state one registered consumer delegated to
// the framework: the consumer name it is keyed by beside the consumer's own
// payload. The payload is the consumer's business — the fact family carries the
// name and the bytes, never a structure a reader of the fact could interpret as
// state of its own.
//
// RequiredFacts is the second half of one consumer's material: the committed
// facts its restore still reads back, by identity. The framework carries the
// list without interpreting it — the holder derives it from the state it saved,
// and no reader of the fact parses the payload to answer what the consumer owes
// — so the retention of a session reads which of its events a consumer still
// needs instead of keeping every event a consumer ever folded.
type CheckpointSlice struct {
	// Name is the consumer name the slice is keyed by.
	Name string `json:"name"`
	// Payload is the consumer's own recoverable state, as JSON.
	Payload json.RawMessage `json:"payload"`
	// RequiredFacts names the committed facts restoring this payload reads back,
	// one identity each, in identity order, so a cut renders the same bytes for
	// the same state. A fact the chain states no entry for is a restore the
	// consumer refuses by name rather than one it completes beside missing state.
	RequiredFacts []EventID `json:"required_facts,omitempty"`
}

// Checkpoint is one framework checkpoint fact: the content-addressed identity,
// the cut it states and the state slices restored from it. The writing moment is
// the commit stamp of the fact, so it is not stated twice.
type Checkpoint struct {
	// Key is the fact key the checkpoint commits under: a framework cut names the
	// partition it was filed in beside the sequence slot it was taken at, and a
	// session cut names the content identity of that cut (see CheckpointSessionKey).
	// A framework cut's slot advances with every landing of its partition, and a
	// session cut is addressed over the chain and state it states, so no two cuts of
	// the runtime name one key.
	Key string
	// ID is the content-addressed identity of the checkpoint: two cuts stating
	// the same state answer the same identity.
	ID EventID
	// Offset is the partition-sequence watermark the state corresponds to.
	Offset CheckpointOffset
	// Slices is the state of every registered consumer, in registration order.
	Slices []CheckpointSlice
}

// CheckpointKey is the fact key one checkpoint is filed under:
// `checkpoint:<partition>:<partitionSeq>`, the partition the cut is filed in
// beside the sequence slot that partition advanced to. The key is the global
// identity of the fact, so it names the partition as well as the slot: every
// partition numbers its own commits, two partitions stand at one slot, and a key
// naming the slot alone names one fact twice as soon as the owner moves between
// them. The family is read back by the frozen event type, never by this spelling.
func CheckpointKey(partition int, seq int64) string {
	return checkpointKeyPrefix + strconv.Itoa(partition) + ":" + strconv.FormatInt(seq, 10)
}

// checkpointKeyPrefix marks a checkpoint fact key: the family is read back by
// the frozen event type and never by a key's spelling.
const checkpointKeyPrefix = "checkpoint:"

// checkpointSessionKeyPrefix marks the fact key of a session cut: one checkpoint
// states one chain, and the key is the content identity of that cut rather than a
// position in any sequence (see CheckpointSessionKey).
const checkpointSessionKeyPrefix = checkpointKeyPrefix + "session:"

// checkpointSessionKeyContent is the content one session cut's key is addressed
// over: the payload layout version, the chain the cut states, the watermark that
// chain stands at and the slices. The address is part of the content because a
// checkpoint payload states no owner — the owner travels on the fact — so the state
// alone does not say which chain it was stated for: two sessions of one agent
// stating the same slices at one watermark are two cuts of two chains.
type checkpointSessionKeyContent struct {
	Version int               `json:"version"`
	Agent   AgentID           `json:"agent"`
	Session SessionID         `json:"session"`
	Offset  CheckpointOffset  `json:"offset"`
	Slices  []CheckpointSlice `json:"slices"`
}

// CheckpointSessionKey answers the fact key one session cut is filed under: the
// content identity of the cut — its owner beside the watermark and the slices —
// never the partition slot the cut was taken at. A sequence slot is a position
// inside one chain's log, so it names no fact across chains: two sessions of one
// agent that stand at one slot file two facts of their own instead of overwriting
// one another, and a cut re-stating the state a filed cut of its chain already
// states keeps that cut's key.
//
// The checkpoint payload carries its own identity (see CheckpointFor), which names
// the state; this key names the fact, which is that state of one chain.
func CheckpointSessionKey(owner Address, offset CheckpointOffset, slices []CheckpointSlice) (EventID, error) {
	body, err := json.Marshal(checkpointSessionKeyContent{
		Version: CheckpointVersion,
		Agent:   owner.AgentID,
		Session: owner.SessionID,
		Offset:  offset,
		Slices:  slices,
	})
	if err != nil {
		return "", fmt.Errorf("event: render the session checkpoint key: %w", err)
	}
	sum := sha256.Sum256(body)
	return EventID(checkpointSessionKeyPrefix + hex.EncodeToString(sum[:8])), nil
}

// CheckpointPayload is the payload layout of one checkpoint fact: the layout
// version, the identity the payload content-addresses to, the cut and the state
// slices — Projection, Delivery, Mailbox and Tasks — in registration order.
type CheckpointPayload struct {
	Version int               `json:"version"`
	ID      EventID           `json:"id"`
	Offset  CheckpointOffset  `json:"offset"`
	Slices  []CheckpointSlice `json:"slices"`
}

// CheckpointFor returns the checkpoint fact for one cut: the identity is
// content-addressed over the layout version, the offset and the slices, so a
// cut that states the very state a filed checkpoint already states keeps one
// identity instead of stating a second copy of it.
func CheckpointFor(offset CheckpointOffset, slices []CheckpointSlice) (Checkpoint, error) {
	body, err := json.Marshal(CheckpointPayload{Version: CheckpointVersion, Offset: offset, Slices: slices})
	if err != nil {
		return Checkpoint{}, fmt.Errorf("event: render the checkpoint payload: %w", err)
	}
	sum := sha256.Sum256(body)
	return Checkpoint{
		ID:     EventID("ckp-" + hex.EncodeToString(sum[:8])),
		Offset: offset,
		Slices: slices,
	}, nil
}

// CheckpointPayloadOf renders the canonical payload bytes of one checkpoint: the
// cut, the identity and the slices exactly as the identity was content-addressed
// over them.
func CheckpointPayloadOf(c Checkpoint) ([]byte, error) {
	return json.Marshal(CheckpointPayload{Version: CheckpointVersion, ID: c.ID, Offset: c.Offset, Slices: c.Slices})
}

// CheckpointOf reads one committed fact back as the checkpoint it carries, and
// reports whether the fact states one. A fact of another frozen type, a payload
// of another layout version, and a payload whose stated offset and slices do not
// content-address to the identity it states all answer no checkpoint: state is
// restored from the one payload that states it, and a payload that states other
// state under that identity is refused rather than restored as if it were its
// own.
func CheckpointOf(evt Event) (Checkpoint, bool) {
	if evt.Type != TypeCheckpoint {
		return Checkpoint{}, false
	}
	var wire CheckpointPayload
	if err := json.Unmarshal([]byte(evt.Message.Content), &wire); err != nil {
		return Checkpoint{}, false
	}
	if wire.Version != CheckpointVersion {
		return Checkpoint{}, false
	}
	stated, err := CheckpointFor(wire.Offset, wire.Slices)
	if err != nil || stated.ID != wire.ID {
		return Checkpoint{}, false
	}
	stated.Key = string(evt.Key)
	return stated, true
}

// FactKey returns the checkpoint's identity as a fact key: the partition and the
// sequence slot the checkpoint commits under.
//
// 契约: docs/FACT-VOCABULARY.md#families
func (c Checkpoint) FactKey() string { return c.Key }

// FactType returns the frozen type a checkpoint is read as.
func (c Checkpoint) FactType() string { return TypeCheckpoint }

// CheckpointSliceNames reports the names of the slices one checkpoint carries,
// sorted, so a reader that only needs to know what a checkpoint covers answers
// without decoding the state of every consumer.
func (c Checkpoint) CheckpointSliceNames() []string {
	names := make([]string, 0, len(c.Slices))
	for _, slice := range c.Slices {
		names = append(names, slice.Name)
	}
	sort.Strings(names)
	return names
}

// MetaEntries states the two metadata entries one checkpoint fact carries from
// the cut it was taken at: the partition-sequence watermark and the slice names,
// both sorted so the fact renders the same text for the same coverage.
func (c Checkpoint) MetaEntries() map[string]string {
	return map[string]string{
		MetaKeyCheckpointOffset: c.Offset.String(),
		MetaKeyCheckpointSlices: strings.Join(c.CheckpointSliceNames(), checkpointNameSeparator),
	}
}

// String renders one watermark as the sorted partition:seq pairs.
func (o CheckpointOffset) String() string {
	partitions := make([]int, 0, len(o))
	for partition := range o {
		partitions = append(partitions, partition)
	}
	sort.Ints(partitions)
	parts := make([]string, 0, len(partitions))
	for _, partition := range partitions {
		parts = append(parts, fmt.Sprintf("%d:%d", partition, o[partition]))
	}
	return strings.Join(parts, checkpointPairSeparator)
}

// parseCheckpointOffset reads one rendered watermark back: the sorted
// partition:seq pairs the metadata entry states.
func parseCheckpointOffset(rendered string) (CheckpointOffset, bool) {
	if rendered == "" {
		return CheckpointOffset{}, false
	}
	offset := CheckpointOffset{}
	for _, pair := range strings.Split(rendered, checkpointPairSeparator) {
		partition, seq, found := strings.Cut(pair, ":")
		if !found {
			return nil, false
		}
		at, err := strconv.Atoi(partition)
		if err != nil {
			return nil, false
		}
		value, err := strconv.ParseInt(seq, 10, 64)
		if err != nil {
			return nil, false
		}
		offset[at] = value
	}
	return offset, true
}

// checkpointPairSeparator and checkpointNameSeparator separate the entries of
// the two rendered metadata fields: neither a partition number nor a consumer
// name carries either, so both lists read back in their own order.
const (
	checkpointPairSeparator = ","
	checkpointNameSeparator = ","
)

// A framework checkpoint is a fact.
var _ Fact = Checkpoint{}
