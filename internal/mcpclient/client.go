// Package mcpclient implements the Streamable HTTP MCP client over mTLS plus
// pre-launch capability/login guards and disconnect/reconnect ownership checks.
package mcpclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/config"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

const maxMCPResponseBytes = 8 << 20

var (
	ErrProjectNotShared = errors.New("project is not shared in proxy.toml")
	ErrRoleDenied       = errors.New("role is not permitted by proxy.toml")
	ErrCapabilityDenied = errors.New("required capability is not permitted by proxy.toml")
	ErrStaleRevision    = errors.New("applied settings revision is behind required revision")
	ErrMissingLogin     = errors.New("required subscription login or model is unavailable")
)

// Client calls Main's stateless Streamable HTTP MCP endpoint over mTLS.
type Client struct {
	endpoint   string
	httpClient *http.Client
	seq        atomic.Int64
}

// New constructs an MCP client pointing at <daemonURL>/mcp.
func New(daemonURL string, tlsCfg *tls.Config, httpClient *http.Client) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(daemonURL), "/")
	if base == "" {
		return nil, errors.New("daemon URL is required")
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: tlsCfg,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Client{
		endpoint:   base + "/mcp",
		httpClient: httpClient,
	}, nil
}

// Initialize performs the MCP initialize handshake.
func (c *Client) Initialize(ctx context.Context) (json.RawMessage, error) {
	return c.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "continuum-proxy", "version": v1.Version},
	})
}

// ListTools calls tools/list and returns the server's tool definitions.
func (c *Client) ListTools(ctx context.Context) (v1.ListToolsResult, error) {
	var out v1.ListToolsResult
	raw, err := c.rpc(ctx, "tools/list", nil)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode tools/list: %w", err)
	}
	return out, nil
}

// RequestWork calls Main's request_work MCP tool.
func (c *Client) RequestWork(ctx context.Context, params v1.RequestWorkParams) (v1.RequestWorkResult, error) {
	var out v1.RequestWorkResult
	err := c.callTool(ctx, v1.ToolRequestWork, params, &out)
	return out, err
}

// CheckAssignment calls Main's check_assignment MCP tool.
func (c *Client) CheckAssignment(ctx context.Context, params v1.CheckAssignmentParams) (v1.CheckAssignmentResult, error) {
	var out v1.CheckAssignmentResult
	err := c.callTool(ctx, v1.ToolCheckAssignment, params, &out)
	return out, err
}

// ReportResult calls Main's report_result MCP tool.
func (c *Client) ReportResult(ctx context.Context, params v1.ReportResultParams) (v1.ReportResultResult, error) {
	var out v1.ReportResultResult
	err := c.callTool(ctx, v1.ToolReportResult, params, &out)
	return out, err
}

func (c *Client) callTool(ctx context.Context, name string, args, out any) error {
	argBytes, err := json.Marshal(args)
	if err != nil {
		return err
	}
	raw, err := c.rpc(ctx, "tools/call", v1.CallToolParams{
		Name:      name,
		Arguments: argBytes,
	})
	if err != nil {
		return err
	}
	var callRes v1.CallToolResult
	if err := json.Unmarshal(raw, &callRes); err != nil {
		return fmt.Errorf("decode %s tool result: %w", name, err)
	}
	if callRes.IsError {
		msg := name + " failed"
		if len(callRes.Content) > 0 && callRes.Content[0].Text != "" {
			msg = callRes.Content[0].Text
		}
		return errors.New(msg)
	}
	payload := callRes.StructuredContent
	if len(payload) == 0 && len(callRes.Content) > 0 {
		payload = []byte(callRes.Content[0].Text)
	}
	if len(payload) == 0 {
		return fmt.Errorf("%s returned empty structuredContent", name)
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("decode %s structuredContent: %w", name, err)
	}
	return nil
}

