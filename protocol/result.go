package protocol

import (
	"errors"
	"time"
)

type SessionResult struct {
	Handle     *SessionHandle      `json:"handle,omitempty"`
	Compact    *CompactResult      `json:"compact,omitempty"`
	Activity   *ActivityReport     `json:"activity,omitempty"`
	Transcript []TranscriptMessage `json:"transcript,omitzero"`
	Usage      *UsageReport        `json:"usage,omitempty"`
	Models     []ModelInfo         `json:"models,omitzero"`
}

type SessionHandle struct {
	SessionID          string              `json:"session_id"`
	Harness            string              `json:"harness"`
	SupervisorID       string              `json:"supervisor_id"`
	ConfigDir          string              `json:"config_dir,omitempty"`
	StateDir           string              `json:"state_dir,omitempty"`
	StartedAt          time.Time           `json:"started_at"`
	RenderedHooks      []RenderedHook      `json:"rendered_hooks,omitempty"`
	RenderedExtensions []RenderedExtension `json:"rendered_extensions,omitempty"`
	SkillLinks         []string            `json:"skill_links,omitempty"`
	FilesWritten       []string            `json:"files_written,omitempty"`
}

type RenderedHook struct {
	Name       string `json:"name"`
	Trigger    string `json:"trigger"`
	Status     string `json:"status"`
	TargetPath string `json:"target_path,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type RenderedExtension struct {
	Name       string   `json:"name"`
	Resolution string   `json:"resolution"`
	TargetPath string   `json:"target_path,omitempty"`
	CLICommand []string `json:"cli_command,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

type CompactResult struct {
	SessionID       string    `json:"session_id"`
	Method          string    `json:"method"`
	Summary         string    `json:"summary"`
	BeforeTokens    int       `json:"before_tokens"`
	AfterTokens     int       `json:"after_tokens"`
	NewSessionID    string    `json:"new_session_id"`
	OldSupervisorID string    `json:"old_supervisor_id,omitempty"`
	NewSupervisorID string    `json:"new_supervisor_id,omitempty"`
	CompactedAt     time.Time `json:"compacted_at"`
}

type ActivityState string

const (
	StateIdle       ActivityState = "idle"
	StateWarm       ActivityState = "warm"
	StateRunning    ActivityState = "running"
	StateWaiting    ActivityState = "waiting"
	StateCompacting ActivityState = "compacting"
	StateExited     ActivityState = "exited"
)

type ActivityReport struct {
	SessionID     string        `json:"session_id"`
	State         ActivityState `json:"state"`
	LastEventAt   time.Time     `json:"last_event_at"`
	LastTool      string        `json:"last_tool,omitempty"`
	CurrentTurn   int           `json:"current_turn"`
	ContextTokens int           `json:"context_tokens"`
	Summary       string        `json:"summary,omitempty"`
}

type TranscriptMessage struct {
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	ToolName  string    `json:"tool_name,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

type UsageReport struct {
	Harness        string        `json:"harness"`
	SubscriptionID string        `json:"subscription_id"`
	Windows        []UsageWindow `json:"windows,omitempty"`
	Weights        TokenWeights  `json:"weights"`
	AllowPooling   bool          `json:"allow_pooling"`
	CollectedAt    time.Time     `json:"collected_at"`
}

type UsageWindow struct {
	Name     string    `json:"name"`
	Used     float64   `json:"used"`
	Limit    float64   `json:"limit"`
	Percent  float64   `json:"percent"`
	ResetsAt time.Time `json:"resets_at"`
}

type TokenWeights struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

func (SessionResult) FrameType() FrameType { return TypeSessionResult }

func (r SessionResult) RequestType() FrameType {
	var request FrameType
	for _, field := range [...]struct {
		typ FrameType
		set bool
	}{
		{TypeSessionLaunch, r.Handle != nil},
		{TypeSessionCompact, r.Compact != nil},
		{TypeSessionActivity, r.Activity != nil},
		{TypeSessionTranscript, r.Transcript != nil},
		{TypeSessionUsage, r.Usage != nil},
		{TypeModelsList, r.Models != nil},
	} {
		if field.set {
			if request != "" {
				return ""
			}
			request = field.typ
		}
	}
	return request
}

func (r SessionResult) validate(string) error {
	switch r.RequestType() {
	case TypeSessionLaunch:
		if blank(r.Handle.Harness) {
			return errors.New("missing harness")
		}
		return validateSessionID(r.Handle.SessionID)
	case TypeSessionCompact:
		return validateSessionID(r.Compact.SessionID)
	case TypeSessionActivity:
		switch r.Activity.State {
		case StateIdle, StateWarm, StateRunning, StateWaiting, StateCompacting, StateExited:
			return validateSessionID(r.Activity.SessionID)
		default:
			return errors.New("invalid activity state")
		}
	case TypeSessionTranscript:
		return nil
	case TypeSessionUsage:
		return validateUsage(r.Usage.Harness, r.Usage.SubscriptionID)
	case TypeModelsList:
		return validateModels(r.Models)
	default:
		return errors.New("expected exactly one session result")
	}
}
