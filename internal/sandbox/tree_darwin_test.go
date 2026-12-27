package sandbox_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/sandbox"
)

func TestSeatbelt_ProcessGroup(t *testing.T) {
	p := sandbox.Plan{Project: t.TempDir(), State: t.TempDir()}
	c, err := p.Command(t.Context(), "true")
	if err != nil || !c.SysProcAttr.Setpgid {
		t.Fatal(c, err)
	}
}
