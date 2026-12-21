package compress

import (
	"context"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
)

type stubFactStore struct {
	durable.FactStore
}

// TestCompressConsumerAppliesCanonicalEventBodyFacts checks Apply decodes canonical request and product bodies.
func TestCompressConsumerAppliesCanonicalEventBodyFacts(t *testing.T) {
	ctx := context.Background()
	consumer := NewConsumer(nil)
	addr := event.Address{AgentID: "compress-agent", SessionID: "compress-session"}
	at := time.Now().UTC().Truncate(time.Millisecond)
	request := event.CompressRequestFor("runtime.compress", "subject-1", "reason-text")
	requestEvent := event.Event{
		Key:       request.ID,
		Type:      request.FactType(),
		Timestamp: at,
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "reason-text",
			MetaKeyProducer:           request.Producer,
			MetaKeySubject:            request.Subject,
		},
		Message: model.Message{Role: model.RoleSystem, Content: "compress request"},
	}
	requestBody, err := memory.BodyFromEvent(requestEvent, "tagent.event.v1")
	if err != nil {
		t.Fatalf("BodyFromEvent(request): %v", err)
	}
	encodedRequest, err := requestBody.Encode()
	if err != nil {
		t.Fatalf("Encode(request): %v", err)
	}
	if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
		ID:        requestEvent.Key,
		Timestamp: requestEvent.Timestamp,
		Type:      requestEvent.Type,
		BodyLen:   int64(len(encodedRequest)),
		Summary:   requestEvent.Meta[event.MetaKeyEventSummary],
		Meta:      requestEvent.Meta,
		Body:      encodedRequest,
	}); err != nil {
		t.Fatalf("Apply(request): %v", err)
	}
	pending := consumer.Pending(addr)
	if len(pending) != 1 {
		t.Fatalf("pending requests = %d, want 1 after applying the canonical request body", len(pending))
	}
	if pending[0].ID != request.ID || pending[0].Producer != request.Producer || pending[0].Subject != request.Subject || pending[0].Reason != "reason-text" {
		t.Fatalf("pending request = %+v, want %+v with reason reason-text", pending[0], request)
	}

	product := event.CompressProductFor(request.ID, "runtime.compress", "fold-1", []event.EventID{"covered-a"}, "folded text")
	productEvent := event.Event{
		Key:       product.ID,
		Type:      product.FactType(),
		Timestamp: at.Add(time.Second),
		Owner:     addr,
		Source:    addr,
		Target:    addr,
		Meta: map[string]string{
			event.MetaKeyEventSummary: "compress product summary",
			MetaKeyRequest:            string(product.Answers.Request),
			MetaKeyProducer:           product.Answers.Producer,
			MetaKeyKey:                string(product.Key),
			MetaKeyCovered:            "covered-a",
			MetaKeyText:               product.Text,
		},
		Message: model.Message{Role: model.RoleSystem, Content: "compress product"},
	}
	productBody, err := memory.BodyFromEvent(productEvent, "tagent.event.v1")
	if err != nil {
		t.Fatalf("BodyFromEvent(product): %v", err)
	}
	encodedProduct, err := productBody.Encode()
	if err != nil {
		t.Fatalf("Encode(product): %v", err)
	}
	if err := consumer.Apply(ctx, addr, plugin.CommittedFact{
		ID:        productEvent.Key,
		Timestamp: productEvent.Timestamp,
		Type:      productEvent.Type,
		BodyLen:   int64(len(encodedProduct)),
		Summary:   productEvent.Meta[event.MetaKeyEventSummary],
		Meta:      productEvent.Meta,
		Body:      encodedProduct,
	}); err != nil {
		t.Fatalf("Apply(product): %v", err)
	}
	if pending := consumer.Pending(addr); len(pending) != 0 {
		t.Fatalf("pending requests = %d, want 0 after applying the canonical product body", len(pending))
	}
}

// TestCompressModuleBuildSetsWindowedState verifies Module.Build marks consumer windowed from ModuleEnv and params.
func TestCompressModuleBuildSetsWindowedState(t *testing.T) {
	ctx := context.Background()
	mod := NewModule(stubFactStore{})
	emptyBundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot"}, nil)
	if err != nil {
		t.Fatalf("Build(empty): %v", err)
	}
	emptyConsumer := emptyBundle.Consumers[0].(*Consumer)
	if emptyConsumer.windowed || emptyConsumer.defaultWindow != (FoldWindow{}) {
		t.Fatalf("empty consumer = (windowed=%v, window=%+v), want (false, zero)", emptyConsumer.windowed, emptyConsumer.defaultWindow)
	}

	bundle, err := mod.Build(ctx, plugin.ModuleEnv{AgentID: "bot", ContextWindow: 8192}, map[string]any{
		"compress_threshold": 0.75,
		"keep_recent_tasks":  2,
	})
	if err != nil {
		t.Fatalf("Build(windowed): %v", err)
	}
	consumer := bundle.Consumers[0].(*Consumer)
	want := FoldWindow{ContextWindow: 8192, CompressThreshold: 0.75, KeepRecentTasks: 2}
	if !consumer.windowed || consumer.defaultWindow != want {
		t.Fatalf("windowed consumer = (windowed=%v, window=%+v), want (true, %+v)", consumer.windowed, consumer.defaultWindow, want)
	}
}

// TestCompressApplyDoesNotCrossScopes verifies a product fact in one scope does not clear another scope's request.
func TestCompressApplyDoesNotCrossScopes(t *testing.T) {
	ctx := context.Background()
	consumer := NewConsumer(nil)
	scopeA := event.Address{AgentID: "agent-a", SessionID: "session-a"}
	scopeB := event.Address{AgentID: "agent-b", SessionID: "session-b"}
	at := time.Now().UTC().Truncate(time.Millisecond)
	req := event.CompressRequestFor(ProducerName, "subject-shared", "reason")
	consumer.Record(scopeA, req, FoldWindow{ContextWindow: 1024})
	consumer.Record(scopeB, req, FoldWindow{ContextWindow: 1024})

	product := event.CompressProductFor(req.ID, ProducerName, "fold-a", []event.EventID{"evt-a"}, "summary-a")
	productEvent := ProductEvent(scopeA, product, at)
	productBody, err := memory.BodyFromEvent(productEvent, "tagent.event.v1")
	if err != nil {
		t.Fatalf("BodyFromEvent(product): %v", err)
	}
	encoded, err := productBody.Encode()
	if err != nil {
		t.Fatalf("Encode(product): %v", err)
	}
	if err := consumer.Apply(ctx, scopeA, plugin.CommittedFact{
		ID:        productEvent.Key,
		Timestamp: productEvent.Timestamp,
		Type:      productEvent.Type,
		BodyLen:   int64(len(encoded)),
		Summary:   productEvent.Meta[event.MetaKeyEventSummary],
		Meta:      productEvent.Meta,
		Body:      encoded,
	}); err != nil {
		t.Fatalf("Apply(product): %v", err)
	}
	if got := consumer.Pending(scopeA); len(got) != 0 {
		t.Fatalf("scopeA pending = %+v, want none", got)
	}
	if got := consumer.Pending(scopeB); len(got) != 1 || got[0].ID != req.ID {
		t.Fatalf("scopeB pending = %+v, want [%s]", got, req.ID)
	}
}
