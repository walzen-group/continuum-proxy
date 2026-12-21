// Command continuum-proxy runs the paired Continuum proxy daemon, pairing flow,
// interactive terminal launcher, sandbox path checker, and capability probe.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/walzen-group/continuum-proxy/internal/client"
	"github.com/walzen-group/continuum-proxy/internal/config"
	"github.com/walzen-group/continuum-proxy/internal/harness"
	"github.com/walzen-group/continuum-proxy/internal/interactive"
	"github.com/walzen-group/continuum-proxy/internal/mcpclient"
	"github.com/walzen-group/continuum-proxy/internal/pairing"
	"github.com/walzen-group/continuum-proxy/internal/sandbox"
	psync "github.com/walzen-group/continuum-proxy/internal/sync"
	v1 "github.com/walzen-group/continuum-proxy/protocol/v1"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "continuum-proxy:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: continuum-proxy <serve|connect|--interactive|check|harness|probe> [flags]")
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "connect":
		return runConnect(args[1:])
	case "--interactive", "-interactive", "interactive":
		return runInteractive(args[1:])
	case "check":
		return runCheck(args[1:])
	case "harness":
		return runHarness(args[1:])
	case "probe":
		return runProbe(args[1:])
	default:
		return fmt.Errorf("unknown command %q (use serve, connect, --interactive, check, harness, or probe)", args[0])
	}
}

