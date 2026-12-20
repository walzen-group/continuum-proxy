package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/config"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

type fakeMCPServer struct {
	mu          sync.Mutex
	server      *httptest.Server
	reports     []v1.ReportResultParams
	checks      []v1.CheckAssignmentParams
	decisions   map[string]v1.CheckAssignmentResult
	onCheckCall func(v1.CheckAssignmentParams)
}

func newFakeMCPServer(t *testing.T) *fakeMCPServer {
	t.Helper()
	f := &fakeMCPServer{decisions: map[string]v1.CheckAssignmentResult{}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxy/mcp" {
			http.NotFound(w, r)
			return
		}
		var req v1.JSONRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		var out any
		switch req.Method {
		case "initialize":
			out = map[string]any{"protocolVersion": "2025-06-18"}
		case "tools/list":
			out = v1.ListToolsResult{Tools: v1.ToolSchemas()}
		case "tools/call":
			var params v1.CallToolParams
			_ = json.Unmarshal(req.Params, &params)
			switch params.Name {
			case v1.ToolRequestWork:
				data, _ := json.Marshal(v1.RequestWorkResult{Assigned: true, JobID: "job-1", TaskID: "t-1", AssignmentVersion: 1, Role: "coder"})
				out = v1.CallToolResult{StructuredContent: data, Content: []v1.TextContent{{Type: "text", Text: string(data)}}}
			case v1.ToolCheckAssignment:
				var q v1.CheckAssignmentParams
				_ = json.Unmarshal(params.Arguments, &q)
				f.mu.Lock()
				f.checks = append(f.checks, q)
				dec, ok := f.decisions[q.TaskID]
				cb := f.onCheckCall
				f.mu.Unlock()
				if cb != nil {
					cb(q)
				}
				if !ok {
					dec = v1.CheckAssignmentResult{Decision: v1.DecisionReassigned}
				}
				data, _ := json.Marshal(dec)
				out = v1.CallToolResult{StructuredContent: data, Content: []v1.TextContent{{Type: "text", Text: string(data)}}}
			case v1.ToolReportResult:
				var q v1.ReportResultParams
				_ = json.Unmarshal(params.Arguments, &q)
				f.mu.Lock()
				f.reports = append(f.reports, q)
				f.mu.Unlock()
				data, _ := json.Marshal(v1.ReportResultResult{Accepted: true, Decision: "accepted", IssueRaised: q.BlockedReason})
				out = v1.CallToolResult{StructuredContent: data, Content: []v1.TextContent{{Type: "text", Text: string(data)}}}
			}
		}
		raw, _ := json.Marshal(out)
		_ = json.NewEncoder(w).Encode(v1.JSONRPCResponse{JSONRPC: v1.JSONRPCVersion, ID: req.ID, Result: raw})
	}))
	t.Cleanup(f.server.Close)
	return f
}

