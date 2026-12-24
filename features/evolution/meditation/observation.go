package meditation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// LineageReflection is the trigger-source stamp a reflection input carries: the
// reflection turn's own lineage, which is self-managed traffic, so an agent's own
// reflection never makes it reflect on itself again.
const LineageReflection = "meditation"

const (
	// DefaultObservationPageLimit bounds one pass over the observed face; a face
	// with a longer backlog reports the bound instead of growing the pass.
	DefaultObservationPageLimit = 1000
	// DefaultDigestFactLimit bounds how many hydrated facts one digest lists.
	DefaultDigestFactLimit = 8
)

// ErrObservedFaceUnwired reports a pass attempted while the read face of the
// observed fact chain is not wired. The reflection gate stays closed: the fact
// chain is the only data face of the freshness judgment.
var ErrObservedFaceUnwired = errors.New("evolution: the observed fact-chain read face is not wired")

// ErrWatermarkSourceUnwired reports a tick attempted while the execution
// watermark has no source. The gate stays closed instead of reading a fresh
// default.
var ErrWatermarkSourceUnwired = errors.New("evolution: the execution watermark source is not wired")

// ObservedFacts is the scoped read-only fact face the reflection judgment runs on.
type ObservedFacts = plugin.ScopedFactReader

// PartitionActivity is one observed agent namespace's tally in a pass.
type PartitionActivity struct {
	// Name is the exact authorized agent namespace name.
	Name string
	// References counts this namespace's entries in the scanned window.
	References int
	// External counts hydrated facts the freshness policy reads as new material.
	External int
	// SelfManaged counts hydrated facts the freshness policy reads as
	// self-managed, unknown attribution included.
	SelfManaged int
}

// FactIdentity is which fact a pass read and where it was filed: the canonical
// identity the fact committed under and the namespace name it was filed as.
type FactIdentity struct {
	// Key is the canonical identity of the fact.
	Key event.EventID
	// Partition is the namespace name the fact was filed under.
	Partition string
}

// FactContent is what a fact recorded: its frozen type, its stored summary and the
// moment it was recorded.
type FactContent struct {
	// Type is the frozen event type of the fact.
	Type string
	// Summary is the stored summary of the fact.
	Summary string
	// Timestamp is the moment the fact was recorded.
	Timestamp time.Time
}

// FactAttribution is whose traffic a fact is: the trigger-source stamp it carries
// and the derivation of that stamp.
type FactAttribution struct {
	// Lineage is the trigger-source stamp the fact carries; empty means the fact
	// carries none.
	Lineage string
	// SelfManaged reports the lineage derivation of this fact.
	SelfManaged bool
}

// ScannedFact is one hydrated fact of a pass, kept in the deterministic order the
// pass read it.
type ScannedFact struct {
	// Identity is the fact and the partition it was filed under.
	Identity FactIdentity
	// Content is what the fact recorded.
	Content FactContent
	// Attribution is whose traffic the fact is.
	Attribution FactAttribution

	// body is the committed body of the fact, bounded for the material
	// section of the reflection input; it never enters the digest summary.
	body string
	// request reports an explicit reflection request carried by the fact.
	request bool
	// negative reports feedback the domain reads as negative.
	negative bool
}

// ScanCounts is the accounting of one pass: the reference page it read, how many
// facts it hydrated, and the references that yielded no freshness evidence.
type ScanCounts struct {
	// ReferenceTotal is the size of the reference page the pass read.
	ReferenceTotal int
	// HydratedTotal is the number of facts the pass hydrated.
	HydratedTotal int
	// Unreadable counts references the pass could not hydrate; an unreadable fact
	// is never counted as freshness.
	Unreadable int
	// UnknownLineage counts hydrated facts that carry no trigger-source stamp.
	UnknownLineage int
	// Foreign counts hydrated facts filed under a partition outside the observed
	// face; such a fact is never counted as freshness either.
	Foreign int
}

// ScanVerdict is what the freshness judgment read off one pass: whether the face
// holds a fact newer than the watermark that the freshness policy reads as new
// material, and that fact.
type ScanVerdict struct {
	// Novelty reports whether the face holds a fact newer than the watermark that
	// the freshness policy reads as new material.
	Novelty bool
	// Recent is the newest fact the freshness policy reads as new material, when
	// the pass found one.
	Recent *ScannedFact
}

