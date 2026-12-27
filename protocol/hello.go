package protocol

import "errors"

type Hello struct {
	MachineID    string            `json:"machine_id"`
	Name         string            `json:"name"`
	OS           string            `json:"os"`
	Arch         string            `json:"arch"`
	ProxyVersion string            `json:"proxy_version"`
	Harnesses    []HarnessInfo     `json:"harnesses,omitempty"`
	Accounts     []ProviderAccount `json:"accounts,omitempty"`
	Modules      []ModuleManifest  `json:"modules,omitempty"`
}

type HarnessInfo struct {
	Name         string       `json:"name"`
	Version      string       `json:"version,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
	Models       []ModelInfo  `json:"models,omitempty"`
}

type Capabilities struct {
	SupportsResume          bool                  `json:"supports_resume"`
	SupportsMCP             bool                  `json:"supports_mcp"`
	SupportsNativeSubagents bool                  `json:"supports_native_subagents"`
	SupportsNativeCompact   bool                  `json:"supports_native_compact"`
	SupportsNativeHooks     bool                  `json:"supports_native_hooks"`
	SupportsNativeSkills    bool                  `json:"supports_native_skills"`
	SupportsUsageAPI        bool                  `json:"supports_usage_api"`
	SupportsEffort          bool                  `json:"supports_effort"`
	SupportsSandboxDisable  bool                  `json:"supports_sandbox_disable"`
	SupportsMemoryDisable   bool                  `json:"supports_memory_disable"`
	SupportsDirectImages    bool                  `json:"supports_direct_images"`
	SupportsSteer           bool                  `json:"supports_steer"`
	SupportedQueuedPolicies []QueuedMessagePolicy `json:"supported_queued_policies,omitempty"`
}

type ModelInfo struct {
	ID               string   `json:"id"`
	DisplayName      string   `json:"display_name"`
	MaxContextTokens int      `json:"max_context_tokens"`
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
	DefaultEffort    string   `json:"default_effort,omitempty"`
}

type ProviderAccount struct {
	Provider     string `json:"provider"`
	AccountID    string `json:"account_id"`
	AccountLabel string `json:"account_label"`
	SignedIn     bool   `json:"signed_in"`
}

const ModuleTransportProxy = "proxy"

type ModuleManifest struct {
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Transport     string            `json:"transport"`
	Machines      []string          `json:"machines,omitempty"`
	SocketPath    string            `json:"socket_path,omitempty"`
	ServiceURL    string            `json:"service_url,omitempty"`
	OpenAPIPath   string            `json:"openapi_path,omitempty"`
	WebhookPath   string            `json:"webhook_path,omitempty"`
	EventsPath    string            `json:"events_path,omitempty"`
	Events        []string          `json:"events,omitempty"`
	EventOps      map[string]string `json:"event_ops,omitempty"`
	AuthHeader    string            `json:"auth_header,omitempty"`
	AuthKeyFile   string            `json:"auth_key_file,omitempty"`
	DeliverOp     string            `json:"deliver_op,omitempty"`
	InboundEvents []string          `json:"inbound_events,omitempty"`
	TargetProject string            `json:"target_project,omitempty"`
}

type HelloAck struct {
	MachineID        string `json:"machine_id"`
	ServerVersion    string `json:"server_version,omitempty"`
	HeartbeatSeconds int    `json:"heartbeat_seconds,omitempty"`
}

func (Hello) FrameType() FrameType    { return TypeHello }
func (HelloAck) FrameType() FrameType { return TypeHelloAck }

func (h Hello) validate(machineID string) error {
	if h.MachineID != machineID || blank(h.Name) || blank(h.OS) || blank(h.Arch) || blank(h.ProxyVersion) {
		return errors.New("invalid machine identity or proxy version")
	}
	for _, harness := range h.Harnesses {
		if blank(harness.Name) {
			return errors.New("missing harness name")
		}
		for _, policy := range harness.Capabilities.SupportedQueuedPolicies {
			if !policy.Valid() {
				return errors.New("invalid queued policy")
			}
		}
		if err := validateModels(harness.Models); err != nil {
			return err
		}
	}
	for _, account := range h.Accounts {
		if blank(account.Provider) || (account.SignedIn && blank(account.AccountID)) {
			return errors.New("invalid provider account")
		}
	}
	for _, module := range h.Modules {
		if blank(module.Name) || module.Transport != ModuleTransportProxy {
			return errors.New("expected named proxy module")
		}
	}
	return nil
}

func validateModels(models []ModelInfo) error {
	for _, m := range models {
		if blank(m.ID) || m.MaxContextTokens < 0 {
			return errors.New("invalid model id or context size")
		}
	}
	return nil
}

func (h HelloAck) validate(machineID string) error {
	if h.MachineID != machineID || h.HeartbeatSeconds < 0 {
		return errors.New("invalid machine_id or heartbeat interval")
	}
	return nil
}
