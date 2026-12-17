package rl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
)

// FactReader is the read-only face of the fact chain the exporter consumes: the
// facts one session committed, in the order they committed. The face carries no
// write method at all, so an export can never move the chain it reads.
//
// The assembled runtime answers this face through Run.DurableFactReader, which
// reports the durable facts as they committed rather than a reconstruction of
// them.
// The fact reader holds two rules: it reports the facts as they committed, in
// commit order, and it does not reconstruct or re-classify a fact on the way out.
type FactReader interface {
	// SessionFacts reports the facts one session committed, in commit order. The
	// context bounds the read. A cancellation, timeout or storage failure is
	// returned unchanged with no partial chain.
	SessionFacts(ctx context.Context, addr event.Address) ([]event.Event, error)
}

// ErrExportReaderMissing and the other named errors of the chain export: each
// names the way an export was refused, so a caller routes it by name.
var (
	// ErrExportReaderMissing reports an exporter built beside no fact reader: a
	// chain is never invented for an export.
	ErrExportReaderMissing = errors.New("rl: the chain exporter was built beside no fact reader")
	// ErrExportLimit reports a negative sample limit: a negative bound is
	// refused rather than read as unlimited.
	ErrExportLimit = errors.New("rl: the chain export limit is negative")
	// ErrSampleWriterMissing reports a sample write offered to no writer.
	ErrSampleWriterMissing = errors.New("rl: the SFT sample writer is missing")
)

// ExportOptions narrows one export to the sessions it reads and the number of
// rows it emits.
//
// The session list is the export's whole read scope: an empty list exports
// nothing rather than scanning every session the reader holds, and a repeated
// session is read once.
type ExportOptions struct {
	// SessionIDs names the sessions whose chains are read, in the order the
	// export visits them. An empty list exports no sample.
	SessionIDs []event.SessionID
	// Limit bounds the number of sample rows written; zero leaves the export
	// unbounded and a negative bound is refused.
	Limit int
}

// SFTSample is one supervised fine-tuning row assembled from the chain: the
// input one turn presented, the label the assistant produced for it, and the
// episode and turn the row belongs to.
//
// A row is one turn of one episode: the turn number starts at one inside each
// episode, and the row names the session whose chain carried the input.
type SFTSample struct {
	// SessionID names the session the turn's input committed on.
	SessionID string `json:"session_id"`
	// Turn is the one-based turn number inside the episode.
	Turn int `json:"turn"`
	// Input is the text the turn's own input events presented, in the order the
	// output consumed them.
	Input string `json:"input"`
	// Label is the text the assistant output that consumed the inputs produced.
	Label string `json:"label"`
	// EpisodeID names the episode the turn belongs to; it is empty for a turn
	// whose facts name no episode boundary.
	EpisodeID string `json:"episode_id,omitempty"`
	// Inputs names the inputs of a turn that presented more than one, each beside
	// the source it came from: Input is then a rendering of several, and the row
	// keeps the per-input attribution beside it. A turn that presented one input
	// names none, because that input's text is Input itself.
	Inputs []SFTInput `json:"inputs,omitempty"`
}

// SFTInput is one input a batched turn presented, beside the source it came
// from: two inputs of different sources enter one request, so a row that carries
// both keeps each one's own origin instead of reading them as one anonymous
// block of text.
type SFTInput struct {
	// Agent is the agent of the address the input fact came from.
	Agent string `json:"agent"`
	// Session is the session of that address.
	Session string `json:"session"`
	// Text is the text the input presented, as the fact carries it.
	Text string `json:"text"`
}

// ChainExporter assembles SFT sample rows from the fact chain of sessions:
// one row per turn — the input the request presented (projection entry texts)
// and the label the assistant produced. It reads the chain, derives nothing,
// and never touches the production path.
//
// The chain exporter holds three rules: it reads the chain through the
// read-only fact face and writes nothing back; it pairs one turn's inputs with
// the assistant output that consumed them, by the input identities that output
// recorded rather than by invocation or chain order; and it invents no sample
// for a turn that consumed no input or produced no assistant output.
// ChainExporter assembles SFT sample rows from the fact chain of sessions. It
// holds the read-only fact face and keeps no state of its own, so one exporter
// may export the same chain again and again without moving it.
type ChainExporter struct {
	facts FactReader
}

// NewChainExporter returns the exporter reading the chain through facts.
func NewChainExporter(facts FactReader) *ChainExporter {
	return &ChainExporter{facts: facts}
}

// chainTurn is the pairing unit of one export: the input events one agent output
// consumed and the label it produced, on one session of one episode.
type chainTurn struct {
	episode event.EpisodeID
	session event.SessionID
	inputs  []chainInputFact
	label   []string
}

// chainInputFact is one input fact a turn may consume: the identity an output
// names it by, the source it came from and the text it presented.
type chainInputFact struct {
	key     event.EventID
	source  event.Address
	episode event.EpisodeID
	text    string
}

