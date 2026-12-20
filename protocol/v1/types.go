// Package v1 defines the JSON messages shared by Continuum and a paired proxy.
// A WebSocket frame contains one Envelope. A reply repeats the request ID.
// Pairing and MCP use HTTP directly, without an Envelope.
package v1

import "encoding/json"

const Version = "v1"

type MessageKind string

const (
	KindHello                   MessageKind = "hello"
	KindHelloAck                MessageKind = "hello_ack"
	KindHarnessRequest          MessageKind = "harness_request"
	KindHarnessResponse         MessageKind = "harness_response"
	KindCLIForwardRequest       MessageKind = "cli_forward_request"
	KindCLIForwardResponse      MessageKind = "cli_forward_response"
	KindRoomSnapshot            MessageKind = "room_snapshot"
	KindRoomDetachRequest       MessageKind = "room_detach_request"
	KindRoomReadRequest         MessageKind = "room_read_request"
	KindRoomReadResponse        MessageKind = "room_read_response"
	KindAttachmentTransfer      MessageKind = "attachment_transfer"
	KindTranscriptRequest       MessageKind = "transcript_request"
	KindTranscriptResponse      MessageKind = "transcript_response"
	KindReviewProbeRequest      MessageKind = "review_probe_request"
	KindReviewProbeResponse     MessageKind = "review_probe_response"
	KindCheckPathRequest        MessageKind = "check_path_request"
	KindCheckPathResponse       MessageKind = "check_path_response"
	KindHandoffSnapshotRequest  MessageKind = "handoff_snapshot_request"
	KindHandoffSnapshotResponse MessageKind = "handoff_snapshot_response"
	KindHandoffStageRequest     MessageKind = "handoff_stage_request"
	KindHandoffVerifyResponse   MessageKind = "handoff_verify_response"
	KindUpdateCommand           MessageKind = "update_command"
	KindProbeReport             MessageKind = "probe_report"
)

