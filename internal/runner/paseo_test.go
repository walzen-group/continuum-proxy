package runner_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/runner"
	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestPaseo_ProviderQueries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	cli := runner.Paseo{Path: filepath.Join(t.TempDir(), "paseo")}
	script := `#!/bin/sh
case "$*" in
 "--json provider models claude") echo '[{"model":"Model A","id":"a","thinkingOptionIds":["high"],"defaultThinkingOptionId":"high"}]';;
 "--json usage ls --refresh") echo '[{"id":"b","report":{"status":"available"}},{"id":"a","report":{"status":"available","windows":[{"id":"week","usedPct":32}]}}]';;
 *) exit 1;;
esac`
	if err := os.WriteFile(cli.Path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	models, e := cli.Models(t.Context(), "claude-code")
	if e != nil || len(models) != 1 || models[0].DefaultEffort != "high" {
		t.Fatal(models, e)
	}
	usage, e := cli.Usage(t.Context(), protocol.SessionUsage{Harness: "claude-code", SubscriptionID: "seat"}, "", protocol.ProviderAccount{AccountID: "a"})
	if e != nil || len(usage.Windows) != 1 || usage.Windows[0].Percent != 32 {
		t.Fatal(usage, e)
	}
}
