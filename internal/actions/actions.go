// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package actions turns discovered items into a plan and executes it. All
// path removals go through safety.Remover; all commands go through
// run.Runner. In dry-run mode neither is called.
package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/albuquerquesz/sweep/internal/mole"
	"github.com/albuquerquesz/sweep/internal/rules"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
)

// Plan is an ordered list of items for one clean level.
type Plan struct {
	Level rules.Level
	Items []rules.Item
	Skips []rules.Skip
}

// Estimate sums the plan's item sizes.
func (p Plan) Estimate() int64 {
	var t int64
	for _, it := range p.Items {
		t += it.Bytes
	}
	return t
}

// Build discovers items for level and puts Mole first when installed.
//
// Mole deletes outside sweep's safety.Remover, so config.protect, the
// worktree rules and the main-checkout guarantee do not bind it. sweep
// therefore skips Mole entirely while protect is non-empty, and runs
// 'mo purge --yes' only when the config opts in with mole_purge = true.
func Build(ctx context.Context, env *rules.Env, level rules.Level, mo *mole.Install) Plan {
	var skips []rules.Skip
	if mo != nil && env.Cfg != nil && len(env.Cfg.Protect) > 0 {
		skips = append(skips, rules.Skip{Rule: "mole", Path: "mo", Reason: "Mole is not run while config 'protect' is set: Mole does not know sweep's protected paths (sweep's own rules run instead)"})
		mo = nil
	}
	env.MoleClean = mo != nil
	res := rules.Discover(ctx, env, level)
	p := Plan{Level: level}
	if mo != nil {
		c := mo.CleanCmd(env.Paths.Home)
		p.Items = append(p.Items, rules.Item{
			Rule: "mole-clean", Level: rules.Safe, Label: "Mole: mo clean",
			Path: "mo clean", Note: "system and app caches (Mole decides; sudo steps are skipped unattended)",
			Command: &rules.Command{Cmd: c, Mole: true}, CmdLine: "mo clean",
		})
		if level == rules.Deep && (env.Cfg == nil || !env.Cfg.MolePurge) {
			skips = append(skips, rules.Skip{Rule: "mole-purge", Path: "mo purge", Reason: "not run: 'mo purge --yes' removes build artifacts in any project Mole rates old, main checkouts included, outside sweep's checks; set mole_purge = true to opt in"})
		}
		if level == rules.Deep && env.Cfg != nil && env.Cfg.MolePurge {
			c := mo.PurgeCmd(env.Paths.Home)
			p.Items = append(p.Items, rules.Item{
				Rule: "mole-purge", Level: rules.Deep, Label: "Mole: mo purge --yes",
				Path: "mo purge --yes", Note: "project build artifacts Mole rates old",
				Command: &rules.Command{Cmd: c, Mole: true}, CmdLine: "mo purge --yes",
			})
		}
	}
	p.Items = append(p.Items, res.Items...)
	p.Skips = append(skips, res.Skips...)
	return p
}

// Outcome records what happened to one item.
type Outcome struct {
	Rule   string `json:"rule"`
	Label  string `json:"label"`
	Path   string `json:"path,omitempty"`
	Status string `json:"status"` // done, failed, refused, skipped, dry-run
	Freed  int64  `json:"freed"`
	Approx bool   `json:"approx,omitempty"` // Freed is an upper bound (prune commands)
	Error  string `json:"error,omitempty"`
	Output string `json:"output,omitempty"`
}

// Executor runs a plan.
type Executor struct {
	Remover *safety.Remover
	Runner  run.Runner
	DryRun  bool
	Log     io.Writer // progress lines; may be nil
}

func (x *Executor) logf(format string, a ...any) {
	if x.Log != nil {
		fmt.Fprintf(x.Log, format+"\n", a...)
	}
}

// Execute runs every item. It never stops early: each failure is recorded.
func (x *Executor) Execute(ctx context.Context, p Plan) []Outcome {
	var out []Outcome
	for _, it := range p.Items {
		if ctx.Err() != nil {
			out = append(out, Outcome{Rule: it.Rule, Label: it.Label, Path: it.Path, Status: "failed", Error: ctx.Err().Error()})
			continue
		}
		out = append(out, x.one(ctx, it))
	}
	return out
}

