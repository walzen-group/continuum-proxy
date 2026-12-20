// Command continuum-sandbox launches a program with a JSON sandbox.Policy.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/walzen-group/continuum-proxy/internal/sandbox"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		os.Exit(exited.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "continuum-sandbox:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	launcher := sandbox.New()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return launcher.Check()
	}
	var show, write []string
	settings := flag.String("settings", "", "path to sandbox.json")
	flag.Func("write", "grant write access to this path", func(path string) error { write = append(write, path); return nil })
	flag.Func("show", "grant read access to this path", func(path string) error { show = append(show, path); return nil })
	flag.Parse()
	if *settings == "" || flag.NArg() == 0 {
		return errors.New("usage: continuum-sandbox --settings sandbox.json [--write path]... [--show path]... -- program [args]...")
	}
	data, err := os.ReadFile(*settings)
	if err != nil {
		return err
	}
	var p sandbox.Policy
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing data in sandbox settings")
	}
	p.ReadPaths = append(p.ReadPaths, show...)
	p.WritePaths = append(p.WritePaths, write...)
	if p.Env == nil {
		p.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + p.Root, "TERM=" + os.Getenv("TERM")}
	}
	cmd, err := launcher.Command(ctx, p, flag.Arg(0), flag.Args()[1:])
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, file := range cmd.ExtraFiles {
		defer file.Close()
	}
	return cmd.Run()
}
