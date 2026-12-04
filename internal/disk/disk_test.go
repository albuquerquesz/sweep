// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package disk

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
)

func th(s string) config.Threshold {
	t, err := config.ParseThreshold(s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestEvaluate(t *testing.T) {
	G := config.GiB
	tests := []struct {
		name      string
		free      int64
		total     int64
		warn, act string
		want      Level
	}{
		{"plenty", 100 * G, 500 * G, "40G", "15G", OK},
		{"exactly warn is ok", 40 * G, 500 * G, "40G", "15G", OK},
		{"below warn", 39 * G, 500 * G, "40G", "15G", Warn},
		{"exactly act is warn", 15 * G, 500 * G, "40G", "15G", Warn},
		{"below act", 14 * G, 500 * G, "40G", "15G", Critical},
		{"percent ok", 60 * G, 500 * G, "10%", "5%", OK},
		{"percent warn", 49 * G, 500 * G, "10%", "5%", Warn},
		{"percent critical", 24 * G, 500 * G, "10%", "5%", Critical},
		{"mixed", 30 * G, 500 * G, "10%", "15G", Warn},
		{"zero free", 0, 500 * G, "40G", "15G", Critical},
	}
	for _, tt := range tests {
		u := Usage{Free: tt.free, Total: tt.total}
		if got := Evaluate(u, th(tt.warn), th(tt.act)); got != tt.want {
			t.Errorf("%s: Evaluate = %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestWorst(t *testing.T) {
	if Worst() != OK || Worst(OK, Warn) != Warn || Worst(Critical, Warn, OK) != Critical {
		t.Fatal("Worst ordering broken")
	}
}

type fakeProv struct {
	m     map[string]Usage
	seq   []int64
	calls int
}

func (f *fakeProv) Usage(p string) (Usage, error) {
	u := f.m[p]
	if f.seq != nil {
		i := f.calls
		if i >= len(f.seq) {
			i = len(f.seq) - 1
		}
		u.Free = f.seq[i]
		f.calls++
	}
	return u, nil
}

func TestCollectDedupesSharedFilesystem(t *testing.T) {
	p := &fakeProv{m: map[string]Usage{
		"/":     {Mount: "/", FSID: "a"},
		"/home": {Mount: "/home", FSID: "a"},
		"/data": {Mount: "/data", FSID: "b"},
	}}
	us, errs := Collect(p, []string{"/", "/home", "/data"})
	if len(errs) != 0 || len(us) != 2 || us[0].Mount != "/" || us[1].Mount != "/data" {
		t.Fatalf("Collect = %+v %v", us, errs)
	}
}

// btrfs subvolumes of one pool have different f_fsid values but the same
// block device; they are one filesystem and must be reported once.
func TestCollectDedupesBtrfsSubvolumes(t *testing.T) {
	p := &fakeProv{m: map[string]Usage{
		"/":     {Mount: "/", FSID: "126750279bdf28d2", Source: "/dev/nvme0n1p2", Btrfs: true},
		"/home": {Mount: "/home", FSID: "126750279bdf28d3", Source: "/dev/nvme0n1p2", Btrfs: true},
		"/data": {Mount: "/data", FSID: "126750279bdf28d3", Source: "/dev/sda1"},
	}}
	us, _ := Collect(p, []string{"/", "/home", "/data"})
	if len(us) != 2 || us[0].Mount != "/" || us[1].Mount != "/data" {
		t.Fatalf("Collect = %+v", us)
	}
}

func TestSettleWaitsForStableReadings(t *testing.T) {
	p := &fakeProv{m: map[string]Usage{"/": {}}, seq: []int64{10, 20, 30, 30, 30, 30}}
	u, err := Settle(context.Background(), p, "/", time.Millisecond, time.Second)
	if err != nil || u.Free != 30 {
		t.Fatalf("Settle = %+v %v", u, err)
	}
	if p.calls != 5 {
		t.Errorf("calls = %d, want 5 (3 equal readings)", p.calls)
	}
}

func TestMeasure(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "a/b"), 0o755)
	os.WriteFile(filepath.Join(d, "a/b/f"), make([]byte, 64<<10), 0o644)
	os.WriteFile(filepath.Join(d, "a/g"), make([]byte, 64<<10), 0o644)
	// A symlink to a big file outside must not be followed.
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "big"), make([]byte, 1<<20), 0o644)
	os.Symlink(filepath.Join(out, "big"), filepath.Join(d, "link"))
	old := time.Now().Add(-90 * 24 * time.Hour)
	os.Chtimes(filepath.Join(d, "a/g"), old, old)
	st := Measure(context.Background(), d)
	if st.Err != nil {
		t.Fatal(st.Err)
	}
	if st.Bytes < 128<<10 || st.Bytes > 512<<10 {
		t.Errorf("Bytes = %d, want ~128K (symlink target excluded)", st.Bytes)
	}
	all := MeasureAll(context.Background(), []string{filepath.Join(d, "a"), filepath.Join(d, "missing")})
	if all[0].Bytes == 0 || all[1].Err == nil {
		t.Errorf("MeasureAll = %+v", all)
	}
}

func TestUsedPercent(t *testing.T) {
	u := Usage{Used: 61, Free: 39}
	if u.UsedPercent() != 61 {
		t.Errorf("UsedPercent = %d", u.UsedPercent())
	}
	if (Usage{}).UsedPercent() != 0 {
		t.Error("zero usage")
	}
}

// Files hardlinked from outside the tree (pnpm store -> node_modules/.pnpm)
// free nothing when the tree is deleted; links fully inside still count.
func TestMeasureHardlinks(t *testing.T) {
	base := t.TempDir()
	store := filepath.Join(base, "store")
	nm := filepath.Join(base, "nm")
	os.MkdirAll(store, 0o755)
	os.MkdirAll(nm, 0o755)
	big := make([]byte, 256<<10)
	os.WriteFile(filepath.Join(store, "pkg"), big, 0o644)
	if err := os.Link(filepath.Join(store, "pkg"), filepath.Join(nm, "pkg")); err != nil {
		t.Skip(err)
	}
	os.WriteFile(filepath.Join(nm, "own"), big, 0o644)
	os.Link(filepath.Join(nm, "own"), filepath.Join(nm, "own2"))
	st := Measure(context.Background(), nm)
	if st.Bytes < 256<<10 || st.Bytes >= 2*(256<<10) {
		t.Errorf("Bytes = %d, want ~256K (store-linked file excluded, internal link once)", st.Bytes)
	}
}
