// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package mole

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetect(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".local/share/mole")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "mole"), []byte("#!/bin/bash\n"), 0o755)
	os.WriteFile(filepath.Join(root, "mo"), []byte("#!/bin/bash\n"), 0o755)
	os.WriteFile(filepath.Join(root, "VERSION"), []byte("0.8.0\n"), 0o644)
	bin := filepath.Join(home, ".local/bin")
	os.MkdirAll(bin, 0o755)
	os.Symlink(filepath.Join(root, "mo"), filepath.Join(bin, "mo"))

	none := func(string) (string, error) { return "", errors.New("not found") }
	in, ok := Detect(none, home)
	if !ok || in.Version != "0.8.0" || in.Bin != filepath.Join(bin, "mo") {
		t.Fatalf("Detect = %+v %v", in, ok)
	}
	c := in.CleanCmd(home)
	if len(c.Args) != 1 || c.Args[0] != "clean" || c.Timeout == 0 {
		t.Errorf("clean cmd = %+v", c)
	}

	// An unrelated `mo` (e.g. the mustache tool) is not Mole.
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "mo"), []byte("#!/bin/bash\n"), 0o755)
	look := func(string) (string, error) { return filepath.Join(other, "mo"), nil }
	if _, ok := Detect(look, t.TempDir()); ok {
		t.Error("unrelated mo detected as Mole")
	}
}