func (c *Client) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := json.RawMessage(fmt.Sprintf("%d", c.seq.Add(1)))
	req := v1.JSONRPCRequest{
		JSONRPC: v1.JSONRPCVersion,
		ID:      id,
		Method:  method,
	}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		req.Params = raw
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("mcp %s: %w", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mcp %s returned %s: %s", method, resp.Status, strings.TrimSpace(string(data)))
	}
	var rpcResp v1.JSONRPCResponse
	if err := json.Unmarshal(data, &rpcResp); err != nil {
		return nil, fmt.Errorf("decode mcp %s response: %w", method, err)
	}
	if rpcResp.JSONRPC != v1.JSONRPCVersion {
		return nil, fmt.Errorf("unexpected JSON-RPC version %q", rpcResp.JSONRPC)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp %s error %d: %s", method, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

// AssignmentContext captures every policy input checked before launching or resuming a role.
type AssignmentContext struct {
	JobID                string
	TaskID               string
	AssignmentVersion    int64
	Project              string
	Role                 string
	Provider             string
	Model                string
	RequiredCapabilities []string
	RequiredRevision     int64
	Shared               bool
	Paused               bool
	WaitReason           string
}

// WorkerHooks connects the reconnect guard to local worker lifecycle and settings sync.
type WorkerHooks struct {
	ApplySettings func(ctx context.Context, expectedRevision int64) error
	Pause         func(AssignmentContext) error
	Resume        func(context.Context, AssignmentContext) error
	Discard       func(AssignmentContext) error
}

// ReconnectDecision records the outcome for one paused assignment after reconnect.
type ReconnectDecision struct {
	TaskID   string
	Decision string
	Reason   string
	Err      error
}

// ToolCaller abstracts the MCP calls used by Guard so tests can stand in cleanly.
type ToolCaller interface {
	CheckAssignment(context.Context, v1.CheckAssignmentParams) (v1.CheckAssignmentResult, error)
	ReportResult(context.Context, v1.ReportResultParams) (v1.ReportResultResult, error)
}

// Guard enforces pre-launch checks (sharing, proxy.toml grants, settings revision,
// login and model availability) and pauses/verifies workers across disconnects.
type Guard struct {
	mu          sync.Mutex
	mcp         ToolCaller
	machineID   string
	machineName string
	cfg         *config.Config
	revision    int64
	logins      []v1.ProviderLogin
	unavailable map[string]string // project\x00role -> issue string
	tracked     map[string]AssignmentContext
	hooks       WorkerHooks
}

// NewGuard creates a Guard bound to this machine's proxy.toml and MCP client.
func NewGuard(mcp ToolCaller, machineID string, cfg *config.Config, initialRevision int64, logins []v1.ProviderLogin, hooks WorkerHooks) *Guard {
	name := cfg.MachineName
	if name == "" {
		name = machineID
	}
	return &Guard{
		mcp:         mcp,
		machineID:   machineID,
		machineName: name,
		cfg:         cfg,
		revision:    initialRevision,
		logins:      slices.Clone(logins),
		unavailable: map[string]string{},
		tracked:     map[string]AssignmentContext{},
		hooks:       hooks,
	}
}

// AppliedRevision returns the latest settings revision applied on this proxy.
func (g *Guard) AppliedRevision() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revision
}

// SetAppliedRevision updates the locally applied settings revision.
func (g *Guard) SetAppliedRevision(rev int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rev > g.revision {
		g.revision = rev
	}
}

// UpdateConfig replaces the active proxy.toml snapshot used for capability checks.
func (g *Guard) UpdateConfig(cfg *config.Config) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cfg = cfg
}

// RefreshLogins replaces local subscription login state and clears recovered role blocks.
func (g *Guard) RefreshLogins(logins []v1.ProviderLogin) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.logins = slices.Clone(logins)
	// Clear unavailable entries unconditionally when fresh probe data arrives;
	// CheckPreLaunch will re-mark any role whose required login is still missing.
	clear(g.unavailable)
}

// UnavailableRoles returns a copy of locally unavailable project/role issue messages.
func (g *Guard) UnavailableRoles() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]string, len(g.unavailable))
	for k, v := range g.unavailable {
		out[k] = v
	}
	return out
}

