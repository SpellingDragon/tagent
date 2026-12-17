package approval

import (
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

// decodeSnapshot parses one scope's explicit approval snapshot.
func decodeSnapshot(data []byte) ([]ApprovalRequest, error) {
	var wire approvalSnapshot
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("approval: decode the approval snapshot: %w", err)
	}
	return wire.Requests, nil
}