// ObservationScan is the bounded evidence of one pass over the observed face: the
// watermark the window opened at, the per-partition tallies, the hydrated sample,
// the accounting of that read and the verdict the freshness judgment read from it.
//
// The evidence is kept so the digest renders from this pass and never reads the
// fact chain a second time.
type ObservationScan struct {
	// Watermark is the execution watermark the window opened after.
	Watermark time.Time
	// Partitions holds one tally line per observed partition, in declared order.
	Partitions []PartitionActivity
	// Facts is the hydrated sample in read order, bounded by the pass's fact limit.
	Facts []ScannedFact
	// Counts is the accounting of the read.
	Counts ScanCounts
	// Verdict is what the freshness judgment read from this pass.
	Verdict ScanVerdict

	// negatives holds the negative feedback the pass found, in page order. It
	// is rendered before the ordinary facts and never counted twice when the
	// ordinary walk hydrates the same facts.
	negatives []ScannedFact
}

// ObservationScanRequest is the window and bounds of one pass over the observed
// face.
type ObservationScanRequest struct {
	// Since is the execution watermark the window opens strictly after; the zero
	// value opens the window at the epoch.
	Since time.Time
	// PageLimit bounds the reference page; zero runs the default bound.
	PageLimit int
	// FactLimit bounds the hydrated sample; zero runs the default bound.
	FactLimit int
}

type scopedRecord struct {
	agent event.AgentID
	addr  event.Address
	fact  plugin.CommittedFact
}

