package protocol_test

import (
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestTelemetry_RawUsage(t *testing.T) {
	entry := protocol.UsageEntry{
		IdempotencyKey: "usage-7", MachineID: "host", Provider: "p", AccountID: "account", SubscriptionID: "sub",
		Harness: "pi", Model: "m", Role: "coder", Project: "art", Room: "lobby", SessionID: "s", TaskID: "42",
		InputTokens: 1<<53 + 1, OutputTokens: 9, CacheReadTokens: 100, CacheWriteTokens: 2,
		DollarAmount: 0.125, RecordedAt: now, BudgetTag: "tag", BudgetExempt: true,
	}
	roundTrip(t, "usage_entry", entry)
	entry.SubscriptionID = ""
	entry.ExternalUsage = true
	roundTrip(t, "usage_entry", entry)
}

func TestTelemetry_MeterWindows(t *testing.T) {
	reset := now.Add(5 * time.Hour)
	meter := protocol.MeterSnapshot{
		IdempotencyKey: "meter-7", MachineID: "host", Provider: "p", AccountID: "account", SubscriptionID: "sub",
		WindowKind: "weekly", UsedPct: 125.5, LimitValue: 100, ResetsAt: &reset, CapturedAt: now, Source: "local",
	}
	roundTrip(t, "meter_snapshot", meter)
	meter.ResetsAt = nil
	roundTrip(t, "meter_snapshot", meter)
}

func TestTelemetry_InvalidSamples(t *testing.T) {
	u := protocol.UsageEntry{MachineID: "host", SubscriptionID: "sub", RecordedAt: now}
	reject(t, u)
	u.IdempotencyKey = "key"
	u.MachineID = "other"
	reject(t, u)
	u.MachineID = "host"
	u.CacheReadTokens = -1
	reject(t, u)
	m := protocol.MeterSnapshot{MachineID: "host", Provider: "p", IdempotencyKey: "key", WindowKind: "weekly", CapturedAt: now}
	reject(t, m)
	m.AccountID = "account"
	m.UsedPct = -1
	reject(t, m)
	m.UsedPct = 0
	m.MachineID = "other"
	reject(t, m)
}
