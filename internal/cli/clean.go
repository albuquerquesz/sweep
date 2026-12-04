// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/albuquerquesz/sweep/internal/actions"
	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/history"
	"github.com/albuquerquesz/sweep/internal/notify"
	"github.com/albuquerquesz/sweep/internal/rules"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/state"
)

var errRoot = errors.New("refusing to run as root: sweep cleans your user's caches; run it as your user (system-level steps are printed by 'sweep guard install')")

// group aggregates plan items by label for display.
type group struct {
	Label  string
	Count  int
	Bytes  int64
	Approx bool
	Cmd    string
	Note   string
}

func groupItems(items []rules.Item) []group {
	idx := map[string]int{}
	var gs []group
	for _, it := range items {
		i, ok := idx[it.Label]
		if !ok {
			i = len(gs)
			idx[it.Label] = i
			gs = append(gs, group{Label: it.Label, Cmd: it.CmdLine, Note: it.Note})
		}
		gs[i].Count++
		gs[i].Bytes += it.Bytes
		gs[i].Approx = gs[i].Approx || it.Approx
	}
	return gs
}

func sizeCol(g group) string {
	switch {
	case g.Bytes == 0 && (g.Approx || g.Cmd != ""):
		return "?"
	case g.Approx:
		return "≤" + human(g.Bytes)
	}
	return human(g.Bytes)
}

// totalCol renders a total, marked as an upper bound when any item is one.
func totalCol(items []rules.Item) string {
	var t int64
	approx := false
	for _, it := range items {
		t += it.Bytes
		approx = approx || (it.Approx && it.Bytes > 0)
	}
	if approx {
		return "≤" + human(t)
	}
	return human(t)
}

func (a *App) printPlan(p actions.Plan) {
	w := a.Out
	fmt.Fprintf(w, "Plan (%s):\n", p.Level)
	if len(p.Items) == 0 {
		fmt.Fprintln(w, "  nothing to do")
	}
	for _, g := range groupItems(p.Items) {
		what := g.Cmd
		if what == "" {
			what = fmt.Sprintf("%d item(s)", g.Count)
		} else {
			what = "runs: " + what
		}
		fmt.Fprintf(w, "  %9s  %s  [%s]\n", sizeCol(g), g.Label, what)
		if g.Note != "" {
			fmt.Fprintf(w, "             %s\n", g.Note)
		}
	}
	fmt.Fprintf(w, "  ---------\n  %9s  estimated total\n", totalCol(p.Items))
	if len(p.Skips) > 0 {
		fmt.Fprintf(w, "Skipped (%d):\n", len(p.Skips))
		for i, s := range p.Skips {
			if i == 8 {
				fmt.Fprintf(w, "  ... and %d more\n", len(p.Skips)-8)
				break
			}
			fmt.Fprintf(w, "  %s  %s: %s\n", s.Rule, a.tilde(s.Path), s.Reason)
		}
	}
}

// lock takes an exclusive, non-blocking lock so two cleans never overlap.
func (a *App) lock() (func(), error) {
	dir := a.Paths.StateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "clean.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another sweep clean is running")
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

type cleanOpts struct {
	level  rules.Level
	dryRun bool
	yes    bool
	notify bool
	source string // "clean" or "check"
}

type cleanResult struct {
	estimated int64
	observed  int64
	freeNow   int64
	failed    int
}

func (a *App) cmdClean(ctx context.Context, args []string) error {
	fs := a.flags("clean")
	level := fs.String("level", "safe", "safe or deep")
	dry := fs.Bool("dry-run", false, "show the plan, change nothing")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	fs.BoolVar(yes, "y", false, "same as --yes")
	nt := fs.Bool("notify", false, "send a desktop notification with the result")
	safe := fs.Bool("safe", false, "same as --level safe")
	deep := fs.Bool("deep", false, "same as --level deep")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	if *safe {
		*level = "safe"
	}
	if *deep {
		*level = "deep"
	}
	lv, ok := rules.ParseLevel(*level)
	if !ok {
		return usageError{fmt.Sprintf("--level must be safe or deep, not %q", *level)}
	}
	_, err := a.clean(ctx, cleanOpts{level: lv, dryRun: *dry, yes: *yes, notify: *nt, source: "clean"})
	return err
}

