// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package disk measures free space, evaluates threshold levels and sizes
// directory trees.
package disk

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/mountinfo"
)

// BtrfsMagic is the statfs f_type of btrfs.
const BtrfsMagic = 0x9123683E

// Usage is one filesystem's space as seen by an unprivileged user.
type Usage struct {
	Mount string `json:"mount"`
	Total int64  `json:"total"`
	Free  int64  `json:"free"` // available to non-root (df "Avail")
	Used  int64  `json:"used"`
	FSID  string `json:"-"`
	// Source is the block device backing the mount ("/dev/nvme0n1p2"),
	// from /proc/self/mountinfo; empty for virtual filesystems.
	Source string `json:"-"`
	Btrfs  bool   `json:"btrfs"`
}

// key identifies the filesystem: btrfs mixes the subvolume into f_fsid, so
// subvolumes of one pool (/ and /home) only match by their block device.
func (u Usage) key() string {
	if u.Source != "" {
		return "src:" + u.Source
	}
	return "fsid:" + u.FSID
}

// UsedPercent is used/(used+avail), like df's Use%.
func (u Usage) UsedPercent() int {
	d := u.Used + u.Free
	if d <= 0 {
		return 0
	}
	return int((u.Used*100 + d - 1) / d)
}

// Provider returns filesystem usage for a path.
type Provider interface {
	Usage(path string) (Usage, error)
}

// Statfs is the real Provider.
type Statfs struct{}

// Usage calls statfs(2).
func (Statfs) Usage(path string) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return Usage{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bs := int64(st.Frsize)
	if bs == 0 {
		bs = int64(st.Bsize)
	}
	total := int64(st.Blocks) * bs
	free := int64(st.Bfree) * bs
	return Usage{
		Mount:  path,
		Total:  total,
		Free:   int64(st.Bavail) * bs,
		Used:   total - free,
		FSID:   fmt.Sprintf("%x:%x", st.Fsid.X__val[0], st.Fsid.X__val[1]),
		Source: blockSource(path),
		Btrfs:  uint32(st.Type) == BtrfsMagic,
	}, nil
}

// blockSource returns the block device mounted at (or containing) path.
func blockSource(path string) string {
	ms, err := mountinfo.Read()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	m, ok := mountinfo.Containing(ms, path)
	if !ok || !strings.HasPrefix(m.Source, "/dev/") {
		return ""
	}
	return m.Source
}

// Collect returns usage for each mount, reporting a shared filesystem once.
func Collect(p Provider, mounts []string) ([]Usage, []error) {
	seen := map[string]bool{}
	var out []Usage
	var errs []error
	for _, m := range mounts {
		u, err := p.Usage(m)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		k := u.key()
		if (u.Source != "" || u.FSID != "") && seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, u)
	}
	return out, errs
}

// Level is the alert level of a filesystem.
type Level string

const (
	OK       Level = "ok"
	Warn     Level = "warn"
	Critical Level = "critical"
)

// Rank orders levels: ok < warn < critical.
func (l Level) Rank() int {
	switch l {
	case Warn:
		return 1
	case Critical:
		return 2
	}
	return 0
}

// Evaluate returns the level of u: critical when free < act, warn when
// free < warn, ok otherwise.
func Evaluate(u Usage, warn, act config.Threshold) Level {
	switch {
	case u.Free < act.For(u.Total):
		return Critical
	case u.Free < warn.For(u.Total):
		return Warn
	}
	return OK
}

// Worst returns the highest level.
func Worst(levels ...Level) Level {
	w := OK
	for _, l := range levels {
		if l.Rank() > w.Rank() {
			w = l
		}
	}
	return w
}

// TreeStat is the on-disk size and newest modification time of a tree.
type TreeStat struct {
	Path   string
	Bytes  int64
	Newest time.Time
	Err    error
}

func allocated(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return fi.Size()
}

// Measure walks root without following symlinks or crossing devices and
// sums allocated bytes: what deleting the tree would free. A hardlinked file
// (pnpm's node_modules/.pnpm, links into its store) only frees space when
// every one of its links is inside the tree, so it is counted once and only
// when all its links were seen.
func Measure(ctx context.Context, root string) TreeStat {
	ts := TreeStat{Path: root}
	info, err := os.Lstat(root)
	if err != nil {
		ts.Err = err
		return ts
	}
	ts.Newest = info.ModTime()
	ts.Bytes = allocated(info)
	if !info.IsDir() {
		return ts
	}
	var dev uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		dev = uint64(st.Dev)
	}
	type link struct {
		nlink, seen uint64
		bytes       int64
	}
	links := map[[2]uint64]*link{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == root {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			if d.IsDir() && uint64(st.Dev) != dev {
				return fs.SkipDir
			}
			if st.Nlink > 1 && !d.IsDir() {
				k := [2]uint64{uint64(st.Dev), st.Ino}
				l := links[k]
				if l == nil {
					l = &link{nlink: uint64(st.Nlink), bytes: allocated(fi)}
					links[k] = l
				}
				l.seen++
				if fi.ModTime().After(ts.Newest) {
					ts.Newest = fi.ModTime()
				}
				return nil
			}
		}
		ts.Bytes += allocated(fi)
		if fi.ModTime().After(ts.Newest) {
			ts.Newest = fi.ModTime()
		}
		return nil
	})
	for _, l := range links {
		if l.seen >= l.nlink {
			ts.Bytes += l.bytes
		}
	}
	if ctx.Err() != nil {
		ts.Err = ctx.Err()
	}
	return ts
}

// MeasureAll sizes many trees concurrently, preserving order.
func MeasureAll(ctx context.Context, paths []string) []TreeStat {
	out := make([]TreeStat, len(paths))
	workers := runtime.NumCPU() * 2
	if workers > 16 {
		workers = 16
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p string) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = Measure(ctx, p)
		}(i, p)
	}
	wg.Wait()
	return out
}

// Settle forces a filesystem commit (sync) and polls free space until three
// consecutive readings agree or the timeout elapses. btrfs returns unlinked
// extents only after the transaction commits and the cleaner runs, so a
// reading taken right after deleting undercounts.
func Settle(ctx context.Context, p Provider, mount string, interval, timeout time.Duration) (Usage, error) {
	syscall.Sync()
	deadline := time.Now().Add(timeout)
	var last Usage
	same := 0
	for {
		u, err := p.Usage(mount)
		if err != nil {
			return last, err
		}
		if u.Free == last.Free {
			same++
		} else {
			same = 1
		}
		last = u
		if same >= 3 || time.Now().After(deadline) {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(interval):
		}
	}
}
