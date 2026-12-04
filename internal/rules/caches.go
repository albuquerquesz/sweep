// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package rules

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/albuquerquesz/sweep/internal/config"
	"github.com/albuquerquesz/sweep/internal/disk"
	"github.com/albuquerquesz/sweep/internal/run"
	"github.com/albuquerquesz/sweep/internal/safety"
)

const cmdTimeout = 10 * time.Minute

// children lists the direct entries of root (nil when root is missing).
func children(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, filepath.Join(root, e.Name()))
	}
	return out
}

// childItems measures every child of root and returns one item per child,
// keeping only children for which keep returns true (nil keeps all).
func childItems(ctx context.Context, root, label string, keep func(disk.TreeStat) bool) []Item {
	kids := children(root)
	if len(kids) == 0 {
		return nil
	}
	stats := disk.MeasureAll(ctx, kids)
	var items []Item
	for _, st := range stats {
		if st.Err != nil && st.Bytes == 0 {
			continue
		}
		if keep != nil && !keep(st) {
			continue
		}
		items = append(items, Item{
			Label: label,
			Path:  st.Path,
			Bytes: st.Bytes,
			Allow: safety.Allow{Roots: []string{root}},
		})
	}
	return items
}

func sum(items []Item) int64 {
	var t int64
	for _, it := range items {
		t += it.Bytes
	}
	return t
}

// commandItem wraps a tool command whose size is the sum of the fallback
// path items (the paths it would otherwise remove).
func commandItem(e *Env, label, display string, c run.Cmd, fallback []Item) Item {
	c.Dir = e.Paths.Home
	if c.Timeout == 0 {
		c.Timeout = cmdTimeout
	}
	return Item{
		Label:    label,
		Path:     display,
		Bytes:    sum(fallback),
		Command:  &Command{Cmd: c},
		CmdLine:  c.String(),
		Fallback: fallback,
	}
}

func tilde(e *Env, p string) string {
	if p == e.Paths.Home {
		return "~"
	}
	if strings.HasPrefix(p, e.Paths.Home+"/") {
		return "~/" + p[len(e.Paths.Home)+1:]
	}
	return p
}

// --- bun -------------------------------------------------------------------

func scanBun(ctx context.Context, e *Env) ([]Item, []Skip) {
	root := e.home(".bun/install/cache")
	label := "bun cache (" + tilde(e, root) + ")"
	items := childItems(ctx, root, label, nil)
	if len(items) == 0 {
		return nil, nil
	}
	if e.has("bun") {
		return []Item{commandItem(e, label, root, run.Cmd{Name: "bun", Args: []string{"pm", "cache", "rm", "-g"}}, items)}, nil
	}
	return items, nil
}

// --- npm -------------------------------------------------------------------

func scanNpm(ctx context.Context, e *Env) ([]Item, []Skip) {
	root := e.home(".npm/_cacache")
	label := "npm cache (" + tilde(e, root) + ")"
	items := childItems(ctx, root, label, nil)
	if len(items) == 0 {
		return nil, nil
	}
	if e.has("npm") {
		return []Item{commandItem(e, label, root, run.Cmd{Name: "npm", Args: []string{"cache", "clean", "--force"}}, items)}, nil
	}
	return items, nil
}

// --- yarn ------------------------------------------------------------------

func scanYarn(ctx context.Context, e *Env) ([]Item, []Skip) {
	var out []Item
	// Yarn v1 global cache. Mole covers it; skip when 'mo clean' runs.
	if !e.MoleClean {
		root := e.cache("yarn")
		label := "yarn v1 cache (" + tilde(e, root) + ")"
		if items := childItems(ctx, root, label, nil); len(items) > 0 {
			if e.has("yarn") {
				out = append(out, commandItem(e, label, root, run.Cmd{Name: "yarn", Args: []string{"cache", "clean"}}, items))
			} else {
				out = append(out, items...)
			}
		}
	}
	// Yarn Berry global cache: plain zip archives, safe to remove.
	root := e.home(".yarn/berry/cache")
	out = append(out, childItems(ctx, root, "yarn berry cache ("+tilde(e, root)+")", nil)...)
	return out, nil
}

// --- uv --------------------------------------------------------------------

func scanUv(ctx context.Context, e *Env) ([]Item, []Skip) {
	root := e.cache("uv")
	if !isDir(root) {
		return nil, nil
	}
	if !e.has("uv") {
		return nil, []Skip{{Path: root, Reason: "uv not installed; its cache is only pruned with 'uv cache prune'"}}
	}
	st := disk.Measure(ctx, root)
	return []Item{{
		Label:   "uv cache prune (" + tilde(e, root) + ")",
		Path:    root,
		Bytes:   st.Bytes,
		Approx:  true,
		Note:    "upper bound; prune removes unused entries only",
		Command: &Command{Cmd: run.Cmd{Name: "uv", Args: []string{"cache", "prune"}, Dir: e.Paths.Home, Timeout: cmdTimeout}},
		CmdLine: "uv cache prune",
	}}, nil
}

