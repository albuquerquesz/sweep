// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package history appends and reads sweep's JSONL run log at
// $XDG_STATE_HOME/sweep/history.jsonl.
package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Action is one recorded action.
type Action struct {
	Rule   string `json:"rule"`
	Path   string `json:"path,omitempty"`
	Status string `json:"status"`
	Bytes  int64  `json:"bytes"`
	Error  string `json:"error,omitempty"`
	Output string `json:"output,omitempty"`
}

// Entry is one line of history.jsonl.
type Entry struct {
	Time      time.Time `json:"time"`
	Command   string    `json:"command"`
	Level     string    `json:"level,omitempty"`
	DiskLevel string    `json:"disk_level,omitempty"`
	Actions   []Action  `json:"actions,omitempty"`
	Estimated int64     `json:"estimated_bytes,omitempty"`
	Freed     int64     `json:"freed_bytes"`
	Errors    []string  `json:"errors,omitempty"`
	Note      string    `json:"note,omitempty"`
}

// MaxBytes rotates the log to history.jsonl.1 beyond this size.
const MaxBytes = 5 << 20

// Log is a history file.
type Log struct{ Path string }

// New returns the log under stateDir.
func New(stateDir string) Log { return Log{Path: filepath.Join(stateDir, "history.jsonl")} }

// Append writes one entry.
func (l Log) Append(e Entry) error {
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	if fi, err := os.Stat(l.Path); err == nil && fi.Size() > MaxBytes {
		_ = os.Rename(l.Path, l.Path+".1")
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// Read returns all entries, oldest first. Malformed lines are skipped.
func (l Log) Read() ([]Entry, error) {
	f, err := os.Open(l.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		// ReadBytes has no line-length limit (the file is rotated at
		// MaxBytes), so one huge entry cannot make the whole log unreadable.
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) == nil {
				out = append(out, e)
			}
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// Last returns the newest entry whose command is cmd.
func Last(entries []Entry, cmd string) (Entry, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Command == cmd {
			return entries[i], true
		}
	}
	return Entry{}, false
}