// IsRoleUnavailable reports whether project/role is currently blocked for missing login.
func (g *Guard) IsRoleUnavailable(project, role string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	reason, ok := g.unavailable[roleKey(project, role)]
	return reason, ok
}

// CheckPreLaunch validates sharing, proxy.toml allowed_roles/capabilities, applied
// settings revision, model availability, and subscription login before launching or
// resuming any role. On missing login or model, it marks the role unavailable locally
// and reports blocked status with MissingLoginIssue to Main.
func (g *Guard) CheckPreLaunch(ctx context.Context, a AssignmentContext) error {
	g.mu.Lock()
	cfg := g.cfg
	rev := g.revision
	logins := slices.Clone(g.logins)
	machineID := g.machineID
	machineName := g.machineName
	g.mu.Unlock()

	if !a.Shared {
		return fmt.Errorf("%w: %s", ErrProjectNotShared, a.Project)
	}
	proj, ok := cfg.Projects[a.Project]
	if !ok {
		return fmt.Errorf("%w: %s not configured", ErrProjectNotShared, a.Project)
	}
	if !slices.Contains(proj.AllowedRoles, a.Role) {
		return fmt.Errorf("%w: role %q on project %q", ErrRoleDenied, a.Role, a.Project)
	}
	requiredCaps := a.RequiredCapabilities
	if len(requiredCaps) == 0 {
		requiredCaps = []string{"git"}
	}
	for _, capName := range requiredCaps {
		if !slices.Contains(proj.Capabilities, capName) {
			return fmt.Errorf("%w: capability %q on project %q", ErrCapabilityDenied, capName, a.Project)
		}
	}
	if rev < a.RequiredRevision {
		return fmt.Errorf("%w: have %d, need %d", ErrStaleRevision, rev, a.RequiredRevision)
	}
	if !loginSupports(logins, a.Provider, a.Model) {
		issue := v1.MissingLoginIssue{
			Machine: machineName,
			Role:    a.Role,
			Project: a.Project,
		}
		g.mu.Lock()
		g.unavailable[roleKey(a.Project, a.Role)] = issue.String()
		g.mu.Unlock()
		if g.mcp != nil && a.JobID != "" && a.TaskID != "" {
			_, reportErr := g.mcp.ReportResult(ctx, v1.ReportResultParams{
				JobID:             a.JobID,
				TaskID:            a.TaskID,
				MachineID:         machineID,
				AssignmentVersion: a.AssignmentVersion,
				Outcome:           v1.OutcomeBlocked,
				BlockedReason:     issue.String(),
				MissingLogin:      &issue,
			})
			if reportErr != nil {
				return fmt.Errorf("%w: %s (report_result failed: %v)", ErrMissingLogin, issue.String(), reportErr)
			}
		}
		return fmt.Errorf("%w: %s", ErrMissingLogin, issue.String())
	}

	g.mu.Lock()
	delete(g.unavailable, roleKey(a.Project, a.Role))
	g.mu.Unlock()
	return nil
}

// Track registers a running remote worker for disconnect pause and reconnect verification.
func (g *Guard) Track(a AssignmentContext) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a.Paused = false
	a.WaitReason = ""
	g.tracked[a.TaskID] = a
}

// Untrack removes a finished or discarded assignment.
func (g *Guard) Untrack(taskID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.tracked, taskID)
}

// Tracked returns a snapshot of tracked assignments.
func (g *Guard) Tracked() []AssignmentContext {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AssignmentContext, 0, len(g.tracked))
	for _, a := range g.tracked {
		out = append(out, a)
	}
	return out
}

// OnDisconnect immediately pauses every running remote worker so no stale worker
// writes after losing contact with Main.
func (g *Guard) OnDisconnect() []error {
	g.mu.Lock()
	var toPause []AssignmentContext
	for id, a := range g.tracked {
		if !a.Paused {
			a.Paused = true
			g.tracked[id] = a
			toPause = append(toPause, a)
		}
	}
	pauseFn := g.hooks.Pause
	g.mu.Unlock()

	var errs []error
	if pauseFn != nil {
		for _, a := range toPause {
			if err := pauseFn(a); err != nil {
				errs = append(errs, fmt.Errorf("pause %s: %w", a.TaskID, err))
			}
		}
	}
	return errs
}

