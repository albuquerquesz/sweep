// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package mountinfo

import (
	"strings"
	"testing"
)

const sample = `22 1 0:30 /@ / rw,relatime shared:1 - btrfs /dev/nvme0n1p2 rw,ssd,subvolid=256,subvol=/@
23 22 0:30 /@home /home rw,relatime shared:2 - btrfs /dev/nvme0n1p2 rw,ssd,subvolid=257,subvol=/@home
40 23 0:30 /@home/u/Documents /home/u/.cache/yay/pkg\040src rw,relatime shared:2 - btrfs /dev/nvme0n1p2 rw
50 22 0:45 / /tmp rw,nosuid shared:5 - tmpfs tmpfs rw
garbage line
`

func TestParseAndContaining(t *testing.T) {
	ms, err := Parse(strings.NewReader(sample))
	if err != nil || len(ms) != 4 {
		t.Fatalf("Parse = %+v, %v", ms, err)
	}
	if ms[2].MountPoint != "/home/u/.cache/yay/pkg src" || ms[2].Source != "/dev/nvme0n1p2" || ms[3].FSType != "tmpfs" {
		t.Errorf("fields: %+v", ms)
	}
	if m, ok := Containing(ms, "/home/u/x"); !ok || m.MountPoint != "/home" {
		t.Errorf("Containing(/home/u/x) = %+v", m)
	}
	if m, ok := Containing(ms, "/etc"); !ok || m.MountPoint != "/" {
		t.Errorf("Containing(/etc) = %+v", m)
	}
	if m, _ := Containing(ms, "/homework"); m.MountPoint != "/" {
		t.Errorf("Containing(/homework) = %+v", m)
	}
}