func (a *App) clean(ctx context.Context, o cleanOpts) (cleanResult, error) {
	var r cleanResult
	if a.Root && !o.dryRun {
		return r, errRoot
	}
	if !o.dryRun && !o.yes && !a.StdinTTY {
		return r, usageError{"stdin is not a terminal: pass --yes to clean unattended (or --dry-run to preview)"}
	}
	in, hasMole := a.mole()
	if !hasMole {
		in = nil
	}
	fmt.Fprintf(a.Out, "Scanning (%s)...\n", o.level)
	plan := actions.Build(ctx, a.env(false), o.level, in)
	a.printPlan(plan)
	r.estimated = plan.Estimate()
	if o.dryRun {
		x := &actions.Executor{DryRun: true, Log: a.Out}
		x.Execute(ctx, plan)
		fmt.Fprintln(a.Out, "Dry run: nothing was changed.")
		return r, nil
	}
	if len(plan.Items) == 0 {
		fmt.Fprintln(a.Out, "Nothing to clean.")
		return r, nil
	}
	if !o.yes {
		fmt.Fprint(a.Out, "Proceed? [y/N] ")
		line, _ := bufio.NewReader(a.In).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(a.Out, "Aborted; nothing was changed.")
			return r, nil
		}
	}
	unlock, err := a.lock()
	if err != nil {
		return r, err
	}
	defer unlock()

	before, _ := a.usages()
	x := &actions.Executor{Remover: a.remover(), Runner: a.Runner, Log: a.Out}
	start := a.Now()
	outs := x.Execute(ctx, plan)
	freedEst, failed := actions.Summary(outs)
	upper := actions.UpperBound(outs)
	r.failed = failed

	// Observe the real change. btrfs frees extents after the transaction
	// commits, so sync and poll until free space stops moving.
	var after []disk.Usage
	for _, u := range before {
		au, err := disk.Settle(ctx, a.Disk, u.Mount, a.SettleInterval, a.SettleTimeout)
		if err == nil {
			after = append(after, au)
			r.observed += au.Free - u.Free
			// Different filesystems' free space does not add up; report
			// the tightest one.
			if len(after) == 1 || au.Free < r.freeNow {
				r.freeNow = au.Free
			}
		}
	}
	r.estimated = freedEst

	var errs []string
	ent := history.Entry{Time: start, Command: o.source, Level: string(o.level), Estimated: freedEst, Freed: r.observed}
	for _, oc := range outs {
		ent.Actions = append(ent.Actions, history.Action{Rule: oc.Rule, Path: oc.Path, Status: oc.Status, Bytes: oc.Freed, Error: oc.Error, Output: oc.Output})
		if oc.Error != "" {
			errs = append(errs, oc.Rule+": "+oc.Error)
		}
	}
	ent.Errors = errs
	if err := a.history().Append(ent); err != nil {
		fmt.Fprintln(a.Err, "sweep: warning: history:", err)
	}

	fmt.Fprintln(a.Out)
	for _, oc := range outs {
		if oc.Status != "done" {
			fmt.Fprintf(a.Out, "  %-8s %s %s: %s\n", oc.Status, oc.Rule, a.tilde(oc.Path), run.Tail(oc.Error, 300))
		}
	}
	fmt.Fprintf(a.Out, "Removed ~%s", human(freedEst))
	if upper > 0 {
		fmt.Fprintf(a.Out, " plus up to %s through prune commands", human(upper))
	}
	fmt.Fprintf(a.Out, "; %s", freeChange(r.observed))
	if len(after) > 0 {
		fmt.Fprintf(a.Out, ", %s free now", human(r.freeNow))
	}
	fmt.Fprintln(a.Out, ".")
	// Only sizes sweep measured itself count here: prune commands report
	// upper bounds and would make this note fire for no btrfs reason.
	if anyBtrfs(before) && r.observed < freedEst/2 && freedEst > 1<<30 {
		fmt.Fprintln(a.Out, "Note: btrfs may still be releasing space; snapshots (snapper/timeshift), open files and compression also keep the observed number lower.")
	}
	if failed > 0 {
		fmt.Fprintf(a.Out, "%d action(s) failed or were refused; see 'sweep history'.\n", failed)
	}
	a.signalWaybar()
	if o.notify && a.Cfg.Notify {
		body := fmt.Sprintf("Removed ~%s; %s. %s free.", human(freedEst), freeChange(r.observed), human(r.freeNow))
		if failed > 0 {
			body += fmt.Sprintf(" %d action(s) failed.", failed)
		}
		if _, err := a.Notifier.Send(ctx, notify.Message{Summary: "sweep: " + string(o.level) + " clean finished", Body: body, Urgency: notify.Low}); err != nil {
			fmt.Fprintln(a.Err, "sweep: notification:", err)
		}
	}
	if failed > 0 {
		return r, actionsFailed{failed}
	}
	return r, nil
}

