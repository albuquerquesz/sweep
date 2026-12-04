// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package mountinfo parses /proc/self/mountinfo.
package mountinfo

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Mount is one line of mountinfo.
type Mount struct {
	ID         int
	MajorMinor string // "8:2"
	Root       string // path inside the filesystem that is mounted here
	MountPoint string
	FSType     string
	Source     string // e.g. /dev/nvme0n1p2, tmpfs
}

// Path is the mountinfo file of the current process.
const Path = "/proc/self/mountinfo"

// Read parses the current process's mountinfo.
func Read() ([]Mount, error) {
	f, err := os.Open(Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads mountinfo lines. Malformed lines are skipped.
func Parse(r io.Reader) ([]Mount, error) {
	var out []Mount
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// id parent major:minor root mountpoint options [optional...] - fstype source superopts
		sep := -1
		for i, x := range f {
			if x == "-" && i >= 6 {
				sep = i
				break
			}
		}
		if len(f) < 6 || sep < 0 || sep+2 >= len(f) {
			continue
		}
		id, _ := strconv.Atoi(f[0])
		out = append(out, Mount{
			ID:         id,
			MajorMinor: f[2],
			Root:       Unescape(f[3]),
			MountPoint: Unescape(f[4]),
			FSType:     f[sep+1],
			Source:     Unescape(f[sep+2]),
		})
	}
	return out, sc.Err()
}

// Unescape decodes the octal escapes (\040 for space, \011, \012, \134)
// the kernel uses in mountinfo fields.
func Unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Containing returns the mount whose mount point is the longest prefix of
// the absolute, symlink-free path p.
func Containing(ms []Mount, p string) (Mount, bool) {
	p = filepath.Clean(p)
	best := -1
	for i, m := range ms {
		mp := m.MountPoint
		if p == mp || mp == "/" || strings.HasPrefix(p, mp+"/") {
			if best < 0 || len(mp) >= len(ms[best].MountPoint) {
				best = i
			}
		}
	}
	if best < 0 {
		return Mount{}, false
	}
	return ms[best], true
}
