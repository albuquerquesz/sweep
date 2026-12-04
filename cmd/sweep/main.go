// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Command sweep watches free disk space and cleans before the disk fills.
package main

import (
	"os"

	"github.com/albuquerquesz/sweep/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
