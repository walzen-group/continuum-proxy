package sandbox

import (
	"context"
	"fmt"
	"os/exec"
)

type unsupported string

func (u unsupported) Check() error {
	return fmt.Errorf("sandboxing is unsupported on %s; refusing to start the agent", u)
}
func (u unsupported) Command(context.Context, Policy, string, []string) (*exec.Cmd, error) {
	return nil, u.Check()
}