func TestPreLaunchGuardRefusesMissingLoginAndDeniedTOMLCapability(t *testing.T) {
	srv := newFakeMCPServer(t)
	mcp, err := New(srv.server.URL+"/proxy", nil, srv.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:        t.TempDir(),
		MachineName: "Birch",
		Projects: map[string]config.ProjectConfig{
			"atlas": {AllowedRoles: []string{"atlas-coder"}, Capabilities: []string{"git"}},
		},
	}
	guard := NewGuard(mcp, "birch-1", cfg, 5, []v1.ProviderLogin{
		{Provider: "claude", AccountID: "claude:acct-1", SignedIn: false, AvailableModels: []string{"sonnet"}},
	}, WorkerHooks{})

	base := AssignmentContext{
		JobID:                "job-1",
		TaskID:               "task-b",
		AssignmentVersion:    2,
		Project:              "atlas",
		Role:                 "atlas-coder",
		Provider:             "claude",
		Model:                "sonnet",
		RequiredCapabilities: []string{"git"},
		RequiredRevision:     5,
		Shared:               true,
	}

	// Missing sharing.
	unshared := base
	unshared.Shared = false
	if err := guard.CheckPreLaunch(t.Context(), unshared); !errors.Is(err, ErrProjectNotShared) {
		t.Fatalf("got %v, want ErrProjectNotShared", err)
	}

	// Denied role in proxy.toml.
	deniedRole := base
	deniedRole.Role = "admin-coder"
	if err := guard.CheckPreLaunch(t.Context(), deniedRole); !errors.Is(err, ErrRoleDenied) {
		t.Fatalf("got %v, want ErrRoleDenied", err)
	}

	// Denied capability in proxy.toml.
	deniedCap := base
	deniedCap.RequiredCapabilities = []string{"docker"}
	if err := guard.CheckPreLaunch(t.Context(), deniedCap); !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("got %v, want ErrCapabilityDenied", err)
	}

	// Stale settings revision.
	stale := base
	stale.RequiredRevision = 8
	if err := guard.CheckPreLaunch(t.Context(), stale); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("got %v, want ErrStaleRevision", err)
	}

	// Missing login must refuse execution, mark role unavailable locally, and report blocked.
	if err := guard.CheckPreLaunch(t.Context(), base); !errors.Is(err, ErrMissingLogin) {
		t.Fatalf("got %v, want ErrMissingLogin", err)
	}
	if reason, unavailable := guard.IsRoleUnavailable("atlas", "atlas-coder"); !unavailable || reason == "" {
		t.Fatalf("expected atlas/atlas-coder marked unavailable locally")
	}
	srv.mu.Lock()
	if len(srv.reports) != 1 || srv.reports[0].Outcome != v1.OutcomeBlocked || srv.reports[0].MissingLogin == nil {
		srv.mu.Unlock()
		t.Fatalf("expected blocked report with missing_login issue, got %+v", srv.reports)
	}
	issue := srv.reports[0].MissingLogin
	srv.mu.Unlock()
	if issue.Machine != "Birch" || issue.Role != "atlas-coder" || issue.Project != "atlas" {
		t.Fatalf("unexpected missing_login issue: %+v", issue)
	}

	// Signed in but missing the requested model must also refuse and report blocked.
	guard.RefreshLogins([]v1.ProviderLogin{
		{Provider: "claude", AccountID: "claude:acct-1", SignedIn: true, AvailableModels: []string{"haiku"}},
	})
	if err := guard.CheckPreLaunch(t.Context(), base); !errors.Is(err, ErrMissingLogin) {
		t.Fatalf("expected ErrMissingLogin for missing model, got %v", err)
	}

	// Restoring login + model clears the local block and allows launch.
	guard.RefreshLogins([]v1.ProviderLogin{
		{Provider: "claude", AccountID: "claude:acct-1", SignedIn: true, AvailableModels: []string{"sonnet"}},
	})
	if err := guard.CheckPreLaunch(t.Context(), base); err != nil {
		t.Fatalf("expected launch allowed after login restored, got %v", err)
	}
	if _, unavailable := guard.IsRoleUnavailable("atlas", "atlas-coder"); unavailable {
		t.Fatal("expected unavailable flag cleared after login restored")
	}
}

