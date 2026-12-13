// 契约: docs/wiki/agent/event-flow.md#projection-lifecycle
package compress

import (
	"context"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/replay"
)

// CompressionConsumerName is the stable name the compression consumer answers.
const CompressionConsumerName = "compress-consumer"

// ProducerName names the mechanism a compress product is filed under on the durable chain.
const ProducerName = "assembly.compress-consumer"

// CheckpointSliceName is the state slice key storing unanswered compression judgments.
const CheckpointSliceName = "compress"

// ProjectionSliceName is the state slice key storing session projection survivors.
const ProjectionSliceName = "projection"

// MetaKeyRequest names the judgment request key carried on a compress product fact.
const MetaKeyRequest = "compress_request"

// MetaKeyProducer names the producer identifier carried on a compress product fact.
const MetaKeyProducer = "compress_producer"

// MetaKeyKey names the projection entry key carried on a compress product fact.
const MetaKeyKey = "compress_key"

// MetaKeyCovered names the newline-joined covered fact keys carried on a compress product fact.
const MetaKeyCovered = "compress_covered"

// MetaKeyText names the folded text carried on a compress product fact.
const MetaKeyText = "compress_text"

// MetaKeySurvivors names the encoded survivor checkpoint carried on a compress product fact.
const MetaKeySurvivors = "compress_survivors"

// coveredSeparator separates the covered keys one product fact states.
const coveredSeparator = "\n"

// ConsumerMaterial declares post-commit fact observation with gap recording on failure for the compression consumer.
func ConsumerMaterial() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// PlanProducts maps judgment request identities to the fold products window plans over folded.
func PlanProducts(ctx context.Context, folded *replay.ReplayProjection, window FoldWindow) map[event.EventID]replay.FoldProduct {
	threshold := window.VolumeThresholdBytes()
	if threshold <= 0 || folded == nil {
		return nil
	}
	report, err := folded.PlanByAge(ctx, replay.AgeFoldPlan{
		KeepRecent:      window.KeepRecentTasks,
		VolumeThreshold: threshold,
	})
	if err != nil || len(report.Products) == 0 {
		return nil
	}
	named := make(map[event.EventID]replay.FoldProduct, len(report.Products))
	for _, product := range report.Products {
		named[product.Request.ID] = product
	}
	return named
}

// SummarizeProduct upgrades a history summary product with a semantic gist, falling back to mechanical text on degradation.
func SummarizeProduct(
	ctx context.Context,
	addr event.Address,
	product replay.FoldProduct,
	gist func(context.Context, event.Address, string) (string, error),
	warnf func(string, ...any),
) replay.FoldProduct {
	if gist == nil || product.Entry.Type != replay.ProjectionTypeHistorySummary {
		return product
	}
	raw, err := gist(ctx, addr, product.Entry.Content)
	if err != nil {
		if warnf != nil {
			warnf("tagent: the semantic summary of session %s stayed mechanical err=%v", addr.SessionID, err)
		}
		return product
	}
	text := strings.TrimSpace(raw)
	if text == "" {
		if warnf != nil {
			warnf("tagent: the semantic summary of session %s answered no text, kept mechanical", addr.SessionID)
		}
		return product
	}
	product.Entry.Content = text
	return product
}