// actionsFailed makes sweep exit 1 when a clean ran but some actions failed
// or were refused, so systemd marks the unit failed.
type actionsFailed struct{ n int }

func (e actionsFailed) Error() string {
	return fmt.Sprintf("%d action(s) failed or were refused (see 'sweep history')", e.n)
}

// freeChange phrases the observed change in free space. Other writers on
// the filesystem make the delta noisy, so a shrink is not shown as negative
// "freed" space.
func freeChange(d int64) string {
	if d == 0 {
		return "free space unchanged"
	}
	if d < 0 {
		return "free space did not grow (other writes on the disk, or space still being released)"
	}
	return "free space +" + human(d)
}

func anyBtrfs(us []disk.Usage) bool {
	for _, u := range us {
		if u.Btrfs {
			return true
		}
	}
	return false
}

func (a *App) signalWaybar() {
	if a.Cfg.WaybarSignal <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = a.Runner.Run(ctx, run.Cmd{Name: "pkill", Args: []string{"-RTMIN+" + strconv.Itoa(a.Cfg.WaybarSignal), "waybar"}, Timeout: 5 * time.Second})
}

// --- scan --------------------------------------------------------------------

func (a *App) cmdScan(ctx context.Context, args []string) error {
	fs := a.flags("scan")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	res := rules.Discover(ctx, a.env(false), rules.Deep)
	rules.SortBySize(res.Items)
	if *asJSON {
		if res.Items == nil {
			res.Items = []rules.Item{}
		}
		if res.Skips == nil {
			res.Skips = []rules.Skip{}
		}
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			rules.Result
			Total int64 `json:"total_bytes"`
		}{res, res.Total()})
	}
	gs := groupItems(res.Items)
	// Groups sorted by size (items already are).
	for i := 1; i < len(gs); i++ {
		for j := i; j > 0 && gs[j].Bytes > gs[j-1].Bytes; j-- {
			gs[j], gs[j-1] = gs[j-1], gs[j]
		}
	}
	fmt.Fprintln(a.Out, "Reclaimable by sweep rules (nothing is deleted):")
	for _, g := range gs {
		lvl := ""
		for _, it := range res.Items {
			if it.Label == g.Label {
				lvl = string(it.Level)
				break
			}
		}
		fmt.Fprintf(a.Out, "  %9s  %-5s %s (%d)\n", sizeCol(g), lvl, g.Label, g.Count)
		if g.Note != "" {
			fmt.Fprintf(a.Out, "                   %s\n", g.Note)
		}
	}
	fmt.Fprintf(a.Out, "  ---------\n  %9s  total\n", totalCol(res.Items))
	n := 0
	for _, it := range res.Items {
		if n == 15 {
			break
		}
		if it.IsCommand() {
			continue
		}
		if n == 0 {
			fmt.Fprintln(a.Out, "\nLargest items:")
		}
		fmt.Fprintf(a.Out, "  %9s  %s\n", human(it.Bytes), a.tilde(it.Path))
		n++
	}
	if len(res.Skips) > 0 {
		fmt.Fprintf(a.Out, "\nNot touched (%d):\n", len(res.Skips))
		for i, s := range res.Skips {
			if i == 10 {
				fmt.Fprintf(a.Out, "  ... and %d more (sweep scan --json)\n", len(res.Skips)-10)
				break
			}
			fmt.Fprintf(a.Out, "  %s  %s: %s\n", s.Rule, a.tilde(s.Path), s.Reason)
		}
	}
	if _, ok := a.mole(); ok {
		fmt.Fprintln(a.Out, "\nMole is installed: 'sweep clean' also runs mo clean (and mo purge at deep level).")
	}
	return nil
}

