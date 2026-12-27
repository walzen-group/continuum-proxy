package protocol_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestLaunch_SessionSpec(t *testing.T) {
	zero := 0
	launch := protocol.SessionLaunch{
		SessionID: "worker-42", Machine: "host", Role: "coder", Tier: "standard", Lifecycle: "worker",
		Project: "art", ProjectKey: "art-key", Room: "work", TaskID: "42", ParentGroupID: "40",
		WorkingDir: "/work", ConfigDir: "/config", Harness: "pi", Model: "m", Effort: "low", SubscriptionID: "sub",
		Compaction: protocol.CompactionPolicy{IdleCloseMinutes: &zero}, Instructions: "Build", InitialPrompt: "Start",
		InitialImages: []protocol.PromptImage{{Data: "AA==", MimeType: "image/png"}},
		Skills:        []protocol.SkillSpec{{Name: "draw", Dir: "skills/draw", ContentPath: "SKILL.md"}},
		Extensions:    []protocol.ExtensionSpec{{Name: "x", Transport: "cli", CLIFallback: &protocol.ExtensionCLIFallback{Binary: "x"}}},
		Hooks:         []protocol.HookSpec{{Name: "log", Trigger: "Stop", Command: "log", FailurePolicy: "warn"}},
		Sandbox:       protocol.SandboxProfile{Enabled: true, Shell: "sh", ReadWritePaths: []string{"/work"}},
		AutoMode:      &protocol.AutoModeConfig{Allow: []string{"build"}}, Daemon: protocol.DaemonBindings{SocketPath: "bridge"},
		Env: map[string]string{"LANG": "C"}, DisableNativeMemory: true,
	}
	for _, mode := range []protocol.SessionMode{protocol.ModeAutonomous, protocol.ModeInteractive} {
		launch.Mode = mode
		roundTrip(t, "session_launch", launch)
	}
}

func TestLaunch_InvalidSpec(t *testing.T) {
	l := protocol.SessionLaunch{SessionID: "s", Role: "worker", Harness: "pi", Mode: "unknown"}
	reject(t, l)
	l.Mode = protocol.ModeInteractive
	l.Machine = "other"
	reject(t, l)
	l.Machine = "host"
	l.SessionID = ""
	reject(t, l)
}
