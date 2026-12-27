package protocol

import (
	"errors"
	"time"
)

type EventKind string

const (
	EventLaunched              EventKind = "launched"
	EventTurnStarted           EventKind = "turn_started"
	EventToolCall              EventKind = "tool_call"
	EventCLIVerb               EventKind = "cli_verb"
	EventUsageSample           EventKind = "usage_sample"
	EventTurnFinished          EventKind = "turn_finished"
	EventSessionIdle           EventKind = "session_idle"
	EventCompacting            EventKind = "compacting"
	EventSessionCompacted      EventKind = "session_compacted"
	EventSessionRotated        EventKind = "session_rotated"
	EventExited                EventKind = "exited"
	EventInteractiveRegister   EventKind = "interactive_register"
	EventInteractiveUnregister EventKind = "interactive_unregister"
)

type ExitReason string

const (
	ExitClean            ExitReason = "clean"
	ExitTransientError   ExitReason = "transient_error"
	ExitQuotaExhausted   ExitReason = "quota_exhausted"
	ExitSafetyClassifier ExitReason = "safety_classifier"
	ExitFatal            ExitReason = "fatal"
)

type SessionEvent struct {
	Seq        uint64            `json:"seq"`
	Kind       EventKind         `json:"kind"`
	SessionID  string            `json:"session_id"`
	Harness    string            `json:"harness"`
	Machine    string            `json:"machine,omitempty"`
	Project    string            `json:"project,omitempty"`
	Room       string            `json:"room,omitempty"`
	TaskID     string            `json:"task_id,omitempty"`
	Model      string            `json:"model,omitempty"`
	Role       string            `json:"role,omitempty"`
	ToolName   string            `json:"tool_name,omitempty"`
	Command    string            `json:"command,omitempty"`
	Verb       string            `json:"verb,omitempty"`
	Target     string            `json:"target,omitempty"`
	Status     string            `json:"status,omitempty"`
	Error      string            `json:"error,omitempty"`
	Summary    string            `json:"summary,omitempty"`
	LastOutput string            `json:"last_output,omitempty"`
	ExitReason ExitReason        `json:"exit_reason,omitempty"`
	ExitDetail string            `json:"exit_detail,omitempty"`
	Usage      *UsageSample      `json:"usage,omitempty"`
	Timestamp  time.Time         `json:"timestamp"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

type UsageSample struct {
	SessionID        string    `json:"session_id"`
	Harness          string    `json:"harness"`
	SubscriptionID   string    `json:"subscription_id,omitempty"`
	Model            string    `json:"model,omitempty"`
	InputTokens      int       `json:"input_tokens"`
	OutputTokens     int       `json:"output_tokens"`
	CacheReadTokens  int       `json:"cache_read_tokens"`
	CacheWriteTokens int       `json:"cache_write_tokens"`
	DollarAmount     float64   `json:"dollar_amount,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
}

func (SessionEvent) FrameType() FrameType { return TypeSessionEvent }

func (e SessionEvent) validate(machineID string) error {
	if blank(e.SessionID) || blank(e.Harness) || e.Timestamp.IsZero() {
		return errors.New("session_id, harness and timestamp are required")
	}
	if e.Machine != "" && e.Machine != machineID {
		return errors.New("machine does not match machine_id")
	}
	if u := e.Usage; u != nil {
		if u.SessionID != e.SessionID || u.Harness != e.Harness {
			return errors.New("usage does not match session")
		}
		if min(u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens) < 0 {
			return errors.New("negative token count")
		}
	}
	if e.ExitReason != "" || e.Kind == EventExited {
		switch e.ExitReason {
		case ExitClean, ExitTransientError, ExitQuotaExhausted, ExitSafetyClassifier, ExitFatal:
		default:
			return errors.New("invalid exit_reason")
		}
	}
	switch e.Kind {
	case EventLaunched, EventTurnStarted, EventToolCall, EventCLIVerb, EventTurnFinished,
		EventSessionIdle, EventCompacting, EventSessionCompacted, EventSessionRotated,
		EventExited, EventInteractiveRegister, EventInteractiveUnregister:
	case EventUsageSample:
		if e.Usage == nil {
			return errors.New("missing usage sample")
		}
	default:
		return errors.New("unknown session event")
	}
	return nil
}
