package event

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestCheckpointSliceJSONRoundTrip(t *testing.T) {
	original := CheckpointSlice{
		Name:          "projection",
		Payload:       json.RawMessage(`{"sessions":["s1","s2"],"count":2}`),
		RequiredFacts: []EventID{"evt-1", "evt-2"},
	}

	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal CheckpointSlice: %v", err)
	}

	var decoded CheckpointSlice
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal CheckpointSlice: %v", err)
	}

	if decoded.Name != original.Name {
		t.Fatalf("Name = %q, want %q", decoded.Name, original.Name)
	}
	if !bytes.Equal(decoded.Payload, original.Payload) {
		t.Fatalf("Payload = %s, want %s", decoded.Payload, original.Payload)
	}
	if !reflect.DeepEqual(decoded.RequiredFacts, original.RequiredFacts) {
		t.Fatalf("RequiredFacts = %v, want %v", decoded.RequiredFacts, original.RequiredFacts)
	}
}

func TestCheckpointSliceRequiredFactsOmitEmpty(t *testing.T) {
	cases := []struct {
		name  string
		slice CheckpointSlice
	}{
		{
			name: "nil required facts",
			slice: CheckpointSlice{
				Name:    "delivery",
				Payload: json.RawMessage(`{}`),
			},
		},
		{
			name: "empty required facts",
			slice: CheckpointSlice{
				Name:          "delivery",
				Payload:       json.RawMessage(`{}`),
				RequiredFacts: []EventID{},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.slice)
			if err != nil {
				t.Fatalf("marshal CheckpointSlice: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("unmarshal JSON fields: %v", err)
			}
			if _, exists := fields["required_facts"]; exists {
				t.Fatalf("encoded JSON %s unexpectedly contains required_facts", raw)
			}

			var decoded CheckpointSlice
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal CheckpointSlice: %v", err)
			}
			if len(decoded.RequiredFacts) != 0 {
				t.Fatalf("decoded RequiredFacts = %v, want empty", decoded.RequiredFacts)
			}
		})
	}
}

func TestCheckpointSliceZeroValueRoundTrip(t *testing.T) {
	var zero CheckpointSlice
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshal zero CheckpointSlice: %v", err)
	}

	var decoded CheckpointSlice
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal zero CheckpointSlice: %v", err)
	}
	if decoded.Name != "" {
		t.Fatalf("Name = %q, want empty", decoded.Name)
	}
	if decoded.RequiredFacts != nil {
		t.Fatalf("RequiredFacts = %v, want nil", decoded.RequiredFacts)
	}
	if !bytes.Equal(decoded.Payload, json.RawMessage("null")) {
		t.Fatalf("Payload = %s, want null", decoded.Payload)
	}
}