// --- pnpm ------------------------------------------------------------------

func pnpmStore(ctx context.Context, e *Env) string {
	def := e.data("pnpm/store")
	if isDir(def) {
		return def
	}
	if e.Fast || !e.has("pnpm") {
		return ""
	}
	res, err := e.Runner.Run(ctx, run.Cmd{Name: "pnpm", Args: []string{"store", "path"}, Dir: e.Paths.Home, Timeout: 15 * time.Second})
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(res.Output)
	if i := strings.LastIndex(p, "\n"); i >= 0 {
		p = strings.TrimSpace(p[i+1:])
	}
	if !filepath.IsAbs(p) || !isDir(p) {
		return ""
	}
	// pnpm store path points at .../store/v10; the root we allow is the store.
	if strings.HasPrefix(filepath.Base(p), "v") && isDir(p) {
		return filepath.Dir(p)
	}
	return p
}

// emptyIndexFiles finds zero-byte index JSON files: they make 'pnpm store
// prune' abort with a JSON parse error.
func emptyIndexFiles(store string) []string {
	var out []string
	for _, v := range children(store) {
		idx := filepath.Join(v, "index")
		_ = filepath.WalkDir(idx, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() && fi.Size() == 0 {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

func scanPnpm(ctx context.Context, e *Env) ([]Item, []Skip) {
	store := pnpmStore(ctx, e)
	if store == "" {
		return nil, nil
	}
	if !e.has("pnpm") {
		return nil, []Skip{{Path: store, Reason: "pnpm not installed; the store is only pruned with 'pnpm store prune'"}}
	}
	var pre []Item
	for _, f := range emptyIndexFiles(store) {
		pre = append(pre, Item{Label: "pnpm empty index file", Path: f, Allow: safety.Allow{Roots: []string{store}}})
	}
	var size int64
	if !e.Fast {
		size = disk.Measure(ctx, store).Bytes
	}
	it := Item{
		Label:   "pnpm store prune (" + tilde(e, store) + ")",
		Path:    store,
		Bytes:   0,
		Approx:  true,
		Note:    "store is " + humanSize(size) + "; prune frees only packages no project references",
		Command: &Command{Cmd: run.Cmd{Name: "pnpm", Args: []string{"store", "prune"}, Dir: e.Paths.Home, Timeout: cmdTimeout}, RetryIf: "JSON"},
		CmdLine: "pnpm store prune",
		Pre:     pre,
	}
	if len(pre) > 0 {
		it.Note += "; " + itoa(len(pre)) + " empty index file(s) removed first"
	}
	return []Item{it}, nil
}

// --- age-based dev caches ---------------------------------------------------

type agedCache struct {
	label     string
	root      string
	keepNewer bool // keep the newest entry per name prefix (browser revisions)
}

func scanAgedCaches(ctx context.Context, e *Env) ([]Item, []Skip) {
	cutoff := e.Now.Add(-time.Duration(e.Cfg.CacheMaxAgeDays) * 24 * time.Hour)
	caches := []agedCache{
		{label: "Playwright browsers", root: e.cache("ms-playwright"), keepNewer: true},
		{label: "Puppeteer browsers", root: e.cache("puppeteer")},
		{label: "Electron downloads", root: e.cache("electron")},
		{label: "electron-builder cache", root: e.cache("electron-builder")},
		{label: "Gradle caches", root: e.home(".gradle/caches")},
		{label: "Gradle wrapper dists", root: e.home(".gradle/wrapper/dists"), keepNewer: false},
	}
	var out []Item
	var skips []Skip
	for _, c := range caches {
		if !isDir(c.root) {
			continue
		}
		if strings.HasPrefix(c.label, "Gradle") && e.Procs != nil && e.Procs.Running("java", "gradle") {
			skips = append(skips, Skip{Path: c.root, Reason: "a Java/Gradle process is running"})
			continue
		}
		label := c.label + " older than " + itoa(e.Cfg.CacheMaxAgeDays) + "d (" + tilde(e, c.root) + ")"
		items := childItems(ctx, c.root, label, func(st disk.TreeStat) bool { return st.Newest.Before(cutoff) })
		if c.keepNewer {
			items = dropNewestPerFamily(c.root, items)
		}
		out = append(out, items...)
	}
	return out, skips
}

// family maps "chromium-1140" -> "chromium", "chromium_headless_shell-1140" -> "chromium_headless_shell".
func family(name string) string {
	if i := strings.LastIndex(name, "-"); i > 0 {
		return name[:i]
	}
	return name
}

// dropNewestPerFamily keeps the newest revision of each browser even when it
// is old: deleting the only installed browser breaks the next test run.
func dropNewestPerFamily(root string, items []Item) []Item {
	newest := map[string]string{}
	var newestT = map[string]time.Time{}
	for _, p := range children(root) {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			continue
		}
		f := family(filepath.Base(p))
		if t, ok := newestT[f]; !ok || fi.ModTime().After(t) || (fi.ModTime().Equal(t) && p > newest[f]) {
			newestT[f] = fi.ModTime()
			newest[f] = p
		}
	}
	var out []Item
	for _, it := range items {
		if newest[family(filepath.Base(it.Path))] == it.Path {
			continue
		}
		out = append(out, it)
	}
	return out
}

// --- flatpak ---------------------------------------------------------------

func runningFlatpaks(ctx context.Context, e *Env) (map[string]bool, bool) {
	if !e.has("flatpak") {
		return map[string]bool{}, true // no flatpak binary: no app can be running
	}
	if e.Fast {
		return nil, false
	}
	res, err := e.Runner.Run(ctx, run.Cmd{Name: "flatpak", Args: []string{"ps", "--columns=application"}, Timeout: 15 * time.Second})
	if err != nil {
		return nil, false
	}
	m := map[string]bool{}
	for _, l := range strings.Split(res.Output, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			m[l] = true
		}
	}
	return m, true
}

func scanFlatpak(ctx context.Context, e *Env) ([]Item, []Skip) {
	base := e.home(".var/app")
	apps := children(base)
	if len(apps) == 0 {
		return nil, nil
	}
	cutoff := e.Now.Add(-time.Duration(e.Cfg.CacheMaxAgeDays) * 24 * time.Hour)
	running, known := runningFlatpaks(ctx, e)
	var out []Item
	var skips []Skip
	for _, app := range apps {
		cache := filepath.Join(app, "cache")
		if !isDir(cache) {
			continue
		}
		id := filepath.Base(app)
		if !known {
			skips = append(skips, Skip{Path: cache, Reason: "cannot tell whether the app is running"})
			continue
		}
		if running[id] {
			skips = append(skips, Skip{Path: cache, Reason: "app is running"})
			continue
		}
		label := "Flatpak app caches older than " + itoa(e.Cfg.CacheMaxAgeDays) + "d (~/.var/app/*/cache)"
		out = append(out, childItems(ctx, cache, label, func(st disk.TreeStat) bool { return st.Newest.Before(cutoff) })...)
	}
	return out, skips
}

// --- yay / paru --------------------------------------------------------------

func scanAUR(ctx context.Context, e *Env) ([]Item, []Skip) {
	roots := []string{e.cache("yay"), e.cache("paru/clone")}
	var present []string
	for _, r := range roots {
		if isDir(r) {
			present = append(present, r)
		}
	}
	if len(present) == 0 {
		return nil, nil
	}
	if e.Procs != nil && e.Procs.Running("yay", "paru", "makepkg", "pacman") {
		return nil, []Skip{{Path: present[0], Reason: "yay/paru/makepkg/pacman is running"}}
	}
	var out []Item
	for _, r := range present {
		// Build dirs contain read-only files (Go module caches, git packs);
		// the remover adds u+rwx to directories before unlinking.
		out = append(out, childItems(ctx, r, "AUR build cache ("+tilde(e, r)+")", nil)...)
	}
	return out, nil
}

// --- trash -----------------------------------------------------------------

func scanTrash(ctx context.Context, e *Env) ([]Item, []Skip) {
	trash := e.data("Trash")
	files := filepath.Join(trash, "files")
	info := filepath.Join(trash, "info")
	entries, err := os.ReadDir(info)
	if err != nil {
		return nil, nil
	}
	cutoff := e.Now.Add(-time.Duration(e.Cfg.TrashMaxAgeDays) * 24 * time.Hour)
	var paths []string
	var infos []string
	for _, ent := range entries {
		n := ent.Name()
		if !strings.HasSuffix(n, ".trashinfo") {
			continue
		}
		ip := filepath.Join(info, n)
		when, ok := trashDate(ip)
		if !ok || !when.Before(cutoff) {
			continue
		}
		fp := filepath.Join(files, strings.TrimSuffix(n, ".trashinfo"))
		if _, err := os.Lstat(fp); err != nil {
			continue
		}
		paths = append(paths, fp)
		infos = append(infos, ip)
	}
	stats := disk.MeasureAll(ctx, paths)
	label := "Trash older than " + itoa(e.Cfg.TrashMaxAgeDays) + "d"
	var out []Item
	for i, st := range stats {
		out = append(out, Item{
			Label:      label,
			Path:       paths[i],
			AlsoRemove: []string{infos[i]},
			Bytes:      st.Bytes,
			Allow:      safety.Allow{Roots: []string{files, info}},
		})
	}
	return out, nil
}

func trashDate(p string) (time.Time, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return time.Time{}, false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "DeletionDate="); ok {
			t, err := time.ParseInLocation("2006-01-02T15:04:05", strings.TrimSpace(v), time.Local)
			if err != nil {
				return time.Time{}, false
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// --- helpers ---------------------------------------------------------------

func itoa(n int) string { return strconv.Itoa(n) }

func humanSize(n int64) string { return config.FormatBytes(n) }
