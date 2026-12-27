package session

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/protocol"
)

type Bindings struct{ API, Exchanger string }

func (b Bindings) Env(l protocol.SessionLaunch, base []string) []string {
	env := make(map[string]string)
	for _, item := range base {
		k, v, ok := strings.Cut(item, "=")
		if ok && !strings.HasPrefix(strings.ToUpper(k), "CONTINUUM_") {
			env[k] = v
		}
	}
	maps.Copy(env, l.Sandbox.Env)
	maps.Copy(env, l.Env)
	delete(env, "CONTINUUM_SOCKET")
	env["CONTINUUM_API_URL"] = b.API
	env["CONTINUUM_URL"] = b.API
	env["CONTINUUM_EXCHANGER_URL"] = b.Exchanger
	env["CONTINUUM_SESSION"] = l.SessionID
	if token := l.Daemon.SessionToken; token != "" {
		env["CONTINUUM_SESSION_TOKEN"] = token
		if env["CONTINUUM_SECRET"] == "" {
			env["CONTINUUM_SECRET"] = token
		}
	}
	env["CONTINUUM_INSTRUCTIONS"] = l.Instructions
	var paths []string
	for _, skill := range l.Skills {
		paths = append(paths, SkillPath(skill))
	}
	env["CONTINUUM_SKILLS"] = strings.Join(paths, string(filepath.ListSeparator))
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func SkillPath(s protocol.SkillSpec) string {
	if s.OverrideDir != "" {
		return s.OverrideDir
	}
	if s.Dir != "" {
		return s.Dir
	}
	return s.ContentPath
}

func Prompt(l protocol.SessionLaunch) string {
	s := l.Instructions
	for _, skill := range l.Skills {
		s += "\nSkill " + skill.Name + ": " + SkillPath(skill)
	}
	return strings.TrimSpace(s + "\n" + l.InitialPrompt)
}

type Sink interface{ Put(protocol.Payload) error }

type Ledger struct {
	Machine  string
	Accounts map[string]protocol.ProviderAccount
	Queue    Sink
}

func (l Ledger) Usage(launch protocol.SessionLaunch, ref string, sample protocol.UsageSample) error {
	if sample.Timestamp.IsZero() {
		sample.Timestamp = time.Now().UTC()
	}
	if sample.Model == "" {
		sample.Model = launch.Model
	}
	a := l.Accounts[launch.SubscriptionID]
	key := fmt.Sprintf("usage:%x", sha256.Sum256([]byte(l.Machine+"\x00"+launch.SessionID+"\x00"+ref)))
	return l.Queue.Put(protocol.UsageEntry{
		IdempotencyKey: key, MachineID: l.Machine, SubscriptionID: launch.SubscriptionID,
		Provider: a.Provider, AccountID: a.AccountID, Harness: launch.Harness, Model: sample.Model,
		Role: launch.Role, Project: launch.Project, Room: launch.Room, TaskID: launch.TaskID, SessionID: launch.SessionID,
		InputTokens: int64(sample.InputTokens), OutputTokens: int64(sample.OutputTokens),
		CacheReadTokens: int64(sample.CacheReadTokens), CacheWriteTokens: int64(sample.CacheWriteTokens),
		DollarAmount: sample.DollarAmount, RecordedAt: sample.Timestamp,
	})
}

func (l Ledger) Meter(r protocol.UsageReport) error {
	a := l.Accounts[r.SubscriptionID]
	for _, w := range r.Windows {
		key := fmt.Sprintf("meter:%s:%s:%s:%d", l.Machine, r.SubscriptionID, w.Name, r.CollectedAt.UnixNano())
		m := protocol.MeterSnapshot{
			MachineID: l.Machine, IdempotencyKey: key, SubscriptionID: r.SubscriptionID,
			Provider: a.Provider, AccountID: a.AccountID, WindowKind: w.Name,
			UsedPct: w.Percent, LimitValue: w.Limit, Source: r.Harness, CapturedAt: r.CollectedAt,
		}
		if !w.ResetsAt.IsZero() {
			m.ResetsAt = &w.ResetsAt
		}
		if err := l.Queue.Put(m); err != nil {
			return err
		}
	}
	return nil
}
