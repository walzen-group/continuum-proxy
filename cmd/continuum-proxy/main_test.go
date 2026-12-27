package main_test

import (
	"testing"

	proxy "github.com/walzen-group/continuum-proxy/cmd/continuum-proxy"
)

func TestCLI_InvalidOptions(t *testing.T) {
	t.Setenv("CONTINUUM_PROXY_ROOT", t.TempDir())
	t.Setenv("CONTINUUM_PROXY_URL", "")
	for _, args := range [][]string{{"pair", "--url", "http://unencrypted"}, {"--interactive", "--harness", "pi", "--room", "r", "--project", "p"}, {"harness", "install", "unknown"}, {"serve"}, {"probe"}} {
		if err := proxy.Run(t.Context(), args); err == nil {
			t.Fatal(args)
		}
	}
	if err := proxy.Run(t.Context(), []string{"--version"}); err != nil {
		t.Fatal(err)
	}
}
