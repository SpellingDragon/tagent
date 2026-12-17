package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// LogObserver renders each committed fact observation into one framework log line.
type LogObserver struct {
	logger trpclog.Logger
}

// ErrLogObserverUnwired reports a log observer that carries no logger.
var ErrLogObserverUnwired = errors.New("telemetry: the log observer is not wired")

// NewLogObserver wires one framework logger behind the log observer.
func NewLogObserver(logger trpclog.Logger) *LogObserver {
	if logger == nil {
		logger = trpclog.Default
	}
	return &LogObserver{logger: logger}
}

type payloadShape struct {
	Role      string            `json:"role"`
	Content   string            `json:"content"`
	ToolCalls []json.RawMessage `json:"tool_calls"`
}

func factShape(fact plugin.FactObservation) string {
	var shape payloadShape
	if len(fact.Record.Body) > 0 {
		_ = json.Unmarshal(fact.Record.Body, &shape)
	}
	size := "empty"
	if shape.Content != "" {
		size = fmt.Sprintf("%dB", len(shape.Content))
	}
	role := shape.Role
	if role == "" {
		role = "unknown"
	}
	return fmt.Sprintf("role=%s content=%s calls=%d", role, size, len(shape.ToolCalls))
}

// Observe renders one committed fact observation into its line. A failing logger
// is recovered as a missing line and never reaches the caller.
func (o *LogObserver) Observe(_ context.Context, fact plugin.FactObservation) (err error) {
	if o == nil || o.logger == nil {
		return ErrLogObserverUnwired
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			o.quietDebug("tagent: log observer recovered a failing logger: %v", recovered)
			err = nil
		}
	}()
	o.render(fact)
	return nil
}

func (o *LogObserver) render(fact plugin.FactObservation) {
	record := fact.Record
	if record.ID == "" || record.Type == "" {
		o.logger.Warnf("tagent: fact without an identity fact=%q type=%q payload=%s", record.ID, record.Type, factShape(fact))
		return
	}
	agent := fact.AgentID
	session := fact.SessionID
	if agent == "" && fact.Scope.AgentID != "" {
		agent = fact.Scope.AgentID
	}
	if session == "" && fact.Scope.SessionID != "" {
		session = fact.Scope.SessionID
	}
	switch record.Type {
	case event.TypeExternalInput:
		o.logger.Infof("tagent: turn start fact=%s agent=%s session=%s payload=%s",
			record.ID, agent, session, factShape(fact))
	case event.TypeAgentOutput:
		o.logger.Infof("tagent: turn end fact=%s agent=%s session=%s payload=%s",
			record.ID, agent, session, factShape(fact))
	case event.TypeActionCommand:
		tool := record.Meta["tool"]
		if tool == "" {
			tool = record.Meta["governance.tool"]
		}
		o.logger.Debugf("tagent: tool call fact=%s tool=%s payload=%s",
			record.ID, tool, factShape(fact))
	case event.TypeTaskSettled:
		o.logger.Debugf("tagent: delivery fact=%s target=%s/%s payload=%s",
			record.ID, agent, session, factShape(fact))
	default:
		o.logger.Debugf("tagent: fact fact=%s type=%s payload=%s",
			record.ID, record.Type, factShape(fact))
	}
}

func (o *LogObserver) quietDebug(format string, args ...any) {
	defer func() { _ = recover() }()
	if o.logger != nil {
		o.logger.Debugf(format, args...)
	}
}

// FactObserver returns the plugin fact observer that observes through this log
// observer.
func (o *LogObserver) FactObserver() plugin.FactObserver {
	return func(ctx context.Context, fact plugin.FactObservation) error {
		return o.Observe(ctx, fact)
	}
}