// observe runs one pass over the authorized agent namespaces via ScopedFactReader:
// it lists authorized sessions per namespace, excludes reflectionAddr, scans the
// full window strictly newer than watermark, sorts newest-first before bounding
// by pageLimit, prioritizes negative feedback, and tallies the bounded sample.
func observe(ctx context.Context, scope ReflectionScope, reflectionAddr event.Address, facts ObservedFacts, req ObservationScanRequest) (*ObservationScan, error) {
	if facts == nil {
		return nil, ErrObservedFaceUnwired
	}
	pageLimit := req.PageLimit
	if pageLimit <= 0 {
		pageLimit = DefaultObservationPageLimit
	}
	factLimit := req.FactLimit
	if factLimit <= 0 {
		factLimit = DefaultDigestFactLimit
	}
	scan := &ObservationScan{Watermark: req.Since, Partitions: make([]PartitionActivity, 0, len(scope.Names))}
	for _, name := range scope.Names {
		scan.Partitions = append(scan.Partitions, PartitionActivity{Name: string(name)})
	}
	var collected []scopedRecord
	seenSessions := make(map[event.Address]bool)
	for _, agentID := range scope.Names {
		sessions, err := facts.ListSessions(ctx, agentID)
		if err != nil {
			return nil, fmt.Errorf("evolution: list sessions for %q: %w", agentID, err)
		}
		sort.SliceStable(sessions, func(i, j int) bool {
			return sessions[i].SessionID < sessions[j].SessionID
		})
		for _, addr := range sessions {
			if !addr.IsComplete() || addr.AgentID != agentID {
				scan.Counts.Foreign++
				continue
			}
			if !reflectionAddr.IsZero() && addr == reflectionAddr {
				continue
			}
			if seenSessions[addr] {
				continue
			}
			seenSessions[addr] = true
			records, err := facts.Scan(ctx, addr, plugin.FactFilter{
				Since: req.Since,
			})
			if err != nil {
				return nil, fmt.Errorf("evolution: scan observed session %s/%s: %w", addr.AgentID, addr.SessionID, err)
			}
			for _, rec := range records {
				if !scan.Watermark.IsZero() && !rec.Timestamp.After(scan.Watermark) {
					continue
				}
				if rec.Meta[event.MetaKeyDeliverySilent] == "1" {
					continue
				}
				collected = append(collected, scopedRecord{agent: agentID, addr: addr, fact: rec})
			}
		}
	}
	sort.SliceStable(collected, func(i, j int) bool {
		if !collected[i].fact.Timestamp.Equal(collected[j].fact.Timestamp) {
			return collected[i].fact.Timestamp.After(collected[j].fact.Timestamp)
		}
		if collected[i].fact.Seq != collected[j].fact.Seq {
			return collected[i].fact.Seq > collected[j].fact.Seq
		}
		return collected[i].fact.ID > collected[j].fact.ID
	})
	if len(collected) > pageLimit {
		collected = collected[:pageLimit]
	}
	scan.Counts.ReferenceTotal = len(collected)
	for _, entry := range collected {
		if at, onFace := namespaceIndexOf(scan, entry.agent); onFace {
			scan.Partitions[at].References++
		}
	}
	hydrated := make(map[event.EventID]event.Event, len(collected))
	bodies := make(map[event.EventID]string, len(collected))
	unreadable := make(map[event.EventID]bool)
	hydrate := func(entry scopedRecord) (event.Event, string, bool) {
		key := entry.fact.ID
		if fact, ok := hydrated[key]; ok {
			return fact, bodies[key], true
		}
		if unreadable[key] {
			return event.Event{}, "", false
		}
		rec := entry.fact
		if len(rec.Body) == 0 && rec.BodyLen > 0 {
			loaded, found, err := facts.Get(ctx, entry.addr, rec.ID)
			if err != nil || !found {
				unreadable[key] = true
				return event.Event{}, "", false
			}
			rec = loaded
		}
		evt, body := decodeCommittedEvent(rec)
		hydrated[key] = evt
		bodies[key] = body
		return evt, body, true
	}
	for _, entry := range collected {
		if entry.fact.Type != event.TypeFeedback {
			continue
		}
		fact, body, ok := hydrate(entry)
		if !ok {
			continue
		}
		if !scan.Watermark.IsZero() && !fact.Timestamp.After(scan.Watermark) {
			continue
		}
		if !negativeFeedback(fact) {
			continue
		}
		at, onFace := namespaceIndexOf(scan, entry.agent)
		if !onFace {
			continue
		}
		scan.negatives = append(scan.negatives, scannedFact(entry.fact, fact, body, scan.Partitions[at].Name))
		if len(scan.negatives) >= DefaultDigestFactLimit {
			break
		}
	}
	for _, entry := range collected {
		if len(scan.Facts) >= factLimit && scan.Verdict.Novelty {
			break
		}
		fact, body, ok := hydrate(entry)
		if !ok {
			if !unreadable[entry.fact.ID] {
				continue
			}
			delete(unreadable, entry.fact.ID)
			scan.Counts.Unreadable++
			continue
		}
		if !scan.Watermark.IsZero() && !fact.Timestamp.After(scan.Watermark) {
			continue
		}
		at, onFace := namespaceIndexOf(scan, entry.agent)
		if !onFace {
			scan.Counts.Foreign++
			continue
		}
		stamp := fact.Meta[event.MetaKeyTriggerSource]
		novel := NoveltyPolicy{}.Novel(fact)
		scanned := scannedFact(entry.fact, fact, body, scan.Partitions[at].Name)
		if len(scan.Facts) < factLimit {
			scan.Counts.HydratedTotal++
			scan.Facts = append(scan.Facts, scanned)
			if !novel {
				scan.Partitions[at].SelfManaged++
				if stamp == "" {
					scan.Counts.UnknownLineage++
				}
			} else {
				scan.Partitions[at].External++
			}
		} else if novel {
			scan.Counts.HydratedTotal++
			scan.Partitions[at].External++
		}
		if novel && !scan.Verdict.Novelty {
			recent := scanned
			scan.Verdict.Recent = &recent
			scan.Verdict.Novelty = true
		}
	}
	return scan, nil
}

type committedEventWire struct {
	Key       event.EventID     `json:"key"`
	Type      string            `json:"type"`
	Timestamp json.RawMessage   `json:"timestamp"`
	Meta      map[string]string `json:"meta"`
	Message   model.Message     `json:"message"`
	Owner     event.Address     `json:"owner"`
	Source    event.Address     `json:"source"`
	Target    event.Address     `json:"target"`
}

func parseCommittedTimestamp(raw json.RawMessage) (time.Time, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return time.Time{}, false
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil || text == "" {
			return time.Time{}, false
		}
		if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return parsed, false
		}
		if parsed, err := time.Parse(time.RFC3339, text); err == nil {
			return parsed, false
		}
		return time.Time{}, false
	}
	var ms int64
	if err := json.Unmarshal(trimmed, &ms); err == nil {
		if ms == 0 || ms == (time.Time{}).UnixMilli() {
			return time.Time{}, false
		}
		return time.UnixMilli(ms).UTC(), true
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
		ms = int64(f)
		if ms == 0 || ms == (time.Time{}).UnixMilli() {
			return time.Time{}, false
		}
		return time.UnixMilli(ms).UTC(), true
	}
	return time.Time{}, false
}

