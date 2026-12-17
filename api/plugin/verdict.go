package plugin

import (
	"errors"
	"fmt"
)

// VerdictKind names the one ruling vocabulary every plugin phase answers.
type VerdictKind string

const (
	// VerdictAllow lets the pass continue with the value the hook answered.
	VerdictAllow VerdictKind = "allow"
	// VerdictHold parks the pass: nothing runs until the referenced approval
	// decides, and a hold is never reported as a denial.
	VerdictHold VerdictKind = "hold"
	// VerdictDeny refuses the pass: the guarded side effect does not run.
	VerdictDeny VerdictKind = "deny"
)

// Verdict is the single ruling every pre-hook returns: the kind beside the
// reason, the matched rule, the approval reference and auxiliary entries.
type Verdict struct {
	Kind   VerdictKind
	Reason string
	Rule   string
	Ref    string
	Meta   map[string]string
}

// Allow answers a verdict that lets the pass continue.
func Allow() Verdict { return Verdict{Kind: VerdictAllow} }

// Hold answers a verdict that parks the pass behind the referenced approval.
func Hold(reason, rule, ref string) Verdict {
	return Verdict{Kind: VerdictHold, Reason: reason, Rule: rule, Ref: ref}
}

// Deny answers a verdict that refuses the pass.
func Deny(reason, rule string) Verdict {
	return Verdict{Kind: VerdictDeny, Reason: reason, Rule: rule}
}

// IsAllow reports whether the verdict lets the pass continue.
func (v Verdict) IsAllow() bool { return v.Kind == VerdictAllow }

// IsBlocking reports whether the verdict stops the pass: every kind other than
// VerdictAllow blocks, so an empty or unknown kind fails closed.
func (v Verdict) IsBlocking() bool { return !v.IsAllow() }

// String renders the verdict kind beside the matched rule and reason.
func (v Verdict) String() string {
	if v.Rule == "" && v.Reason == "" {
		return fmt.Sprintf("%s", v.Kind)
	}
	return fmt.Sprintf("%s rule=%q reason=%q", v.Kind, v.Rule, v.Reason)
}

// ErrInvalidVerdict reports a hook that answered a verdict kind outside Allow,
// Hold and Deny; the pipeline treats it as a fail-closed denial.
var ErrInvalidVerdict = errors.New("plugin: invalid verdict kind")

// ErrHookNil reports a nil hook registered in a bundle or handed to a chain.
var ErrHookNil = errors.New("plugin: nil hook")
