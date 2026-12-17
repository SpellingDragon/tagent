// Package approvalexample holds the canonical example of the approval book and its call hook.
package approvalexample

import (
	"context"
	"time"

	"github.com/SpellingDragon/tagent/runtime/task/approval"
)

// ExampleApprovalBook registers one call for approval and records its ruling.
func ExampleApprovalBook(ctx context.Context, tool string, jsonArgs []byte) (*approval.ApprovalRequest, error) {
	book := approval.NewApprovalManager("", 5*time.Minute)
	request, err := book.Request(ctx, "", tool, jsonArgs, "high", "example.rule", "operator approval required")
	if err != nil {
		return nil, err
	}
	return book.Decide(request.ID, approval.ApprovalApproved, "example-operator")
}
