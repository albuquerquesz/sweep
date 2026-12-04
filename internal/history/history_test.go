// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package history

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestAppendRead(t *testing.T) {
	l := New(t.TempDir() + "/sweep")
	if es, err := l.Read(); err != nil || len(es) != 0 {
		t.Fatalf("empty read = %v %v", es, err)
	}
	t0 := time.Now().Truncate(time.Second)
	l.Append(Entry{Time: t0, Command: "check", DiskLevel: "warn"})
	l.Append(Entry{Time: t0.Add(time.Minute), Command: "clean", Level: "safe", Freed: 1 << 30,
		Actions: []Action{{Rule: "npm-cache", Status: "done", Bytes: 1 << 30}}, Errors: []string{"x"}})
	f, _ := os.OpenFile(l.Path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n")
	f.Close()
	es, err := l.Read()
	if err != nil || len(es) != 2 {
		t.Fatalf("read = %d entries, %v", len(es), err)
	}
	last, ok := Last(es, "clean")
	if !ok || last.Freed != 1<<30 || last.Actions[0].Rule != "npm-cache" {
		t.Errorf("Last = %+v", last)
	}
	if _, ok := Last(es, "scan"); ok {
		t.Error("Last found a missing command")
	}
	if fi, _ := os.Stat(l.Path); fi.Mode().Perm() != 0o600 {
		t.Errorf("history mode = %v", fi.Mode().Perm())
	}
}

// An entry larger than any scanner buffer must not hide the others.
func TestReadHugeLine(t *testing.T) {
	l := New(t.TempDir())
	l.Append(Entry{Command: "clean", Freed: 1})
	big := Entry{Command: "clean", Freed: 2}
	for i := 0; i < 1100; i++ { // ~4.5MB: above the old 4MiB scanner limit, below MaxBytes
		big.Actions = append(big.Actions, Action{Rule: "trash", Output: strings.Repeat("x", 4000)})
	}
	l.Append(big)
	l.Append(Entry{Command: "check", Freed: 3})
	es, err := l.Read()
	if err != nil || len(es) != 3 || es[2].Freed != 3 {
		t.Fatalf("Read = %d entries, %v", len(es), err)
	}
}
