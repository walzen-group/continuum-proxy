package session_test

import (
	"slices"
	"testing"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/buffer"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestBindings_LocalOrigins(t *testing.T) {
	b := session.Bindings{API: "http://local", Exchanger: "http://git"}
	l := protocol.SessionLaunch{SessionID: "s", Daemon: protocol.DaemonBindings{SessionToken: "token"}, Env: map[string]string{"CONTINUUM_SECRET": "secret", "CONTINUUM_SOCKET": "/stale"}}
	env := b.Env(l, []string{"HOME=/home", "CONTINUUM_URL=old", "CONTINUUM_PROXY_TOKEN=hidden"})
	for _, v := range []string{"HOME=/home", "CONTINUUM_URL=http://local", "CONTINUUM_API_URL=http://local", "CONTINUUM_EXCHANGER_URL=http://git", "CONTINUUM_SESSION=s", "CONTINUUM_SESSION_TOKEN=token", "CONTINUUM_SECRET=secret"} {
		if !slices.Contains(env, v) {
			t.Fatal(v, env)
		}
	}
	if len(env) != 9 {
		t.Fatal(env)
	}
}

func TestMeter_AccountWindow(t *testing.T) {
	q, err := buffer.Open(t.TempDir(), "desk")
	if err != nil {
		t.Fatal(err)
	}
	ledger := session.Ledger{Queue: q, Machine: "desk", Accounts: map[string]protocol.ProviderAccount{"s": {Provider: "p", AccountID: "a"}}}
	err = ledger.Meter(protocol.UsageReport{SubscriptionID: "s", CollectedAt: time.Now(), Windows: []protocol.UsageWindow{{Name: "week", Percent: 42, ResetsAt: time.Now()}}})
	if err != nil {
		t.Fatal(err)
	}
	_, v, err := q.Head()
	if err != nil {
		t.Fatal(err)
	}
	m := v.(*protocol.MeterSnapshot)
	if m.AccountID != "a" || m.UsedPct != 42 || m.ResetsAt == nil {
		t.Fatal(m)
	}
}
