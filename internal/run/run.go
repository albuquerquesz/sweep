// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package run executes external commands for sweep: never attached to a
// terminal, always bounded by a timeout, always in a new session so nothing
// (sudo included) can open /dev/tty and block.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Cmd describes one external command.
type Cmd struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string // extra KEY=VALUE pairs appended to the environment
	Timeout time.Duration
}

func (c Cmd) String() string {
	parts := append([]string{c.Name}, c.Args...)
	return strings.Join(parts, " ")
}

// Result is the outcome of a finished command.
type Result struct {
	Output   string // combined stdout+stderr, truncated to MaxOutput
	ExitCode int
	TimedOut bool
}

// MaxOutput caps captured output.
const MaxOutput = 64 << 10

// Runner runs commands. The real implementation is Exec; tests use fakes.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
	LookPath(name string) (string, error)
}

// Exec is the real Runner.
type Exec struct{}

// LookPath wraps exec.LookPath.
func (Exec) LookPath(name string) (string, error) { return exec.LookPath(name) }

type capped struct {
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := MaxOutput - c.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		c.buf.Write(p)
	}
	return n, nil
}

// Run starts the command with stdin=/dev/null, in its own session (no
// controlling terminal), and kills the whole process group on timeout.
func (Exec) Run(ctx context.Context, c Cmd) (Result, error) {
	if c.Timeout <= 0 {
		c.Timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin = nil // /dev/null
	var out capped
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Negative pid: the whole session/process group started above.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		go func(pid int) {
			time.Sleep(5 * time.Second)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}(cmd.Process.Pid)
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	res := Result{Output: out.buf.String()}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		return res, fmt.Errorf("%s: timed out after %s", c.Name, c.Timeout)
	}
	if err != nil {
		return res, fmt.Errorf("%s: %w", c.Name, err)
	}
	return res, nil
}

// Tail returns the last n bytes of s, prefixed with "..." when truncated.
func Tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
