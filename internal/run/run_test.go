// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package run

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunNoTTYAndTimeout(t *testing.T) {
	var x Exec
	if _, err := x.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	// stdin is /dev/null: test -t 0 fails, read gets EOF immediately.
	res, err := x.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "if [ -t 0 ]; then echo tty; else echo notty; fi; read x || echo eof"}, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "notty") || !strings.Contains(res.Output, "eof") {
		t.Errorf("output = %q", res.Output)
	}
	// No controlling terminal: /dev/tty cannot be opened (sudo could not prompt).
	res, _ = x.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "( : < /dev/tty ) 2>/dev/null && echo has-tty || echo no-ctty"}, Timeout: 5 * time.Second})
	if !strings.Contains(res.Output, "no-ctty") {
		t.Errorf("controlling tty reachable: %q", res.Output)
	}
	start := time.Now()
	res, err = x.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "sleep 30"}, Timeout: 200 * time.Millisecond})
	if err == nil || !res.TimedOut {
		t.Errorf("expected timeout, got %v %+v", err, res)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("timeout took %s", time.Since(start))
	}
	if _, err := x.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit 3"}}); err == nil {
		t.Error("exit 3 should fail")
	}
}

func TestTail(t *testing.T) {
	if Tail("  abc  ", 10) != "abc" || Tail("abcdef", 3) != "...def" {
		t.Error("Tail")
	}
}
