// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Binary unit multipliers. sweep follows df -h: "40G" means 40 GiB.
const (
	KiB int64 = 1 << 10
	MiB int64 = 1 << 20
	GiB int64 = 1 << 30
	TiB int64 = 1 << 40
)

// ParseSize parses a human size such as "40G", "512M", "1.5T", "100GiB" or a
// plain byte count. Units are binary (powers of 1024) and case-insensitive.
func ParseSize(s string) (int64, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, fmt.Errorf("empty size")
	}
	upper := strings.ToUpper(t)
	bad := fmt.Errorf("invalid size %q (want e.g. 40G, 512M, 1.5T)", s)
	if u, ok := strings.CutSuffix(upper, "IB"); ok {
		// "iB" is only valid after a unit letter: "40GiB", not "40iB".
		if n := len(u); n == 0 || !strings.ContainsRune("KMGT", rune(u[n-1])) {
			return 0, bad
		}
		upper = u
	} else {
		upper = strings.TrimSuffix(upper, "B")
	}
	mult := int64(1)
	if n := len(upper); n > 0 {
		switch upper[n-1] {
		case 'K':
			mult = KiB
		case 'M':
			mult = MiB
		case 'G':
			mult = GiB
		case 'T':
			mult = TiB
		}
		if mult != 1 {
			upper = upper[:n-1]
		}
	}
	upper = strings.TrimSpace(upper)
	f, err := strconv.ParseFloat(upper, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid size %q (want e.g. 40G, 512M, 1.5T)", s)
	}
	if f < 0 {
		return 0, fmt.Errorf("invalid size %q: negative", s)
	}
	v := f * float64(mult)
	if v > math.MaxInt64/2 {
		return 0, fmt.Errorf("invalid size %q: too large", s)
	}
	return int64(v), nil
}

// Threshold is a free-space threshold: either an absolute byte count or a
// percentage of the filesystem's total size.
type Threshold struct {
	Bytes   int64
	Percent float64 // 0 < Percent <= 100 when set
	Raw     string
}

// ParseThreshold accepts "40G" style sizes and "10%" style percentages.
func ParseThreshold(s string) (Threshold, error) {
	t := strings.TrimSpace(s)
	if strings.HasSuffix(t, "%") {
		p, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(t, "%")), 64)
		if err != nil || math.IsNaN(p) || p <= 0 || p > 100 {
			return Threshold{}, fmt.Errorf("invalid percentage %q (want 0 < N <= 100)", s)
		}
		return Threshold{Percent: p, Raw: t}, nil
	}
	b, err := ParseSize(t)
	if err != nil {
		return Threshold{}, err
	}
	return Threshold{Bytes: b, Raw: t}, nil
}

// For returns the threshold in bytes for a filesystem of the given total size.
func (t Threshold) For(total int64) int64 {
	if t.Percent > 0 {
		return int64(float64(total) * t.Percent / 100)
	}
	return t.Bytes
}

func (t Threshold) String() string {
	if t.Raw != "" {
		return t.Raw
	}
	if t.Percent > 0 {
		return strconv.FormatFloat(t.Percent, 'f', -1, 64) + "%"
	}
	return FormatBytes(t.Bytes)
}

// FormatBytes renders a byte count like df -h (binary units, one decimal).
func FormatBytes(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	units := []string{"B", "K", "M", "G", "T", "P"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	var s string
	switch {
	case i == 0:
		s = fmt.Sprintf("%dB", n)
	case f >= 100:
		s = fmt.Sprintf("%.0f%s", f, units[i])
	default:
		s = fmt.Sprintf("%.1f%s", f, units[i])
	}
	if neg {
		return "-" + s
	}
	return s
}