func TestDisconnectPausesAndReconnectChecksAssignmentOwnership(t *testing.T) {
	srv := newFakeMCPServer(t)
	srv.decisions["task-confirm"] = v1.CheckAssignmentResult{Decision: v1.DecisionConfirm, CurrentVersion: 1, RequiredRevision: 9}
	srv.decisions["task-wait"] = v1.CheckAssignmentResult{Decision: v1.DecisionWait, CurrentVersion: 1, RequiredRevision: 9, Reason: "handoff in progress"}
	srv.decisions["task-reassigned"] = v1.CheckAssignmentResult{Decision: v1.DecisionReassigned, CurrentVersion: 2, Reason: "reassigned to cedar"}

	mcp, err := New(srv.server.URL+"/proxy", nil, srv.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:        t.TempDir(),
		MachineName: "Birch",
		Projects: map[string]config.ProjectConfig{
			"atlas": {AllowedRoles: []string{"atlas-coder"}, Capabilities: []string{"git"}},
		},
	}

	var mu sync.Mutex
	var events []string
	var paused, resumed, discarded []string
	appliedRev := int64(5)

	srv.onCheckCall = func(q v1.CheckAssignmentParams) {
		mu.Lock()
		defer mu.Unlock()
		if q.AppliedRevision != 9 {
			t.Errorf("check_assignment saw applied_revision=%d, want 9", q.AppliedRevision)
		}
		events = append(events, "check:"+q.TaskID)
	}

	guard := NewGuard(mcp, "birch-1", cfg, 5, []v1.ProviderLogin{
		{Provider: "claude", AccountID: "claude:acct-1", SignedIn: true, AvailableModels: []string{"sonnet"}},
	}, WorkerHooks{
		ApplySettings: func(_ context.Context, rev int64) error {
			mu.Lock()
			defer mu.Unlock()
			appliedRev = rev
			events = append(events, "apply_settings")
			return nil
		},
		Pause: func(a AssignmentContext) error {
			mu.Lock()
			defer mu.Unlock()
			paused = append(paused, a.TaskID)
			return nil
		},
		Resume: func(_ context.Context, a AssignmentContext) error {
			mu.Lock()
			defer mu.Unlock()
			resumed = append(resumed, a.TaskID)
			return nil
		},
		Discard: func(a AssignmentContext) error {
			mu.Lock()
			defer mu.Unlock()
			discarded = append(discarded, a.TaskID)
			return nil
		},
	})

	for _, id := range []string{"task-confirm", "task-wait", "task-reassigned"} {
		guard.Track(AssignmentContext{
			JobID:                "job-1",
			TaskID:               id,
			AssignmentVersion:    1,
			Project:              "atlas",
			Role:                 "atlas-coder",
			Provider:             "claude",
			Model:                "sonnet",
			RequiredCapabilities: []string{"git"},
			RequiredRevision:     5,
			Shared:               true,
		})
	}

	if errs := guard.OnDisconnect(); len(errs) != 0 {
		t.Fatalf("unexpected pause errors: %v", errs)
	}
	slices.Sort(paused)
	if !slices.Equal(paused, []string{"task-confirm", "task-reassigned", "task-wait"}) {
		t.Fatalf("paused=%v", paused)
	}

	decisions, err := guard.OnReconnect(t.Context(), 9)
	if err != nil {
		t.Fatalf("reconnect failed: %v", err)
	}
	if len(decisions) != 3 {
		t.Fatalf("expected 3 decisions, got %+v", decisions)
	}
	if appliedRev != 9 || len(events) == 0 || events[0] != "apply_settings" {
		t.Fatalf("expected settings applied before ownership checks; appliedRev=%d events=%v", appliedRev, events)
	}
	if !slices.Equal(resumed, []string{"task-confirm"}) {
		t.Fatalf("resumed=%v, want [task-confirm]", resumed)
	}
	if !slices.Equal(discarded, []string{"task-reassigned"}) {
		t.Fatalf("discarded=%v, want [task-reassigned]", discarded)
	}

	var remaining []string
	for _, a := range guard.Tracked() {
		remaining = append(remaining, a.TaskID)
		if a.TaskID == "task-confirm" && a.Paused {
			t.Fatal("task-confirm should no longer be paused")
		}
		if a.TaskID == "task-wait" && (!a.Paused || a.WaitReason != "handoff in progress") {
			t.Fatalf("task-wait should stay paused with reason, got %+v", a)
		}
	}
	slices.Sort(remaining)
	if !slices.Equal(remaining, []string{"task-confirm", "task-wait"}) {
		t.Fatalf("remaining=%v, want [task-confirm task-wait]", remaining)
	}
}
