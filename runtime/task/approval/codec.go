package approval

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// approvalSnapshot is the explicit JSON snapshot payload of the approval book.
type approvalSnapshot struct {
	Requests []ApprovalRequest `json:"requests"`
}

// encodeRequest renders one approval request as its fact body.
func encodeRequest(req ApprovalRequest) ([]byte, error) {
	return json.Marshal(req)
}

// decodeRequest parses one approval request fact body.
func decodeRequest(body []byte) (ApprovalRequest, error) {
	var req ApprovalRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return ApprovalRequest{}, err
	}
	return req, nil
}

// encodeSnapshot renders one scope's approval book as explicit JSON.
func encodeSnapshot(requests []ApprovalRequest) ([]byte, error) {
	if requests == nil {
		requests = []ApprovalRequest{}
	}
	return json.Marshal(approvalSnapshot{Requests: requests})
}

// decodeSnapshot parses one scope's explicit approval snapshot and refuses a
// payload that is not an object naming a non-null requests array.
func decodeSnapshot(data []byte) ([]ApprovalRequest, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("%w: decode the approval snapshot: %w", ErrApprovalSnapshotInvalid, err)
	}
	raw, present := fields["requests"]
	if !present {
		return nil, fmt.Errorf("%w: the approval snapshot names no requests field", ErrApprovalSnapshotInvalid)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("%w: the approval snapshot requests field is null", ErrApprovalSnapshotInvalid)
	}
	var requests []ApprovalRequest
	if err := json.Unmarshal(raw, &requests); err != nil {
		return nil, fmt.Errorf("%w: decode the approval snapshot requests: %w", ErrApprovalSnapshotInvalid, err)
	}
	return requests, nil
}