type Envelope struct {
	Version string          `json:"version"`
	ID      string          `json:"id"`
	Kind    MessageKind     `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

type Hello struct {
	MachineID       string                       `json:"machine_id"`
	MachineName     string                       `json:"machine_name"`
	Version         string                       `json:"version"`
	Commit          string                       `json:"commit"`
	OS              string                       `json:"os"`
	Arch            string                       `json:"arch"`
	AppliedRevision int64                        `json:"applied_revision"`
	Capabilities    map[string]ProjectCapability `json:"capabilities"`
	Functions       []string                     `json:"functions"`
	Logins          []ProviderLogin              `json:"logins"`
	ActiveSessions  []SessionRef                 `json:"active_sessions"`
}

type HelloAck struct {
	ServerVersion     string   `json:"server_version"`
	RequiredFunctions []string `json:"required_functions"`
	TargetCommit      string   `json:"target_commit"`
	TargetReleaseURL  string   `json:"target_release_url"`
	ExpectedRevision  int64    `json:"expected_revision"`
}

type SessionRef struct {
	SessionID int64  `json:"session_id"`
	AgentID   string `json:"agent_id"`
}

// ProviderLogin identifies a subscription by provider and account ID, never by its display label.
type ProviderLogin struct {
	Provider        string   `json:"provider"`
	AccountID       string   `json:"account_id"`
	AccountLabel    string   `json:"account_label"`
	SignedIn        bool     `json:"signed_in"`
	AvailableModels []string `json:"available_models"`
}

type ProjectCapability struct {
	Project      string   `json:"project"`
	AllowedRoles []string `json:"allowed_roles"`
	Capabilities []string `json:"capabilities"`
	ReadPaths    []string `json:"read_paths"`
	WritePaths   []string `json:"write_paths"`
}

// HarnessRequest selects start, prompt, compact, close, list, stopped, kept_folders, archive_workspaces, import or daemon_version.
type HarnessRequest struct {
	Method     string      `json:"method"`
	SessionID  int64       `json:"session_id,omitempty"`
	AgentID    string      `json:"agent_id,omitempty"`
	Start      *StartAgent `json:"start,omitempty"`
	Seat       *SeatBundle `json:"seat,omitempty"`
	Prompt     string      `json:"prompt,omitempty"`
	Delivery   string      `json:"delivery,omitempty"`
	Cwd        string      `json:"cwd,omitempty"`
	Transcript string      `json:"transcript,omitempty"`
	Provider   string      `json:"provider,omitempty"`
	Title      string      `json:"title,omitempty"`
}

type HarnessResponse struct {
	AgentID       string         `json:"agent_id,omitempty"`
	Live          []LiveAgent    `json:"live,omitempty"`
	Stopped       []StoppedAgent `json:"stopped,omitempty"`
	Folders       []string       `json:"folders,omitempty"`
	DaemonVersion string         `json:"daemon_version,omitempty"`
	Error         string         `json:"error,omitempty"`
}

type StartAgent struct {
	Title        string  `json:"title"`
	Provider     string  `json:"provider"`
	Mode         string  `json:"mode"`
	Model        string  `json:"model"`
	Effort       *string `json:"effort,omitempty"`
	Cwd          string  `json:"cwd"`
	Workspace    string  `json:"workspace"`
	Prompt       string  `json:"prompt"`
	SystemPrompt *string `json:"system_prompt,omitempty"`
	Harness      string  `json:"harness"`
	Role         string  `json:"role"`
	Project      string  `json:"project,omitempty"`
}

type LiveAgent struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type StoppedAgent struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Failed bool   `json:"failed"`
	Error  string `json:"error,omitempty"`
}

// SeatBundle uses paths relative to the seat directory. The receiver must reject paths outside it.
type SeatBundle struct {
	Files       map[string][]byte `json:"files"`
	Skills      map[string][]byte `json:"skills"`
	ReaderFiles map[string][]byte `json:"reader_files"`
}

type CLIForwardRequest struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

type CLIForwardResponse struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

type RoomSnapshot struct {
	Room     string            `json:"room"`
	Mode     string            `json:"mode"`
	Files    map[string][]byte `json:"files"`
	ReadOnly bool              `json:"read_only"`
}

type RoomDetachRequest struct {
	Room string `json:"room"`
}

type RoomReadRequest struct {
	Room      string `json:"room"`
	SessionID int64  `json:"session_id"`
	Path      string `json:"path"`
}

type RoomReadResponse struct {
	Content []byte `json:"content,omitempty"`
	Error   string `json:"error,omitempty"`
}

type AttachmentTransfer struct {
	Room          string `json:"room"`
	Name          string `json:"name"`
	Direction     string `json:"direction"`
	SHA256        string `json:"sha256"`
	ContentBase64 string `json:"content_base64"`
}

type TranscriptRequest struct {
	SessionID int64  `json:"session_id"`
	AgentID   string `json:"agent_id"`
	Offset    int64  `json:"offset"`
}

type TranscriptResponse struct {
	Content []byte `json:"content"`
	Offset  int64  `json:"offset"`
	Error   string `json:"error,omitempty"`
}

type ReviewProbeRequest struct {
	Folder string `json:"folder"`
}

type ReviewProbeResponse struct {
	Folder      string   `json:"folder"`
	Root        string   `json:"root"`
	Head        string   `json:"head"`
	Parent      string   `json:"parent"`
	History     []string `json:"history"`
	Uncommitted []string `json:"uncommitted"`
	Diff        string   `json:"diff"`
	Patch       string   `json:"patch"`
	Rules       string   `json:"rules"`
	DocLines    []string `json:"doc_lines"`
	Error       string   `json:"error,omitempty"`
}

type CheckPathRequest struct {
	SessionID int64  `json:"session_id"`
	Op        string `json:"op"`
	Path      string `json:"path"`
}

type CheckPathResponse struct {
	Allowed          bool   `json:"allowed"`
	BlockingSource   string `json:"blocking_source,omitempty"`
	BlockingRule     string `json:"blocking_rule,omitempty"`
	ProposedTOMLEdit string `json:"proposed_toml_edit,omitempty"`
}

type FileDigest struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type HandoffSnapshotRequest struct {
	Project           string `json:"project"`
	AssignmentVersion int64  `json:"assignment_version"`
}

type HandoffSnapshotResponse struct {
	Project           string                `json:"project"`
	AssignmentVersion int64                 `json:"assignment_version"`
	GitTip            string                `json:"git_tip"`
	GitBase           string                `json:"git_base"`
	IndexClean        bool                  `json:"index_clean"`
	EligibleFiles     map[string]FileDigest `json:"eligible_files"`
	DeletedPaths      []string              `json:"deleted_paths"`
	FileContents      map[string][]byte     `json:"file_contents"`
	Error             string                `json:"error,omitempty"`
}

type HandoffStageRequest struct {
	Project           string                `json:"project"`
	AssignmentVersion int64                 `json:"assignment_version"`
	GitTip            string                `json:"git_tip"`
	EligibleFiles     map[string]FileDigest `json:"eligible_files"`
	DeletedPaths      []string              `json:"deleted_paths"`
	FileContents      map[string][]byte     `json:"file_contents"`
}

// HandoffVerifyResponse reports the observed copy after staging. Main must recheck the assignment before switching writers.
type HandoffVerifyResponse struct {
	Project           string                `json:"project"`
	AssignmentVersion int64                 `json:"assignment_version"`
	GitTip            string                `json:"git_tip"`
	EligibleFiles     map[string]FileDigest `json:"eligible_files"`
	DeletedPaths      []string              `json:"deleted_paths"`
	MutagenClean      bool                  `json:"mutagen_clean"`
	Matches           bool                  `json:"matches"`
	MismatchDetail    string                `json:"mismatch_detail,omitempty"`
}

type UpdateCommand struct {
	TargetCommit      string   `json:"target_commit"`
	ReleaseURL        string   `json:"release_url"`
	RequiredFunctions []string `json:"required_functions"`
}

type ProbeReport struct {
	Commit             string   `json:"commit"`
	AvailableFunctions []string `json:"available_functions"`
	MissingFunctions   []string `json:"missing_functions"`
	RolledBack         bool     `json:"rolled_back"`
	Error              string   `json:"error,omitempty"`
}