func defaultRoot() string {
	if r := os.Getenv("CONTINUUM_ROOT"); r != "" {
		return r
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

func resolveConfigPath(root, cfgPath string) string {
	if cfgPath != "" {
		return cfgPath
	}
	return filepath.Join(root, "proxy.toml")
}

func runProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	root := fs.String("root", defaultRoot(), "proxy root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	report := client.BuildProbeReport(*root)
	return json.NewEncoder(os.Stdout).Encode(report)
}

func runConnect(args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	root := fs.String("root", defaultRoot(), "proxy root directory")
	daemonURL := fs.String("daemon-url", "", "Main proxy HTTPS base URL")
	name := fs.String("name", hostnameDefault(), "machine name shown in Walzen")
	headless := fs.Bool("headless", false, "use short-lived headless pairing code")
	code := fs.String("code", "", "existing pairing code (optional in headless mode)")
	keyType := fs.String("key-type", "ed25519", "client key type (ed25519 or ecdsa)")
	force := fs.Bool("force", false, "replace existing client certificate")
	maxRetries := fs.Int("max-retries", 3, "maximum retry attempts in headless mode")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *daemonURL == "" {
		return errors.New("--daemon-url is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := pairing.Connect(ctx, pairing.Options{
		Root:        *root,
		DaemonURL:   *daemonURL,
		MachineName: *name,
		Headless:    *headless,
		Code:        *code,
		KeyType:     *keyType,
		Force:       *force,
		MaxRetries:  *maxRetries,
		Out:         os.Stdout,
		In:          os.Stdin,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Paired %q as %s. Config written to %s.\n", res.MachineName, res.MachineID, res.ConfigPath)
	return nil
}

func runCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	root := fs.String("root", defaultRoot(), "proxy root directory")
	cfgPath := fs.String("config", "", "path to proxy.toml")
	project := fs.String("project", "", "project name from proxy.toml")
	op := fs.String("op", "read", "operation to check (read or write)")
	target := fs.String("path", "", "absolute path to check")
	seat := fs.String("seat", "", "seat folder (optional)")
	work := fs.String("work", "", "work folder (optional)")
	asJSON := fs.Bool("json", false, "emit JSON output")
	var daemonDeny []string
	fs.Func("daemon-deny", "daemon deny rule path", func(s string) error {
		daemonDeny = append(daemonDeny, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *target == "" {
		return errors.New("--path is required")
	}
	cfg, err := config.Load(resolveConfigPath(*root, *cfgPath))
	if err != nil {
		return err
	}
	policy := sandbox.PolicyFor(cfg, *project)
	policy.SeatFolder = *seat
	policy.WorkFolder = *work
	report := sandbox.InspectDenial(policy, daemonDeny, *op, *target)
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	if report.Allowed {
		fmt.Fprintf(os.Stdout, "ALLOWED %s %s\n", report.Op, report.Path)
		return nil
	}
	fmt.Fprintf(os.Stdout, "DENIED %s %s\nsource: %s\nrule: %s\n", report.Op, report.Path, report.BlockingSource, report.BlockingRule)
	if report.ProposedTOMLEdit != "" {
		fmt.Fprintf(os.Stdout, "proposed proxy.toml edit:\n%s\n", report.ProposedTOMLEdit)
	}
	return nil
}

func runInteractive(args []string) error {
	fs := flag.NewFlagSet("interactive", flag.ContinueOnError)
	root := fs.String("root", defaultRoot(), "proxy root directory")
	cfgPath := fs.String("config", "", "path to proxy.toml")
	cwd := fs.String("cwd", "", "working directory (defaults to current directory)")
	harnessName := fs.String("harness", "", "harness to launch (claude, agy, or pi)")
	mode := fs.String("mode", "", "session mode (room or project)")
	room := fs.String("room", "", "room name (for room mode)")
	project := fs.String("project", "", "project name (for project mode)")
	bridgeURL := fs.String("bridge-url", os.Getenv("CONTINUUM_URL"), "local CLI bridge URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(resolveConfigPath(*root, *cfgPath))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err = interactive.Run(ctx, interactive.Options{
		Config:    cfg,
		Cwd:       *cwd,
		Harness:   *harnessName,
		Mode:      *mode,
		Room:      *room,
		Project:   *project,
		BridgeURL: *bridgeURL,
		In:        os.Stdin,
		Out:       os.Stdout,
		Err:       os.Stderr,
	})
	return err
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	root := fs.String("root", defaultRoot(), "proxy root directory")
	cfgPath := fs.String("config", "", "path to proxy.toml")
	bridgeListen := fs.String("bridge-listen", "", "local CLI bridge address (unix:///abs/path or http://127.0.0.1:port)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := resolveConfigPath(*root, *cfgPath)
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	tlsCfg, machineID, err := client.LoadMTLSTLSConfig(cfg)
	if err != nil {
		return err
	}
	rooms, err := psync.NewRoomManager(cfg.Root)
	if err != nil {
		return err
	}
	checkouts := make(map[string]string, len(cfg.Projects))
	allowedRoots := make([]string, 0, len(cfg.Projects))
	for name, p := range cfg.Projects {
		if p.CheckoutPath != "" {
			checkouts[name] = p.CheckoutPath
			allowedRoots = append(allowedRoots, p.CheckoutPath)
		}
	}
	projectSync := psync.NewProjectSyncer(cfg.Root, checkouts, nil, nil)
	attachments := client.NewAttachmentStore(cfg.Root)
	manager, err := newHarnessManager(cfg)
	if err != nil {
		return err
	}
	runner, err := harness.New(harness.Options{
		Manager:       manager,
		Config:        cfg,
		DaemonVersion: v1.Version,
	})
	if err != nil {
		return err
	}
	mcp, err := mcpclient.New(cfg.DaemonURL, tlsCfg, nil)
	if err != nil {
		return err
	}

	var cfgMu sync.RWMutex
	activeCfg := cfg
	reloadConfig := func() (*config.Config, error) {
		updated, err := config.Load(path)
		if err != nil {
			return nil, err
		}
		cfgMu.Lock()
		activeCfg = updated
		cfgMu.Unlock()
		runner.UpdateConfig(updated)
		for name, p := range updated.Projects {
			if p.CheckoutPath != "" {
				projectSync.SetCheckout(name, p.CheckoutPath)
			}
		}
		return updated, nil
	}
	getCfg := func() *config.Config {
		cfgMu.RLock()
		defer cfgMu.RUnlock()
		return activeCfg
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *cfg.Harnesses.AutoUpdate {
		go updateHarnesses(ctx, manager, cfg.Harnesses.CheckIntervalHours)
	}

	agentByTask := map[string]string{}
	var taskMu sync.Mutex

	var guard *mcpclient.Guard
	var wsClient *client.Client
	guard = mcpclient.NewGuard(
		mcp,
		machineID,
		cfg,
		0,
		client.ProbeLogins(ctx, cfg.Root),
		mcpclient.WorkerHooks{
			ApplySettings: func(_ context.Context, _ int64) error {
				updated, err := reloadConfig()
				if err != nil {
					return err
				}
				guard.UpdateConfig(updated)
				return nil
			},
			Pause: func(a mcpclient.AssignmentContext) error {
				taskMu.Lock()
				agentID := agentByTask[a.TaskID]
				taskMu.Unlock()
				if agentID == "" {
					return nil
				}
				return runner.Pause(agentID)
			},
			Resume: func(_ context.Context, a mcpclient.AssignmentContext) error {
				taskMu.Lock()
				agentID := agentByTask[a.TaskID]
				taskMu.Unlock()
				if agentID == "" {
					return nil
				}
				return runner.Resume(agentID)
			},
			Discard: func(a mcpclient.AssignmentContext) error {
				taskMu.Lock()
				agentID := agentByTask[a.TaskID]
				delete(agentByTask, a.TaskID)
				taskMu.Unlock()
				if agentID == "" {
					return nil
				}
				return runner.Close(context.Background(), agentID, "")
			},
		},
	)

	wsClient, err = client.New(client.Options{
		Config:    cfg,
		MachineID: machineID,
		TLSConfig: tlsCfg,
		Handlers: client.Handlers{
			AppliedRevision: guard.AppliedRevision,
			Logins: func(c context.Context) []v1.ProviderLogin {
				logins := client.ProbeLogins(c, cfg.Root)
				guard.RefreshLogins(logins)
				return logins
			},
			ActiveSessions: runner.ActiveSessionRefs,
			OnDisconnect: func() {
				for _, err := range guard.OnDisconnect() {
					log.Printf("continuum-proxy disconnect pause: %v", err)
				}
			},
			OnHelloAck: func(c context.Context, ack v1.HelloAck) {
				go func() {
					prevRev := guard.AppliedRevision()
					decisions, err := guard.OnReconnect(c, ack.ExpectedRevision)
					if err != nil {
						log.Printf("continuum-proxy reconnect check: %v", err)
						return
					}
					if guard.AppliedRevision() > prevRev {
						_ = wsClient.SendHello(c)
					}
					for _, d := range decisions {
						if d.Err != nil {
							log.Printf("continuum-proxy reconnect %s (%s): %v", d.TaskID, d.Decision, d.Err)
						}
					}
				}()
			},
			Harness: func(c context.Context, req v1.HarnessRequest) v1.HarnessResponse {
				if req.Method == "start" && req.Start != nil && req.Start.Project != "" {
					current := getCfg()
					guard.UpdateConfig(current)
					if err := guard.CheckPreLaunch(c, mcpclient.AssignmentContext{
						Project:          req.Start.Project,
						Role:             req.Start.Role,
						Provider:         req.Start.Provider,
						Model:            req.Start.Model,
						RequiredRevision: guard.AppliedRevision(),
						Shared:           true,
					}); err != nil {
						return v1.HarnessResponse{Error: err.Error()}
					}
				}
				return runner.Handle(c, req)
			},
			Transcript: func(c context.Context, req v1.TranscriptRequest) v1.TranscriptResponse {
				return client.ReadTranscript(c, runner.SeatsDir(), req, runner.TranscriptPath)
			},
			ReviewProbe: func(c context.Context, req v1.ReviewProbeRequest) v1.ReviewProbeResponse {
				current := getCfg()
				var roots []string
				for _, p := range current.Projects {
					if p.CheckoutPath != "" {
						roots = append(roots, p.CheckoutPath)
					}
				}
				if len(roots) == 0 {
					roots = allowedRoots
				}
				return client.CollectReviewProbe(c, req, roots)
			},
			CheckPath: func(_ context.Context, req v1.CheckPathRequest) v1.CheckPathResponse {
				policy := sandbox.PolicyFor(getCfg(), "")
				return client.CheckPath(policy, nil, req)
			},
			RoomSnapshot: func(_ context.Context, snap v1.RoomSnapshot) error {
				return rooms.ApplySnapshot(snap)
			},
			RoomDetach: func(_ context.Context, req v1.RoomDetachRequest) error {
				return rooms.DetachForSwarm(req.Room)
			},
			HandoffSnapshot: func(c context.Context, req v1.HandoffSnapshotRequest) v1.HandoffSnapshotResponse {
				snap, err := projectSync.CaptureSnapshot(c, req.Project, req.AssignmentVersion)
				if err != nil && snap.Error == "" {
					snap.Error = err.Error()
				}
				return snap
			},
			HandoffStage: func(c context.Context, req v1.HandoffStageRequest) v1.HandoffVerifyResponse {
				verify, err := projectSync.StageCandidate(c, req)
				if err != nil && verify.MismatchDetail == "" {
					verify.MismatchDetail = err.Error()
				}
				return verify
			},
			Attachment: func(_ context.Context, transfer v1.AttachmentTransfer) (v1.AttachmentTransfer, error) {
				return attachments.Handle(transfer)
			},
		},
	})
	if err != nil {
		return err
	}

	listen := *bridgeListen
	if listen == "" {
		listen = "unix://" + filepath.Join(cfg.Root, "state", "proxy", "cli.sock")
	}
	bridge, err := client.NewBridge(listen, wsClient)
	if err != nil {
		return err
	}
	runner.SetBridgeURL(bridge.URL())
	log.Printf("continuum-proxy serving machine %s (%s), bridge=%s", cfg.MachineName, machineID, bridge.URL())

	errCh := make(chan error, 2)
	go func() { errCh <- bridge.Serve(ctx) }()
	go func() { errCh <- wsClient.Run(ctx) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		stop()
		return err
	}
}

func hostnameDefault() string {
	h, err := os.Hostname()
	if err != nil || strings.TrimSpace(h) == "" {
		return "proxy"
	}
	return h
}
