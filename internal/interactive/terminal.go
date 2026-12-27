package interactive

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Options struct {
	Harness, Room, Project, Role string
	Args                         []string
}

func (o Options) Register() (protocol.SessionEvent, error) {
	if harnesses.Binary(o.Harness) == "" || (o.Project == "") == (o.Room == "") {
		return protocol.SessionEvent{}, errors.New("interactive requires a harness and exactly one room or project")
	}
	if o.Role == "" {
		o.Role = "project"
		if o.Room != "" {
			o.Role = "room"
		}
	}
	return protocol.SessionEvent{SessionID: "interactive-" + rand.Text(), Harness: o.Harness, Room: o.Room, Project: o.Project, Role: o.Role, Kind: protocol.EventInteractiveRegister, Seq: 1, Timestamp: time.Now().UTC()}, nil
}

type Plan struct {
	Binary     string
	Args, Env  []string
	Transcript string
	Launch     protocol.SessionLaunch
}

func Prepare(ctx context.Context, m *harnesses.Manager, b session.Bindings, l protocol.SessionLaunch, args []string) (Plan, error) {
	var plan Plan
	if l.Mode != protocol.ModeInteractive || l.SessionID == "" || l.Daemon.SessionToken == "" && l.Env["CONTINUUM_SECRET"] == "" {
		return plan, errors.New("missing interactive session credentials")
	}
	bin, err := m.Ensure(ctx, l.Harness)
	if err != nil {
		return plan, err
	}
	dir := filepath.Join(m.Root, "state", "interactive", rand.Text())
	if err := os.MkdirAll(dir, 0700); err != nil {
		return plan, err
	}
	plan = Plan{Binary: bin, Launch: l, Env: b.Env(l, os.Environ()), Transcript: filepath.Join(dir, "usage.jsonl")}
	prompt := session.Prompt(l)
	switch l.Harness {
	case "pi":
		plan.Args = []string{"--session-dir", dir}
		plan.Transcript = filepath.Join(dir, "*.jsonl")
		for _, skill := range l.Skills {
			plan.Args = append(plan.Args, "--skill", session.SkillPath(skill))
		}
	case "claude-code":
		var uuid [16]byte
		rand.Read(uuid[:])
		uuid[6] = uuid[6]&15 | 64
		uuid[8] = uuid[8]&63 | 128
		id := fmt.Sprintf("%x-%x-%x-%x-%x", uuid[:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:])
		plan.Args = []string{"--session-id", id}
		home, err := os.UserHomeDir()
		if err != nil {
			return plan, err
		}
		config := os.Getenv("CLAUDE_CONFIG_DIR")
		if config == "" {
			config = filepath.Join(home, ".claude")
		}
		plan.Transcript = filepath.Join(config, "projects", "*", id+".jsonl")
	case "agy":
		plan.Args = []string{"--log-file", plan.Transcript}
		if prompt != "" {
			plan.Args = append(plan.Args, "--prompt-interactive", prompt)
		}
	case "vibe":
		home := os.Getenv("VIBE_HOME")
		if home == "" {
			base, e := os.UserHomeDir()
			if e != nil {
				return plan, e
			}
			home = filepath.Join(base, ".vibe")
		}
		plan.Transcript = filepath.Join(home, "logs", "session", "*", "messages.jsonl")
		if prompt != "" {
			plan.Args = []string{prompt}
		}
	}
	if prompt != "" && (l.Harness == "pi" || l.Harness == "claude-code") {
		plan.Args = append(plan.Args, "--append-system-prompt", prompt)
	}
	if l.Model != "" && l.Harness != "vibe" {
		plan.Args = append(plan.Args, "--model", l.Model)
	}
	if pattern := m.Sources[l.Harness].Transcript; pattern != "" {
		plan.Transcript = strings.ReplaceAll(os.ExpandEnv(pattern), "{session}", l.SessionID)
	}
	plan.Env = append(plan.Env, "CONTINUUM_TRANSCRIPT="+plan.Transcript)
	plan.Args = append(plan.Args, args...)
	return plan, nil
}

func (p Plan) Run(ctx context.Context, ledger session.Ledger) error {
	cmd := exec.CommandContext(ctx, p.Binary, p.Args...)
	cmd.Env = p.Env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	offsets := map[string]int64{}
	paths, err := filepath.Glob(p.Transcript)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if st, err := os.Stat(path); err == nil {
			offsets[path] = st.Size()
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return errors.Join(err, p.tail(ledger, offsets, true))
		case <-tick.C:
			if err := p.tail(ledger, offsets, false); err != nil {
				cmd.Process.Kill()
				<-done
				return err
			}
		}
	}
}

func (p Plan) tail(ledger session.Ledger, offsets map[string]int64, final bool) error {
	paths, err := filepath.Glob(p.Transcript)
	if err != nil {
		return err
	}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		err = p.read(f, ledger, offsets, final)
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (p Plan) read(f *os.File, ledger session.Ledger, offsets map[string]int64, final bool) error {
	offset := offsets[f.Name()]
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if err == io.EOF && (!final || len(line) == 0) {
			return nil
		}
		if sample, ok := parse(line); ok {
			ref := fmt.Sprintf("%s:%d", f.Name(), offset)
			if e := ledger.Usage(p.Launch, ref, sample); e != nil {
				return e
			}
		}
		offset += int64(len(line))
		offsets[f.Name()] = offset
	}
}

func parse(line []byte) (protocol.UsageSample, bool) {
	var entry struct {
		Model         string
		Message       json.RawMessage
		Usage         json.RawMessage
		UsageMetadata json.RawMessage
	}
	if json.Unmarshal(line, &entry) != nil {
		return protocol.UsageSample{}, false
	}
	switch {
	case len(entry.Usage) > 0:
		line = entry.Usage
	case len(entry.UsageMetadata) > 0:
		line = entry.UsageMetadata
	case len(entry.Message) > 0 && entry.Message[0] == '{':
		return parse(entry.Message)
	}
	var sample protocol.UsageSample
	if json.Unmarshal(line, &sample) != nil {
		return sample, false
	}
	var native struct {
		Input, Output, CacheRead, CacheWrite                            int
		CacheReadInput                                                  int `json:"cache_read_input_tokens"`
		CacheCreated                                                    int `json:"cache_creation_input_tokens"`
		Prompt                                                          int `json:"prompt_tokens"`
		Completion                                                      int `json:"completion_tokens"`
		PromptTokenCount, CandidatesTokenCount, CachedContentTokenCount int
		InputTokens, OutputTokens, CachedInputTokens                    int
		Cost                                                            struct{ Total float64 }
	}
	if json.Unmarshal(line, &native) != nil {
		return sample, false
	}
	sample.InputTokens += native.Input + native.Prompt + native.PromptTokenCount + native.InputTokens
	sample.OutputTokens += native.Output + native.Completion + native.CandidatesTokenCount + native.OutputTokens
	sample.CacheReadTokens += native.CacheRead + native.CacheReadInput + native.CachedInputTokens + native.CachedContentTokenCount
	sample.CacheWriteTokens += native.CacheWrite + native.CacheCreated
	sample.DollarAmount += native.Cost.Total
	if entry.Model != "" {
		sample.Model = entry.Model
	}
	return sample, sample.InputTokens+sample.OutputTokens+sample.CacheReadTokens+sample.CacheWriteTokens > 0 || sample.DollarAmount > 0
}
