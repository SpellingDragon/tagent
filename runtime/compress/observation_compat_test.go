package compress

import (
	"context"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory"
)

// TestCompressConsumerObservesCanonicalEventBodyFacts checks Observe decodes canonical request and product bodies.
func TestCompressConsumerObservesCanonicalEventBodyFacts(t *testing.T) {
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
	if err := consumer.Observe(ctx, plugin.FactObservation{
		Scope:     addr,
		AgentID:   addr.AgentID,
		SessionID: addr.SessionID,
		Record: plugin.CommittedFact{
			ID:        requestEvent.Key,
			Timestamp: requestEvent.Timestamp,
			Type:      requestEvent.Type,
			BodyLen:   int64(len(encodedRequest)),
			Summary:   requestEvent.Meta[event.MetaKeyEventSummary],
			Meta:      requestEvent.Meta,
			Body:      encodedRequest,
		},
	}); err != nil {
		t.Fatalf("Observe(request): %v", err)
	}
	pending := consumer.Pending(addr)
	if len(pending) != 1 {
		t.Fatalf("pending requests = %d, want 1 after observing the canonical request body", len(pending))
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
	if err := consumer.Observe(ctx, plugin.FactObservation{
		Scope:     addr,
		AgentID:   addr.AgentID,
		SessionID: addr.SessionID,
		Record: plugin.CommittedFact{
			ID:        productEvent.Key,
			Timestamp: productEvent.Timestamp,
			Type:      productEvent.Type,
			BodyLen:   int64(len(encodedProduct)),
			Summary:   productEvent.Meta[event.MetaKeyEventSummary],
			Meta:      productEvent.Meta,
			Body:      encodedProduct,
		},
	}); err != nil {
		t.Fatalf("Observe(product): %v", err)
	}
	if pending := consumer.Pending(addr); len(pending) != 0 {
		t.Fatalf("pending requests = %d, want 0 after observing the canonical product body", len(pending))
	}
}