// ExecutePending folds material for unanswered requests of addr and commits the resulting products.
func ExecutePending(
	ctx context.Context,
	addr event.Address,
	requests []event.CompressRequest,
	windowFor func(event.EventID) (FoldWindow, bool),
	projectionOf func(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool),
	holdsProduct func(context.Context, event.Address, event.EventID, event.EventID) (bool, error),
	fileProduct func(context.Context, event.Address, event.CompressProduct) error,
	strike func(event.EventID),
	gist func(context.Context, event.Address, string) (string, error),
	warnf func(string, ...any),
) error {
	if projectionOf == nil || holdsProduct == nil || fileProduct == nil || addr.SessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(requests) == 0 {
		return nil
	}
	projection, current, carried := projectionOf(ctx, addr)
	if !carried || projection == nil {
		return nil
	}
	folded := replay.ProjectionWithoutType(ctx, projection, SettlementEntryType)
	if folded == nil {
		return nil
	}
	resolveWindow := func(id event.EventID) FoldWindow {
		if windowFor != nil {
			if w, ok := windowFor(id); ok {
				return w
			}
		}
		return current
	}
	named := map[FoldWindow]map[event.EventID]replay.FoldProduct{}
	for _, req := range requests {
		window := resolveWindow(req.ID)
		if _, planned := named[window]; planned {
			continue
		}
		named[window] = PlanProducts(ctx, folded, window)
	}
	batch := make([]replay.FoldProduct, 0, len(requests))
	for _, req := range requests {
		product, stands := named[resolveWindow(req.ID)][req.ID]
		if !stands {
			continue
		}
		executed, err := holdsProduct(ctx, addr, req.ID, product.Entry.Key)
		if err != nil {
			return err
		}
		if executed {
			if strike != nil {
				strike(req.ID)
			}
			continue
		}
		batch = append(batch, replay.CoverEntriesOfType(product, projection, SettlementEntryType))
	}
	for at := range batch {
		batch[at] = SummarizeProduct(ctx, addr, batch[at], gist, warnf)
	}
	var checkpoint []byte
	if len(batch) > 0 {
		checkpoint = replay.EncodeAnchorSurvivors(replay.FoldedEntries(projection.Entries(), batch))
	}
	for at, product := range batch {
		minted := event.CompressProductFor(product.Request.ID, ProducerName, product.Entry.Key, product.Covered, product.Entry.Content)
		if at == len(batch)-1 {
			minted = minted.WithCheckpoint(checkpoint)
		}
		if err := fileProduct(ctx, addr, minted); err != nil {
			return err
		}
		projection.ApplyProducts([]replay.FoldProduct{product})
	}
	return nil
}

// addressOf resolves the replay address of evt from Owner, Target, then Source.
func addressOf(evt event.Event) event.Address {
	var agentID event.AgentID
	var sessionID event.SessionID
	for _, candidate := range []event.Address{evt.Owner, evt.Target, evt.Source} {
		if agentID == "" && candidate.AgentID != "" {
			agentID = candidate.AgentID
		}
		if sessionID == "" && candidate.SessionID != "" {
			sessionID = candidate.SessionID
		}
	}
	return event.Address{AgentID: agentID, SessionID: sessionID}
}

// JudgmentOf extracts the session address and compression request from a committed request fact.
func JudgmentOf(evt event.Event) (event.Address, event.CompressRequest, bool) {
	if evt.Type != event.CompressRequestType || evt.Key == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	addr := addressOf(evt)
	if addr.SessionID == "" {
		return event.Address{}, event.CompressRequest{}, false
	}
	return addr, event.CompressRequest{
		ID:     evt.Key,
		Reason: evt.Meta[event.MetaKeyEventSummary],
		At:     evt.Timestamp,
	}, true
}

// ProductEvent encodes one compression product into its committed durable fact shape.
func ProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	covered := make([]string, 0, len(product.Covered))
	for _, key := range product.Covered {
		covered = append(covered, string(key))
	}
	survivors := product.Checkpoint()
	return event.Event{
		Key:       product.ID,
		Type:      product.FactType(),
		Timestamp: at,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress product " + string(product.Key),
			MetaKeyRequest:            string(product.Answers.Request),
			MetaKeyProducer:           product.Answers.Producer,
			MetaKeyKey:                string(product.Key),
			MetaKeyCovered:            strings.Join(covered, coveredSeparator),
			MetaKeyText:               product.Text,
			MetaKeySurvivors:          string(survivors),
		},
		Owner: addr,
	}
}

// ProductOf decodes and verifies a committed compression product fact.
func ProductOf(evt event.Event) (event.CompressProduct, bool) {
	key := event.EventID(evt.Meta[MetaKeyKey])
	request := event.EventID(evt.Meta[MetaKeyRequest])
	if key == "" || request == "" {
		return event.CompressProduct{}, false
	}
	product := event.CompressProductFor(request, evt.Meta[MetaKeyProducer], key, coveredOf(evt.Meta[MetaKeyCovered]), evt.Meta[MetaKeyText])
	if product.ID != evt.Key {
		return event.CompressProduct{}, false
	}
	if carried := evt.Meta[MetaKeySurvivors]; carried != "" {
		if !replay.ValidAnchorSurvivors([]byte(carried)) {
			return event.CompressProduct{}, false
		}
		product = product.WithCheckpoint([]byte(carried))
	}
	return product, true
}

// coveredOf parses newline-separated covered fact keys in recorded order.
func coveredOf(covered string) []event.EventID {
	if covered == "" {
		return nil
	}
	parts := strings.Split(covered, coveredSeparator)
	out := make([]event.EventID, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, event.EventID(part))
		}
	}
	return out
}