// --- check -------------------------------------------------------------------

func (a *App) cmdCheck(ctx context.Context, args []string) error {
	fs := a.flags("check")
	dry := fs.Bool("dry-run", false, "evaluate and print, change nothing, notify nobody")
	noWait := fs.Bool("no-wait", false, "do not wait for the notification's \"Clean now\" button")
	if err := a.parse(fs, args); err != nil {
		return err
	}
	if a.Root && !*dry {
		return errRoot
	}
	us, err := a.usages()
	if err != nil {
		return err
	}
	worst, ls := a.levels(us)
	store := a.state()
	now := a.Now()
	// Decide and record under the state lock so an overlapping run (or a
	// waybar estimate refresh) sees the cooldown and cannot overwrite it.
	var d state.Decision
	if *dry {
		d = decide(store.Load(), worst, a.Cfg.AutoLevelOnAct, a.Cfg.Cooldown, now)
	} else if err := store.Update(func(st *state.State) bool {
		d = decide(*st, worst, a.Cfg.AutoLevelOnAct, a.Cfg.Cooldown, now)
		*st = applyDecision(*st, d, now)
		return true
	}); err != nil {
		fmt.Fprintln(a.Err, "sweep: warning: state:", err)
		d = decide(store.Load(), worst, a.Cfg.AutoLevelOnAct, a.Cfg.Cooldown, now)
	}
	for i, u := range us {
		fmt.Fprintf(a.Out, "%s: %s free of %s -> %s\n", u.Mount, human(u.Free), human(u.Total), ls[i])
	}
	fmt.Fprintf(a.Out, "Level: %s (%s)\n", worst, d.Reason)

	if *dry {
		switch {
		case d.AutoClean:
			fmt.Fprintf(a.Out, "Would run: sweep clean --level %s --yes, then notify the result.\n", a.Cfg.AutoLevelOnAct)
			_, err := a.clean(ctx, cleanOpts{level: rules.Level(a.Cfg.AutoLevelOnAct), dryRun: true, source: "check"})
			return err
		case d.Notify && a.Cfg.Notify:
			fmt.Fprintln(a.Out, "Would notify (with a \"Clean now\" button).")
		case d.Notify:
			fmt.Fprintln(a.Out, "Would notify, but notify = false in the config.")
		default:
			fmt.Fprintln(a.Out, "Would do nothing.")
		}
		fmt.Fprintln(a.Out, "Dry run: no state written, no notification sent.")
		return nil
	}

	m := us[0]
	for i := range us {
		if ls[i] == worst {
			m = us[i]
			break
		}
	}
	switch {
	case d.AutoClean:
		lv := rules.Level(a.Cfg.AutoLevelOnAct)
		fmt.Fprintf(a.Out, "Free space below act_free: running %s clean.\n", lv)
		r, err := a.clean(ctx, cleanOpts{level: lv, yes: true, source: "check"})
		var af actionsFailed
		if err != nil && !errors.As(err, &af) {
			a.history().Append(history.Entry{Time: now, Command: "check", Level: string(lv), DiskLevel: string(worst), Errors: []string{err.Error()}})
			return err
		}
		if a.Cfg.Notify {
			body := fmt.Sprintf("%s had %s free (below %s). Removed ~%s; %s free now.", m.Mount, human(m.Free), a.Cfg.ActFree, human(r.estimated), human(r.freeNow))
			if r.failed > 0 {
				body += fmt.Sprintf(" %d action(s) failed.", r.failed)
			}
			if _, err := a.Notifier.Send(ctx, notify.Message{Summary: "sweep: disk almost full - cleaned", Body: body, Urgency: notify.Critical}); err != nil {
				fmt.Fprintln(a.Err, "sweep: notification:", err)
			}
		}
		return err
	case d.Notify:
		if !a.Cfg.Notify {
			a.history().Append(history.Entry{Time: now, Command: "check", DiskLevel: string(worst), Note: "would notify (notify = false): " + d.Reason})
			return nil
		}
		urg := notify.Normal
		summary := "sweep: disk space low"
		if worst == disk.Critical {
			urg, summary = notify.Critical, "sweep: disk almost full"
		}
		body := fmt.Sprintf("%s: %s free of %s (warn below %s).", m.Mount, human(m.Free), human(m.Total), a.Cfg.WarnFree)
		if est := a.reclaimable(ctx); est > 0 {
			body += fmt.Sprintf(" About %s is reclaimable.", human(est))
		}
		msg := notify.Message{Summary: summary, Body: body, Urgency: urg,
			Actions: [][2]string{{"clean", "Clean now"}}, Wait: a.NotifyWait}
		if *noWait {
			msg.Wait = 0
		}
		if a.StdoutTTY && msg.Wait > 0 {
			fmt.Fprintf(a.Out, "Notification sent; waiting up to %s for \"Clean now\" (Ctrl-C to stop).\n", msg.Wait)
		}
		action, err := a.Notifier.Send(ctx, msg)
		if err != nil {
			fmt.Fprintln(a.Err, "sweep: notification:", err)
			// Not shown (no notification daemon yet at boot, D-Bus error):
			// clear the cooldown so the next check tries again.
			_ = store.Update(func(st *state.State) bool {
				if t, ok := st.Notified[worst]; ok && t.Equal(now) {
					delete(st.Notified, worst)
					return true
				}
				return false
			})
			a.history().Append(history.Entry{Time: now, Command: "check", DiskLevel: string(worst), Note: "notification failed: " + err.Error()})
			return nil
		}
		a.history().Append(history.Entry{Time: now, Command: "check", DiskLevel: string(worst), Note: "notified: " + d.Reason})
		if action == "clean" {
			return a.spawnClean(ctx)
		}
	}
	return nil
}

// spawnClean starts `sweep clean --level safe --yes --notify` detached, as
// a transient systemd user unit when possible so it outlives the checker.
func (a *App) spawnClean(ctx context.Context) error {
	args := []string{"clean", "--level", "safe", "--yes", "--notify"}
	if _, err := a.Runner.LookPath("systemd-run"); err == nil {
		unit := fmt.Sprintf("sweep-clean-now-%d", a.Now().Unix())
		sr := append([]string{"--user", "--collect", "--unit=" + unit, "-p", "Nice=19", "-p", "IOSchedulingClass=idle", a.Exe}, args...)
		res, err := a.Runner.Run(ctx, run.Cmd{Name: "systemd-run", Args: sr, Timeout: 30 * time.Second})
		if err == nil {
			fmt.Fprintf(a.Out, "Started %s.\n", unit)
			return nil
		}
		fmt.Fprintln(a.Err, "sweep: systemd-run failed:", err, run.Tail(res.Output, 200))
	}
	cmd := exec.Command(a.Exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "Started sweep clean (pid %d).\n", cmd.Process.Pid)
	return cmd.Process.Release()
}
