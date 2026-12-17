package meditation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// DefaultInterval is the tick cadence used when no interval is declared.
const DefaultInterval = 30 * time.Minute

// DefaultSession is the reflection session name used when none is declared.
const DefaultSession = "reflection"

// ErrInvalidParams reports module parameters outside the declared schema.
var ErrInvalidParams = errors.New("meditation: invalid module parameters")

// Module is the standard parameterized meditation module.
type Module struct{}

// NewModule answers one meditation module.
func NewModule() *Module { return &Module{} }

// Name reports the registered module name.
func (m *Module) Name() string { return ModuleName }

type moduleConfig struct {
	Interval           time.Duration
	MinGap             time.Duration
	Prompt             string
	PromptFile         string
	DeliverTo          []string
	ObservedNamespaces []string
	ReadNamespaces     []string
	Session            string
	PageLimit          int
	FactLimit          int
}

func defaultPrompt() string {
	return "[reflection] reflect on the observed material since the last watermark."
}

// Build decodes the module parameters and answers the meditation bundle.
func (m *Module) Build(ctx context.Context, env plugin.ModuleEnv, params map[string]any) (plugin.Bundle, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Bundle{}, err
	}
	cfg, err := decodeModuleConfig(env, params)
	if err != nil {
		return plugin.Bundle{}, err
	}
	agent := strings.TrimSpace(string(env.AgentID))
	if agent == "" {
		return plugin.Bundle{}, fmt.Errorf("%w: %w", ErrInvalidParams, ErrReflectionAgentUnnamed)
	}
	if _, err := ResolveObservationScope(agent, cfg.ObservedNamespaces, cfg.ReadNamespaces); err != nil {
		return plugin.Bundle{}, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	consumer := NewConsumer()
	observer := func(ctx context.Context, observation plugin.FactObservation) error {
		scope := observation.Scope
		if observation.AgentID != "" || observation.SessionID != "" {
			scope = event.Address{AgentID: observation.AgentID, SessionID: observation.SessionID}
		}
		record := observation.Record
		if record.Timestamp.IsZero() {
			record.Timestamp = time.Now()
		}
		return consumer.Apply(ctx, scope, record)
	}
	return plugin.Bundle{
		Name:          ModuleName,
		FactObservers: []plugin.FactObserver{plugin.FactObserver(observer)},
		Consumers:     []plugin.StatefulConsumer{consumer},
		Close:         func(context.Context) error { return nil },
	}, nil
}

var _ plugin.Module = (*Module)(nil)

func decodeModuleConfig(env plugin.ModuleEnv, params map[string]any) (moduleConfig, error) {
	cfg := moduleConfig{
		Interval: DefaultInterval,
		Prompt:   defaultPrompt(),
		Session:  DefaultSession,
	}
	if params == nil {
		return cfg, nil
	}
	promptSeen := false
	_ = promptSeen
	for key, value := range params {
		switch key {
		case "interval":
			d, err := decodeMeditationDuration(value, "interval")
			if err != nil {
				return moduleConfig{}, err
			}
			if d > 0 {
				cfg.Interval = d
			}
		case "min_gap":
			d, err := decodeMeditationDuration(value, "min_gap")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.MinGap = d
		case "prompt_file":
			text, ok := value.(string)
			if !ok {
				return moduleConfig{}, fmt.Errorf("%w: prompt_file must be a string", ErrInvalidParams)
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return moduleConfig{}, fmt.Errorf("%w: prompt_file cannot be empty", ErrInvalidParams)
			}
			body, err := readPromptFile(env, trimmed)
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.PromptFile = trimmed
			cfg.Prompt = body
			promptSeen = true
		case "deliver_to":
			list, err := decodeStringList(value, "deliver_to")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.DeliverTo = list
		case "observed_namespaces":
			list, err := decodeStringList(value, "observed_namespaces")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.ObservedNamespaces = list
		case "read_namespaces":
			list, err := decodeStringList(value, "read_namespaces")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.ReadNamespaces = list
		case "session":
			text, ok := value.(string)
			if !ok {
				return moduleConfig{}, fmt.Errorf("%w: session must be a string", ErrInvalidParams)
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return moduleConfig{}, fmt.Errorf("%w: session cannot be empty", ErrInvalidParams)
			}
			cfg.Session = trimmed
		case "page_limit":
			n, err := decodeMeditationInt(value, "page_limit")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.PageLimit = n
		case "fact_limit":
			n, err := decodeMeditationInt(value, "fact_limit")
			if err != nil {
				return moduleConfig{}, err
			}
			cfg.FactLimit = n
		default:
			return moduleConfig{}, fmt.Errorf("%w: unknown key %q", ErrInvalidParams, key)
		}
	}
	_ = promptSeen
	return cfg, nil
}

func readPromptFile(env plugin.ModuleEnv, name string) (string, error) {
	path := name
	if !filepath.IsAbs(path) {
		base := strings.TrimSpace(env.PromptDir)
		if base == "" {
			base = strings.TrimSpace(env.WorkDir)
		}
		if base != "" {
			path = filepath.Join(base, path)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%w: prompt_file %q cannot be read: %v", ErrInvalidParams, name, err)
	}
	body := string(raw)
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("%w: prompt_file %q is empty", ErrInvalidParams, name)
	}
	return body, nil
}

func decodeMeditationDuration(raw any, field string) (time.Duration, error) {
	switch value := raw.(type) {
	case time.Duration:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return value, nil
	case string:
		d, err := time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf("%w: %s: %v", ErrInvalidParams, field, err)
		}
		if d < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return d, nil
	case int:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	case int64:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	case float64:
		if value < 0 || math.Trunc(value) != value {
			return 0, fmt.Errorf("%w: %s must be a non-negative whole number of nanoseconds", ErrInvalidParams, field)
		}
		return time.Duration(value), nil
	default:
		return 0, fmt.Errorf("%w: %s has unsupported type %T", ErrInvalidParams, field, raw)
	}
}

func decodeMeditationInt(raw any, field string) (int, error) {
	switch value := raw.(type) {
	case int:
		if value < 0 {
			return 0, fmt.Errorf("%w: %s cannot be negative", ErrInvalidParams, field)
		}
		return value, nil
	case int64:
		if value < 0 || value > math.MaxInt {
			return 0, fmt.Errorf("%w: %s is out of range", ErrInvalidParams, field)
		}
		return int(value), nil
	case float64:
		if value < 0 || math.Trunc(value) != value || value > math.MaxInt {
			return 0, fmt.Errorf("%w: %s must be a non-negative whole number", ErrInvalidParams, field)
		}
		return int(value), nil
	default:
		return 0, fmt.Errorf("%w: %s has unsupported type %T", ErrInvalidParams, field, raw)
	}
}

func decodeStringList(raw any, field string) ([]string, error) {
	var entries []string
	switch list := raw.(type) {
	case []string:
		entries = list
	case []any:
		entries = make([]string, 0, len(list))
		for i, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: %s[%d] must be a string", ErrInvalidParams, field, i)
			}
			entries = append(entries, text)
		}
	default:
		return nil, fmt.Errorf("%w: %s must be a list of strings", ErrInvalidParams, field)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: %s carries an empty entry", ErrInvalidParams, field)
		}
		if seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out, nil
}
