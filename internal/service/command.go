package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
)

// command runs a fixed system tool, always without a shell.
type command struct {
	name  string
	args  []string
	env   []string // nil inherits the environment.
	stdin []byte
	// Output without a writer is captured in the result.
	stdout, stderr io.Writer
}

type result struct {
	stdout, stderr string
	code           int
}

// runner returns an error only if the command could not run. Tests replace it.
type runner func(ctx context.Context, c command) (result, error)

func execute(ctx context.Context, c command) (result, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, c.name, c.args...)
	cmd.Env = c.env
	cmd.Stdout, cmd.Stderr = c.stdout, c.stderr
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	if c.stdout == nil {
		cmd.Stdout = &stdout
	}
	if c.stderr == nil {
		cmd.Stderr = &stderr
	}
	err := cmd.Run()
	if _, exited := errors.AsType[*exec.ExitError](err); exited {
		err = nil
	}
	if err != nil {
		return result{}, err
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}, nil
}
