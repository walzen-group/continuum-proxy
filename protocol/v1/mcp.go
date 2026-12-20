package v1

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	JSONRPCVersion      = "2.0"
	ToolRequestWork     = "request_work"
	ToolCheckAssignment = "check_assignment"
	ToolReportResult    = "report_result"

	DecisionConfirm    = "confirm"
	DecisionWait       = "wait"
	DecisionReassigned = "reassigned"
	OutcomeDone        = "done"
	OutcomeBlocked     = "blocked"
)

// JSONRPCRequest preserves string and numeric IDs. Notifications omit ID.
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type ListToolsResult struct {
	Tools []Tool `json:"tools"`
}

type Tool struct {
	Name         string             `json:"name"`
	Description  string             `json:"description"`
	InputSchema  *jsonschema.Schema `json:"inputSchema"`
	OutputSchema *jsonschema.Schema `json:"outputSchema"`
}

type CallToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type CallToolResult struct {
	Content           []TextContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError,omitempty"`
}

type TextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type RequestWorkParams struct {
	MachineID       string          `json:"machine_id"`
	Project         string          `json:"project"`
	AppliedRevision int64           `json:"applied_revision"`
	Capabilities    []string        `json:"capabilities"`
	AllowedRoles    []string        `json:"allowed_roles"`
	Logins          []ProviderLogin `json:"logins"`
}

type RequestWorkResult struct {
	Assigned          bool   `json:"assigned"`
	JobID             string `json:"job_id,omitempty"`
	TaskID            string `json:"task_id,omitempty"`
	AssignmentVersion int64  `json:"assignment_version,omitempty"`
	Role              string `json:"role,omitempty"`
	RequiredRevision  int64  `json:"required_revision,omitempty"`
	Branch            string `json:"branch,omitempty"`
	BaseCommit        string `json:"base_commit,omitempty"`
	WaitReason        string `json:"wait_reason,omitempty"`
}

type CheckAssignmentParams struct {
	JobID             string `json:"job_id"`
	TaskID            string `json:"task_id"`
	MachineID         string `json:"machine_id"`
	AssignmentVersion int64  `json:"assignment_version"`
	AppliedRevision   int64  `json:"applied_revision"`
}

type CheckAssignmentResult struct {
	Decision         string `json:"decision"`
	CurrentVersion   int64  `json:"current_version"`
	RequiredRevision int64  `json:"required_revision"`
	Reason           string `json:"reason,omitempty"`
}

type ReportResultParams struct {
	JobID             string             `json:"job_id"`
	TaskID            string             `json:"task_id"`
	MachineID         string             `json:"machine_id"`
	AssignmentVersion int64              `json:"assignment_version"`
	Outcome           string             `json:"outcome"`
	CommitSHA         string             `json:"commit_sha,omitempty"`
	TestReport        string             `json:"test_report,omitempty"`
	ResultText        string             `json:"result_text,omitempty"`
	BlockedReason     string             `json:"blocked_reason,omitempty"`
	MissingLogin      *MissingLoginIssue `json:"missing_login,omitempty"`
}

type ReportResultResult struct {
	Accepted    bool   `json:"accepted"`
	Duplicate   bool   `json:"duplicate"`
	Decision    string `json:"decision"`
	IssueRaised string `json:"issue_raised,omitempty"`
}

type MissingLoginIssue struct {
	Machine string `json:"machine"`
	Role    string `json:"role"`
	Project string `json:"project"`
}

func (i MissingLoginIssue) String() string {
	return fmt.Sprintf("%s cannot run %s for %s. Sign in to the required subscription on %s.", i.Machine, i.Role, i.Project, i.Machine)
}

// ToolSchemas builds the tools/list entries from the same types used for
// tools/call. Each invocation returns independent schemas.
func ToolSchemas() []Tool {
	check := schema[CheckAssignmentResult]()
	check.Properties["decision"].Enum = []any{DecisionConfirm, DecisionWait, DecisionReassigned}
	report := schema[ReportResultParams]()
	report.Properties["outcome"].Enum = []any{OutcomeDone, OutcomeBlocked}
	return []Tool{
		{ToolRequestWork, "Request an eligible assignment for the paired machine.", schema[RequestWorkParams](), schema[RequestWorkResult]()},
		{ToolCheckAssignment, "Confirm ownership before starting or resuming work.", schema[CheckAssignmentParams](), check},
		{ToolReportResult, "Submit the commit and test report or explain why the assignment is blocked.", report, schema[ReportResultResult]()},
	}
}

func schema[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	} // Only static protocol types, never caller input.
	return s
}