// OnReconnect applies the latest settings revision from Main, verifies ownership
// of every paused assignment with check_assignment, resumes confirmed work (only
// after re-running CheckPreLaunch), keeps waiting work paused, and cleanly discards
// reassigned work.
func (g *Guard) OnReconnect(ctx context.Context, expectedRevision int64) ([]ReconnectDecision, error) {
	g.mu.Lock()
	currentRev := g.revision
	applyFn := g.hooks.ApplySettings
	g.mu.Unlock()

	if expectedRevision > currentRev {
		if applyFn != nil {
			if err := applyFn(ctx, expectedRevision); err != nil {
				return nil, fmt.Errorf("apply settings revision %d: %w", expectedRevision, err)
			}
		}
		g.SetAppliedRevision(expectedRevision)
	}

	g.mu.Lock()
	var paused []AssignmentContext
	for _, a := range g.tracked {
		if a.Paused {
			paused = append(paused, a)
		}
	}
	rev := g.revision
	machineID := g.machineID
	resumeFn := g.hooks.Resume
	discardFn := g.hooks.Discard
	g.mu.Unlock()

	decisions := make([]ReconnectDecision, 0, len(paused))
	for _, a := range paused {
		res, err := g.mcp.CheckAssignment(ctx, v1.CheckAssignmentParams{
			JobID:             a.JobID,
			TaskID:            a.TaskID,
			MachineID:         machineID,
			AssignmentVersion: a.AssignmentVersion,
			AppliedRevision:   rev,
		})
		if err != nil {
			decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionWait, Err: err})
			continue
		}
		switch res.Decision {
		case v1.DecisionConfirm:
			if res.RequiredRevision > a.RequiredRevision {
				a.RequiredRevision = res.RequiredRevision
			}
			if err := g.CheckPreLaunch(ctx, a); err != nil {
				decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionWait, Reason: err.Error(), Err: err})
				continue
			}
			if resumeFn != nil {
				if err := resumeFn(ctx, a); err != nil {
					decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionWait, Reason: err.Error(), Err: err})
					continue
				}
			}
			g.mu.Lock()
			a.Paused = false
			a.WaitReason = ""
			g.tracked[a.TaskID] = a
			g.mu.Unlock()
			decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionConfirm})

		case v1.DecisionWait:
			g.mu.Lock()
			a.Paused = true
			a.WaitReason = res.Reason
			g.tracked[a.TaskID] = a
			g.mu.Unlock()
			decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionWait, Reason: res.Reason})

		case v1.DecisionReassigned:
			var discardErr error
			if discardFn != nil {
				discardErr = discardFn(a)
			}
			g.Untrack(a.TaskID)
			decisions = append(decisions, ReconnectDecision{TaskID: a.TaskID, Decision: v1.DecisionReassigned, Reason: res.Reason, Err: discardErr})

		default:
			decisions = append(decisions, ReconnectDecision{
				TaskID:   a.TaskID,
				Decision: v1.DecisionWait,
				Reason:   fmt.Sprintf("unknown check_assignment decision %q", res.Decision),
			})
		}
	}
	return decisions, nil
}

func loginSupports(logins []v1.ProviderLogin, provider, model string) bool {
	for _, l := range logins {
		if !l.SignedIn || strings.TrimSpace(l.AccountID) == "" || strings.TrimSpace(l.Provider) == "" {
			continue
		}
		if provider != "" && l.Provider != provider {
			continue
		}
		if model != "" && !slices.Contains(l.AvailableModels, model) {
			continue
		}
		return true
	}
	return false
}

func roleKey(project, role string) string {
	return project + "\x00" + role
}
