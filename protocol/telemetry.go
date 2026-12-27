package protocol

import (
	"errors"
	"time"
)

type UsageEntry struct {
	IdempotencyKey   string    `json:"idempotency_key"`
	MachineID        string    `json:"machine_id"`
	SubscriptionID   string    `json:"subscription_id"`
	Provider         string    `json:"provider,omitempty"`
	AccountID        string    `json:"account_id,omitempty"`
	Harness          string    `json:"harness"`
	Model            string    `json:"model"`
	Role             string    `json:"role,omitempty"`
	Project          string    `json:"project,omitempty"`
	Room             string    `json:"room,omitempty"`
	BudgetTag        string    `json:"budget_tag,omitempty"`
	TaskID           string    `json:"task_id,omitempty"`
	SessionID        string    `json:"session_id,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	DollarAmount     float64   `json:"dollar_amount,omitempty"`
	ExternalUsage    bool      `json:"external_usage,omitempty"`
	BudgetExempt     bool      `json:"budget_exempt,omitempty"`
	RecordedAt       time.Time `json:"recorded_at"`
}

type MeterSnapshot struct {
	IdempotencyKey string     `json:"idempotency_key"`
	MachineID      string     `json:"machine_id"`
	SubscriptionID string     `json:"subscription_id"`
	Provider       string     `json:"provider,omitempty"`
	AccountID      string     `json:"account_id,omitempty"`
	WindowKind     string     `json:"window_kind"`
	UsedPct        float64    `json:"used_pct"`
	LimitValue     float64    `json:"limit_value"`
	ResetsAt       *time.Time `json:"resets_at,omitempty"`
	Source         string     `json:"source,omitempty"`
	CapturedAt     time.Time  `json:"captured_at"`
}

func (UsageEntry) FrameType() FrameType    { return TypeUsageEntry }
func (MeterSnapshot) FrameType() FrameType { return TypeMeterSnapshot }

func (u UsageEntry) validate(machineID string) error {
	if u.MachineID != machineID || blank(u.IdempotencyKey) || u.RecordedAt.IsZero() {
		return errors.New("invalid machine_id, idempotency_key or recorded_at")
	}
	if min(u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens) < 0 {
		return errors.New("negative token count")
	}
	return validateAccount(u.SubscriptionID, u.Provider, u.AccountID)
}

func (m MeterSnapshot) validate(machineID string) error {
	if m.MachineID != machineID || blank(m.IdempotencyKey) || m.CapturedAt.IsZero() {
		return errors.New("invalid machine_id, idempotency_key or captured_at")
	}
	if blank(m.WindowKind) || m.UsedPct < 0 || m.LimitValue < 0 {
		return errors.New("invalid meter window, usage or limit")
	}
	return validateAccount(m.SubscriptionID, m.Provider, m.AccountID)
}

func validateAccount(subscription, provider, account string) error {
	if blank(provider) != blank(account) || (blank(subscription) && blank(provider)) {
		return errors.New("expected subscription_id or provider and account_id")
	}
	return nil
}
