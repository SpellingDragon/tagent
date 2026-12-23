package rl

import "errors"

// ErrLogprobsSourceMissing reports an attempt carrying a LogprobsUnsupported
// state with no provider declaration source named.
var ErrLogprobsSourceMissing = errors.New("rl: the logprobs unsupported state carries no declaration source")

// ValidateAttempt verifies that a LogprobsUnsupported state names the provider
// declaration it rests on.
func ValidateAttempt(record AttemptRecord) error {
	if record.Logprobs == LogprobsUnsupported && record.LogprobsSource == "" {
		return ErrLogprobsSourceMissing
	}
	return nil
}