func (x *Executor) one(ctx context.Context, it rules.Item) Outcome {
	o := Outcome{Rule: it.Rule, Label: it.Label, Path: it.Path}
	if x.DryRun {
		o.Status = "dry-run"
		o.Freed = it.Bytes
		if it.IsCommand() {
			x.logf("  would run  %s", it.CmdLine)
		} else {
			x.logf("  would remove  %s", it.Path)
		}
		return o
	}
	if it.Recheck != nil {
		if why := it.Recheck(); why != "" {
			o.Status, o.Error = "skipped", why
			x.logf("  skipped  %s: %s", it.Path, why)
			return o
		}
	}
	if it.IsCommand() {
		return x.command(ctx, it, o)
	}
	return x.paths(it, o)
}

func (x *Executor) paths(it rules.Item, o Outcome) Outcome {
	var errs []string
	refused := false
	for i, p := range append([]string{it.Path}, it.AlsoRemove...) {
		if i > 0 && len(errs) > 0 {
			// AlsoRemove (a trash entry's .trashinfo) describes it.Path;
			// dropping it while data remains would leave an invisible orphan.
			break
		}
		n, err := x.Remover.Remove(p, it.Allow)
		o.Freed += n
		if err != nil {
			if safety.IsRefused(err) {
				refused = true
			}
			errs = append(errs, err.Error())
		}
	}
	switch {
	case len(errs) == 0:
		o.Status = "done"
	case refused:
		o.Status = "refused"
	default:
		o.Status = "failed"
	}
	o.Error = strings.Join(errs, "; ")
	return o
}

func (x *Executor) command(ctx context.Context, it rules.Item, o Outcome) Outcome {
	for _, pre := range it.Pre {
		if _, err := x.Remover.Remove(pre.Path, pre.Allow); err != nil {
			x.logf("  pre-step failed for %s: %v", pre.Path, err)
		}
	}
	x.logf("  running  %s", it.CmdLine)
	res, err := x.Runner.Run(ctx, it.Command.Cmd)
	if err != nil && it.Command.RetryIf != "" && strings.Contains(res.Output, it.Command.RetryIf) {
		x.logf("  retrying %s", it.CmdLine)
		res, err = x.Runner.Run(ctx, it.Command.Cmd)
	}
	o.Output = run.Tail(res.Output, 4000)
	if err == nil {
		o.Status = "done"
		o.Freed = it.Bytes
		// docker builder prune, uv cache prune, pnpm store prune and Mole
		// remove an unknown part of what was measured.
		o.Approx = it.Approx || it.Command.Mole
		return o
	}
	o.Error = err.Error()
	o.Status = "failed"
	if len(it.Fallback) > 0 && !errors.Is(ctx.Err(), context.Canceled) {
		x.logf("  %s failed; removing paths directly", it.CmdLine)
		fb := Outcome{}
		var ferrs []string
		for _, f := range it.Fallback {
			n, ferr := x.Remover.Remove(f.Path, f.Allow)
			fb.Freed += n
			if ferr != nil {
				ferrs = append(ferrs, ferr.Error())
			}
		}
		o.Freed = fb.Freed
		if len(ferrs) == 0 {
			o.Status = "done"
			o.Error += " (fallback removal succeeded)"
		} else {
			o.Error += "; fallback: " + strings.Join(ferrs, "; ")
		}
	}
	return o
}

// Summary totals outcomes. freed counts only outcomes whose size is known;
// upper-bound estimates (prune commands) are reported by UpperBound.
func Summary(os []Outcome) (freed int64, failed int) {
	for _, o := range os {
		if !o.Approx {
			freed += o.Freed
		}
		if o.Status == "failed" || o.Status == "refused" {
			failed++
		}
	}
	return
}

// UpperBound sums the sizes of outcomes that are only upper bounds.
func UpperBound(os []Outcome) (n int64) {
	for _, o := range os {
		if o.Approx {
			n += o.Freed
		}
	}
	return
}