// decodeCommittedEvent converts one committed fact into an event and its display body.
func decodeCommittedEvent(rec plugin.CommittedFact) (event.Event, string) {
	evt := event.Event{
		Key:       rec.ID,
		Type:      rec.Type,
		Timestamp: rec.Timestamp,
		Meta:      rec.Meta,
	}
	trimmed := bytes.TrimSpace(rec.Body)
	if len(trimmed) == 0 {
		return evt, ""
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		var wire committedEventWire
		if err := json.Unmarshal(trimmed, &wire); err != nil {
			return evt, ""
		}
		if wire.Key == "" && wire.Type == "" && wire.Message.Content == "" && wire.Message.Role == "" && len(wire.Message.ToolCalls) == 0 && len(wire.Meta) == 0 {
			return evt, ""
		}
		ts, fromMillis := parseCommittedTimestamp(wire.Timestamp)
		if fromMillis && !rec.Timestamp.IsZero() && rec.Timestamp.UnixMilli() == ts.UnixMilli() {
			ts = rec.Timestamp
		}
		decoded := event.Event{
			Key:       wire.Key,
			Type:      wire.Type,
			Timestamp: ts,
			Meta:      wire.Meta,
			Message:   wire.Message,
			Owner:     wire.Owner,
			Source:    wire.Source,
			Target:    wire.Target,
		}
		if decoded.Key == "" {
			decoded.Key = rec.ID
		}
		if decoded.Type == "" {
			decoded.Type = rec.Type
		}
		if decoded.Timestamp.IsZero() {
			decoded.Timestamp = rec.Timestamp
		}
		if len(decoded.Meta) == 0 {
			decoded.Meta = rec.Meta
		}
		return decoded, decoded.Message.Content
	}
	return evt, string(rec.Body)
}

// scannedFact renders one hydrated fact into the pass's bounded evidence.
func scannedFact(rec plugin.CommittedFact, fact event.Event, body string, namespace string) ScannedFact {
	stamp := fact.Meta[event.MetaKeyTriggerSource]
	summary := fact.Meta[event.MetaKeyEventSummary]
	if summary == "" {
		summary = rec.Summary
	}
	return ScannedFact{
		Identity: FactIdentity{Key: rec.ID, Partition: namespace},
		Content: FactContent{
			Type:      fact.Type,
			Summary:   summary,
			Timestamp: fact.Timestamp,
		},
		Attribution: FactAttribution{Lineage: stamp, SelfManaged: SelfManagedLineage(stamp)},
		body:        truncateBody(body),
		request:     fact.Meta[MetaKeyActivationRequest] != "",
		negative:    negativeFeedback(fact),
	}
}

// materialBodyLimit bounds one committed body in the material section of a
// reflection input, in runes: the material is real content, but a single fact
// never grows the input without limit.
const materialBodyLimit = 2000

// truncateBody shortens one committed body to the material bound on rune
// boundaries, so a long body shortens the section without corrupting it.
func truncateBody(body string) string {
	runes := []rune(body)
	if len(runes) <= materialBodyLimit {
		return body
	}
	return string(runes[:materialBodyLimit]) + "…"
}

// negativeFeedback reports whether one committed fact is feedback the domain
// reads as negative: a failed task, a refused delivery, a failed terminal or an
// explicit negative verdict. The judgment lives in this domain, so a feedback
// fact carrying an unnamed stamp is never counted as negative.
func negativeFeedback(fact event.Event) bool {
	if fact.Type != event.TypeFeedback {
		return false
	}
	switch fact.Meta[event.MetaKeyTriggerSource] {
	case "failure", "governance":
		return true
	}
	if fact.Meta[event.MetaKeyDeliveryDenial] != "" {
		return true
	}
	switch fact.Meta[event.MetaPrefix+"terminal"] {
	case "failed", "failure":
		return true
	}
	switch fact.Meta[event.MetaPrefix+"verdict"] {
	case "negative", "fail", "failed":
		return true
	}
	return false
}

// namespaceIndexOf locates a tally line by exact agent namespace.
func namespaceIndexOf(scan *ObservationScan, agent event.AgentID) (int, bool) {
	target := string(agent)
	for i := range scan.Partitions {
		if scan.Partitions[i].Name == target {
			return i, true
		}
	}
	return 0, false
}