// Export assembles the SFT sample rows of the named sessions: it reads each
// session's chain in commit order and pairs every agent output with the inputs
// that output consumed — the input identities its fact carries in
// event.MetaKeyInputEvents — so a batch that mixed sources lands in one row while
// an input no output carried produces none and stays in the segment in progress.
// The pairing never keys on invocation identity: two inputs of different
// invocations enter one row, and one output of a third invocation answers both.
//
// An output beside no readable relation pairs positionally — every input
// committed ahead of it that no earlier output consumed — so a chain recorded
// without the relation exports as it always did rather than losing its inputs.
// A turn that consumed no input or produced no assistant output is skipped
// rather than filled with an invented side. The limit bounds the rows emitted,
// never the pairing. A reader failure ends the export and is returned unchanged;
// no partial sample set is reported.
func (e *ChainExporter) Export(ctx context.Context, opts ExportOptions) ([]SFTSample, error) {
	if e == nil || e.facts == nil {
		return nil, ErrExportReaderMissing
	}
	if opts.Limit < 0 {
		return nil, ErrExportLimit
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	turns := make([]*chainTurn, 0)
	visited := make(map[event.SessionID]bool, len(opts.SessionIDs))
	for _, sessionID := range opts.SessionIDs {
		if sessionID == "" || visited[sessionID] {
			continue
		}
		visited[sessionID] = true
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		facts, err := e.facts.SessionFacts(ctx, event.Address{SessionID: sessionID})
		if err != nil {
			return nil, err
		}
		var pending []chainInputFact
		for _, fact := range facts {
			switch fact.Type {
			case event.TypeExternalInput:
				if fact.Message.Content == "" {
					continue
				}
				pending = append(pending, chainInputFact{
					key:     fact.Key,
					source:  fact.Source,
					episode: fact.EpisodeID,
					text:    fact.Message.Content,
				})
			case event.TypeAgentOutput:
				consumed, held := consumedInputsOf(fact)
				taken := make([]chainInputFact, 0, len(pending))
				carried := make([]chainInputFact, 0, len(pending))
				if held {
					keyed := make(map[event.EventID]chainInputFact, len(pending))
					for _, input := range pending {
						if input.key != "" {
							keyed[input.key] = input
						}
					}
					named := make(map[event.EventID]bool, len(consumed))
					for _, key := range consumed {
						input, found := keyed[key]
						if !found || named[key] {
							continue
						}
						named[key] = true
						taken = append(taken, input)
					}
					for _, input := range pending {
						if input.key == "" || !named[input.key] {
							carried = append(carried, input)
						}
					}
				} else {
					taken, carried = pending, nil
				}
				pending = carried
				episode := fact.EpisodeID
				if len(taken) > 0 {
					episode = taken[0].episode
				}
				turns = append(turns, &chainTurn{
					episode: episode,
					session: sessionID,
					inputs:  taken,
					label:   appendText(nil, fact.Message.Content),
				})
			}
		}
	}
	samples := make([]SFTSample, 0, len(turns))
	turnNumbers := make(map[event.EpisodeID]int)
	for _, turn := range turns {
		if len(turn.inputs) == 0 || len(turn.label) == 0 {
			continue
		}
		if opts.Limit > 0 && len(samples) >= opts.Limit {
			break
		}
		turnNumbers[turn.episode]++
		samples = append(samples, SFTSample{
			SessionID: string(turn.session),
			Turn:      turnNumbers[turn.episode],
			Input:     strings.Join(turn.inputTexts(), "\n"),
			Label:     strings.Join(turn.label, "\n"),
			EpisodeID: string(turn.episode),
			Inputs:    turn.batchedInputs(),
		})
	}
	return samples, nil
}

// inputTexts reports the texts the turn's inputs presented, in the order the
// output consumed them.
func (t *chainTurn) inputTexts() []string {
	texts := make([]string, 0, len(t.inputs))
	for _, input := range t.inputs {
		texts = append(texts, input.text)
	}
	return texts
}

// batchedInputs reports the per-input attribution of a turn that presented more
// than one input, each beside the source it came from; a turn that presented one
// input keeps its text in the row's Input alone.
func (t *chainTurn) batchedInputs() []SFTInput {
	if len(t.inputs) < 2 {
		return nil
	}
	inputs := make([]SFTInput, 0, len(t.inputs))
	for _, one := range t.inputs {
		inputs = append(inputs, SFTInput{
			Agent:   string(one.source.AgentID),
			Session: string(one.source.SessionID),
			Text:    one.text,
		})
	}
	return inputs
}

// consumedInputsOf reads the consumption relation one agent output carries: the
// input fact identities it actually consumed, in the order the request presented
// them, as event.MetaKeyInputEvents records them. A relation naming no identity —
// absent, unreadable, empty after the empty and repeated identities are dropped —
// is no relation at all and answers unheld, so the caller pairs positionally
// rather than reading every input as consumed.
func consumedInputsOf(fact event.Event) ([]event.EventID, bool) {
	raw := fact.Meta[event.MetaKeyInputEvents]
	if raw == "" {
		return nil, false
	}
	var decoded []event.EventID
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, false
	}
	consumed := make([]event.EventID, 0, len(decoded))
	seen := make(map[event.EventID]bool, len(decoded))
	for _, key := range decoded {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		consumed = append(consumed, key)
	}
	if len(consumed) == 0 {
		return nil, false
	}
	return consumed, true
}

// appendText appends one non-empty text to the side of a turn; an empty content
// contributes nothing and never stands as a side of its own.
func appendText(texts []string, content string) []string {
	if content == "" {
		return texts
	}
	return append(texts, content)
}

// WriteSamples writes the sample rows as JSONL: one encoded sample per line, in
// the order they were assembled. An empty sample set writes nothing, and a
// write that fails is reported by name rather than counted as written.
func WriteSamples(w io.Writer, samples []SFTSample) error {
	if w == nil {
		return ErrSampleWriterMissing
	}
	for i, sample := range samples {
		line, err := json.Marshal(sample)
		if err != nil {
			return fmt.Errorf("rl: encode SFT sample %d: %w", i, err)
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("rl: write SFT sample %d: %w", i, err)
		}
	}
	return nil
}
