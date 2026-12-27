package protocol

import "errors"

type SessionMode string

const (
	ModeAutonomous  SessionMode = "autonomous"
	ModeInteractive SessionMode = "interactive"
)

type SessionLaunch struct {
	SessionID           string            `json:"session_id"`
	Mode                SessionMode       `json:"mode"`
	Title               string            `json:"title,omitempty"`
	Role                string            `json:"role"`
	Tier                string            `json:"tier,omitempty"`
	Lifecycle           string            `json:"lifecycle,omitempty"`
	Project             string            `json:"project,omitempty"`
	ProjectKey          string            `json:"project_key,omitempty"`
	Room                string            `json:"room,omitempty"`
	TaskID              string            `json:"task_id,omitempty"`
	ParentGroupID       string            `json:"parent_group_id,omitempty"`
	Machine             string            `json:"machine,omitempty"`
	WorkingDir          string            `json:"working_dir,omitempty"`
	ConfigDir           string            `json:"config_dir,omitempty"`
	Harness             string            `json:"harness"`
	Model               string            `json:"model,omitempty"`
	Effort              string            `json:"effort,omitempty"`
	SubscriptionID      string            `json:"subscription_id,omitempty"`
	Compaction          CompactionPolicy  `json:"compaction,omitzero"`
	Instructions        string            `json:"instructions,omitempty"`
	InitialPrompt       string            `json:"initial_prompt,omitempty"`
	InitialImages       []PromptImage     `json:"initial_images,omitempty"`
	AllowedVerbs        []string          `json:"allowed_verbs,omitempty"`
	AllowedTools        []string          `json:"allowed_tools,omitempty"`
	ScopeSummary        string            `json:"scope_summary,omitempty"`
	Skills              []SkillSpec       `json:"skills,omitempty"`
	Extensions          []ExtensionSpec   `json:"extensions,omitempty"`
	Hooks               []HookSpec        `json:"hooks,omitempty"`
	Sandbox             SandboxProfile    `json:"sandbox,omitzero"`
	AutoMode            *AutoModeConfig   `json:"auto_mode,omitempty"`
	Daemon              DaemonBindings    `json:"daemon,omitzero"`
	DisableNativeMemory bool              `json:"disable_native_memory,omitempty"`
	Env                 map[string]string `json:"env,omitempty"`
}

type CompactionPolicy struct {
	AutoCompactTokens  int  `json:"auto_compact_tokens"`
	IdleCompactTokens  int  `json:"idle_compact_tokens"`
	IdleCompactMinutes int  `json:"idle_compact_minutes"`
	IdleCloseMinutes   *int `json:"idle_close_minutes"`
	IdleCloseSeconds   int  `json:"idle_close_seconds"`
}

type SkillSpec struct {
	Name        string `json:"name"`
	Dir         string `json:"dir"`
	OverrideDir string `json:"override_dir,omitempty"`
	ContentPath string `json:"content_path,omitempty"`
}

type ExtensionCLIFallback struct {
	Binary     string   `json:"binary,omitempty"`
	Subcommand string   `json:"subcommand,omitempty"`
	Args       []string `json:"args,omitempty"`
}

type ExtensionSpec struct {
	Name              string                `json:"name"`
	Description       string                `json:"description,omitempty"`
	Transport         string                `json:"transport"`
	Command           string                `json:"command,omitempty"`
	Args              []string              `json:"args,omitempty"`
	URL               string                `json:"url,omitempty"`
	Env               map[string]string     `json:"env,omitempty"`
	SecretRefs        []string              `json:"secret_refs,omitempty"`
	CLIVerb           string                `json:"cli_verb,omitempty"`
	CLIFallback       *ExtensionCLIFallback `json:"cli_fallback,omitempty"`
	OverrideDir       string                `json:"override_dir,omitempty"`
	StartupTimeoutSec float64               `json:"startup_timeout_sec,omitempty"`
}

type HookSpec struct {
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Trigger       string            `json:"trigger"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	Shell         bool              `json:"shell,omitempty"`
	MatchTools    []string          `json:"match_tools,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	FailurePolicy string            `json:"failure_policy"`
	OverrideDir   string            `json:"override_dir,omitempty"`
}

type SandboxProfile struct {
	Enabled              bool              `json:"enabled"`
	Shell                string            `json:"shell"`
	DisableNativeSandbox bool              `json:"disable_native_sandbox"`
	UnshareNet           bool              `json:"unshare_net,omitempty"`
	ReadOnlyPaths        []string          `json:"read_only_paths,omitempty"`
	ReadWritePaths       []string          `json:"read_write_paths,omitempty"`
	MaskedPaths          []string          `json:"masked_paths,omitempty"`
	ProxyURL             string            `json:"proxy_url,omitempty"`
	EnvAllowlist         []string          `json:"env_allowlist,omitempty"`
	Placeholders         map[string]string `json:"placeholders,omitempty"`
	Env                  map[string]string `json:"env,omitempty"`
}

type AutoModeConfig struct {
	Environment []string `json:"environment,omitempty"`
	Allow       []string `json:"allow,omitempty"`
	SoftDeny    []string `json:"soft_deny,omitempty"`
	HardDeny    []string `json:"hard_deny,omitempty"`
}

type DaemonBindings struct {
	SocketPath   string `json:"socket_path,omitempty"`
	SessionToken string `json:"session_token,omitempty"`
	ExchangerURL string `json:"exchanger_url,omitempty"`
	ProxyURL     string `json:"proxy_url,omitempty"`
}

func (SessionLaunch) FrameType() FrameType { return TypeSessionLaunch }

func (l SessionLaunch) validate(machineID string) error {
	if l.Machine != "" && l.Machine != machineID {
		return errors.New("machine does not match machine_id")
	}
	if blank(l.SessionID) || blank(l.Role) || blank(l.Harness) {
		return errors.New("session_id, role and harness are required")
	}
	if l.Mode != ModeAutonomous && l.Mode != ModeInteractive {
		return errors.New("invalid session mode")
	}
	return validateImages(l.InitialImages)
}
