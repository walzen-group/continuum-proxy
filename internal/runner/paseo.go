package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/harnesses"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	"github.com/walzen-group/continuum-proxy/internal/session"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Paseo struct {
	Path   string
	Box    *sandbox.Plan
	Socket string
}

func (p Paseo) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	path := p.Path
	if path == "" {
		path = "paseo"
	}
	if p.Box != nil {
		return p.Box.Command(ctx, append([]string{path}, args...)...)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func (p Paseo) query(ctx context.Context, out any, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	opts := []string{"--json"}
	if p.Socket != "" {
		opts = append(opts, "--host", p.Socket)
	}
	cmd, err := p.command(ctx, append(opts, args...)...)
	if err != nil {
		return err
	}
	data, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("paseo %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
		}
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (p Paseo) await(ctx context.Context, name string, exited <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var last error
	for {
		if _, err := os.Stat(p.Socket); err == nil {
			var providers []struct{ Provider, Status string }
			last = p.query(ctx, &providers, "provider", "ls")
			if last == nil {
				for _, provider := range providers {
					if provider.Provider == harnesses.Provider(name) && provider.Status != "loading" {
						return nil
					}
				}
				last = fmt.Errorf("provider %s not ready", name)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for Paseo: %w", errors.Join(ctx.Err(), last))
		case <-exited:
			return errors.New("Paseo daemon exited at startup")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (p Paseo) Models(ctx context.Context, name string) ([]protocol.ModelInfo, error) {
	var rows []struct {
		ID, Model, DefaultThinkingOptionId string
		ThinkingOptionIds                  []string
		MaxContextTokens                   int
	}
	if err := p.query(ctx, &rows, "provider", "models", harnesses.Provider(name)); err != nil {
		return nil, err
	}
	models := make([]protocol.ModelInfo, 0, len(rows))
	for _, m := range rows {
		models = append(models, protocol.ModelInfo{ID: m.ID, DisplayName: m.Model, SupportedEfforts: m.ThinkingOptionIds, DefaultEffort: m.DefaultThinkingOptionId, MaxContextTokens: m.MaxContextTokens})
	}
	return models, nil
}

func (p Paseo) Usage(ctx context.Context, req protocol.SessionUsage, agent string, account protocol.ProviderAccount) (protocol.UsageReport, error) {
	var rows []struct {
		ID, SourceID string
		FetchedAt    time.Time
		Account      struct{ ID string }
		Report       struct {
			Status  string
			Windows []struct {
				ID, Label      string
				UsedPct, Limit float64
				ResetsAt       time.Time
			}
		}
	}
	args := []string{"usage", "ls", "--refresh"}
	if agent != "" {
		args = append(args, "--agent", agent)
	}
	result := protocol.UsageReport{SubscriptionID: req.SubscriptionID, Harness: req.Harness}
	if err := p.query(ctx, &rows, args...); err != nil {
		return result, err
	}
	for _, row := range rows {
		if row.Report.Status != "available" {
			continue
		}
		if account.AccountID != "" && row.Account.ID != account.AccountID && row.ID != account.AccountID {
			continue
		}
		if account.AccountID == "" && len(rows) > 1 && row.ID != req.SubscriptionID && row.Account.ID != req.SubscriptionID {
			continue
		}
		result.CollectedAt = row.FetchedAt
		if result.CollectedAt.IsZero() {
			result.CollectedAt = time.Now().UTC()
		}
		for _, w := range row.Report.Windows {
			if w.ID == "" {
				w.ID = w.Label
			}
			result.Windows = append(result.Windows, protocol.UsageWindow{Name: w.ID, Percent: w.UsedPct, Limit: w.Limit, ResetsAt: w.ResetsAt})
		}
		return result, nil
	}
	return result, errors.New("no available Paseo report for subscription")
}

func (p Paseo) images(args []string, images []protocol.PromptImage) ([]string, error) {
	for _, img := range images {
		data, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			return nil, err
		}
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}[img.MimeType]
		f, err := os.CreateTemp(filepath.Join(p.Box.State, "tmp"), "image-*"+ext)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(data)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return nil, err
		}
		args = append(args, "--image", f.Name())
	}
	return args, nil
}

func (p Paseo) start(ctx context.Context, l protocol.SessionLaunch) (string, error) {
	args := []string{"run", "--no-wait", "--provider", harnesses.Provider(l.Harness), "--cwd", p.Box.Project}
	for _, pair := range [][2]string{{"--title", l.Title}, {"--model", l.Model}, {"--thinking", l.Effort}} {
		if pair[1] != "" {
			args = append(args, pair[0], pair[1])
		}
	}
	args, err := p.images(args, l.InitialImages)
	if err != nil {
		return "", err
	}
	prompt := session.Prompt(l)
	if prompt == "" {
		prompt = "Wait for the next Continuum message."
	}
	var reply struct{ AgentID string }
	if err := p.query(ctx, &reply, append(args, "--", prompt)...); err != nil {
		return "", err
	}
	if reply.AgentID == "" {
		return "", errors.New("Paseo returned no agent ID")
	}
	return reply.AgentID, nil
}

func (p Paseo) send(ctx context.Context, id string, s protocol.SessionSend, wait bool) error {
	args := []string{"send", id}
	if !wait {
		args = append(args, "--no-wait")
	}
	if s.Options.Policy != "" {
		args = append(args, "--behavior", string(s.Options.Policy))
	}
	args, err := p.images(args, s.Options.Images)
	if err != nil {
		return err
	}
	return p.query(ctx, nil, append(args, "--", s.Message)...)
}

type inspection struct {
	Status, Model string
	UpdatedAt     time.Time
	LastUsage     *struct {
		InputTokens, OutputTokens, CachedInputTokens, CacheWriteTokens int
		TotalCostUSD                                                   float64
	}
}

func (p Paseo) inspect(ctx context.Context, id string) (inspection, error) {
	var a inspection
	err := p.query(ctx, &a, "inspect", id)
	return a, err
}

func (p Paseo) logs(ctx context.Context, id string, limit int) ([]protocol.TranscriptMessage, error) {
	args := []string{"logs", id}
	if limit > 0 {
		args = append(args, "--tail", fmt.Sprint(limit))
	}
	var data struct {
		Items []struct {
			Type, Text, Name, ToolName string
			Timestamp                  time.Time
		}
	}
	if err := p.query(ctx, &data, args...); err != nil {
		return nil, err
	}
	messages := make([]protocol.TranscriptMessage, 0, len(data.Items))
	for _, item := range data.Items {
		role := strings.TrimSuffix(item.Type, "_message")
		if role == "tool_call" {
			role = "tool"
			if item.ToolName == "" {
				item.ToolName = item.Name
			}
		}
		messages = append(messages, protocol.TranscriptMessage{Role: role, Content: item.Text, ToolName: item.ToolName, Timestamp: item.Timestamp})
	}
	return messages, nil
}
