// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package safety

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	home, cache, outside, project string
	r                             *Remover
}

func mk(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func write(t *testing.T, p string) string {
	t.Helper()
	mk(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func setup(t *testing.T) fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{
		home:    mk(t, filepath.Join(base, "home")),
		outside: mk(t, filepath.Join(base, "outside")),
	}
	f.cache = mk(t, filepath.Join(f.home, ".cache/tool"))
	f.project = mk(t, filepath.Join(f.home, "www"))
	write(t, filepath.Join(f.outside, "precious"))
	pol := DefaultPolicy(f.home, nil, []string{f.project}, []string{filepath.Join(f.home, ".cache/tool/keep")})
	f.r = &Remover{FS: OSFS{}, Policy: pol}
	return f
}

func TestCheckRefusals(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.cache, "ok/file"))
	write(t, filepath.Join(f.cache, "keep/x"))
	write(t, filepath.Join(f.home, "doc.txt"))
	mk(t, filepath.Join(f.project, "app/.turbo"))
	mk(t, filepath.Join(f.home, ".ssh"))
	// A symlinked directory inside the cache pointing outside $HOME.
	os.Symlink(f.outside, filepath.Join(f.cache, "escape"))

	allow := Allow{Roots: []string{f.cache}}
	tests := []struct {
		name   string
		path   string
		allow  Allow
		reason string // "" = allowed
	}{
		{"child of root allowed", filepath.Join(f.cache, "ok"), allow, ""},
		{"relative path", "cache/ok", allow, "absolute"},
		{"empty", "", allow, "absolute"},
		{"unclean path", f.cache + "/ok/../ok", allow, "not clean"},
		{"slash", "/", allow, "is /"},
		{"home itself", f.home, Allow{Roots: []string{f.home}}, "$HOME"},
		{"rule root itself", filepath.Join(f.cache, "ok"), Allow{Roots: []string{filepath.Join(f.cache, "ok")}}, "rule root itself"},
		{"outside allowed root", filepath.Join(f.home, "doc.txt"), allow, "not under an allowed root"},
		{"outside home", filepath.Join(f.outside, "precious"), Allow{Roots: []string{f.outside}}, "outside $HOME"},
		{"root outside home", filepath.Join(f.home, "doc.txt"), Allow{Roots: []string{"/"}}, "not strictly inside $HOME"},
		{"root equal home", filepath.Join(f.home, "doc.txt"), Allow{Roots: []string{f.home}}, "not strictly inside $HOME"},
		{"project root itself", f.project, Allow{Roots: []string{filepath.Join(f.home)}}, "project root"},
		{"protected path", filepath.Join(f.cache, "keep"), allow, "protected"},
		{"inside protected path", filepath.Join(f.cache, "keep/x"), Allow{Roots: []string{filepath.Join(f.cache, "keep")}}, "protected"},
		{"ancestor of protected", filepath.Join(f.home, ".cache/tool"), Allow{Roots: []string{filepath.Join(f.home, ".cache")}}, "protected"},
		{"builtin secret", filepath.Join(f.home, ".ssh"), Allow{Roots: []string{f.home + "/.x"}}, "protected"},
		{"xdg base", filepath.Join(f.home, ".cache"), Allow{Roots: []string{filepath.Join(f.home, ".x")}}, "base directory"},
		{"name mismatch", filepath.Join(f.cache, "ok"), Allow{Roots: []string{f.cache}, Name: "node_modules"}, "name is not"},
		{"turbo name ok", filepath.Join(f.project, "app/.turbo"), Allow{Roots: []string{f.project}, Name: ".turbo"}, ""},
		{"through symlinked parent", filepath.Join(f.cache, "escape/precious"), allow, "outside $HOME"},
	}
	for _, tt := range tests {
		_, err := f.r.Check(tt.path, tt.allow)
		if tt.reason == "" {
			if err != nil {
				t.Errorf("%s: unexpected refusal: %v", tt.name, err)
			}
			continue
		}
		if err == nil || !IsRefused(err) || !strings.Contains(err.Error(), tt.reason) {
			t.Errorf("%s: err = %v, want refusal containing %q", tt.name, err, tt.reason)
		}
	}
	if _, err := f.r.Check(filepath.Join(f.cache, "missing"), allow); !errors.Is(err, ErrGone) {
		t.Errorf("missing path: err = %v, want ErrGone", err)
	}
}

func TestRemoveSymlinkRemovesLinkOnly(t *testing.T) {
	f := setup(t)
	link := filepath.Join(f.cache, "link")
	if err := os.Symlink(f.outside, link); err != nil {
		t.Fatal(err)
	}
	// A directory containing a symlink to outside data.
	d := mk(t, filepath.Join(f.cache, "dir"))
	os.Symlink(filepath.Join(f.outside, "precious"), filepath.Join(d, "inner"))
	write(t, filepath.Join(d, "own"))

	for _, p := range []string{link, d} {
		if _, err := f.r.Remove(p, Allow{Roots: []string{f.cache}}); err != nil {
			t.Fatalf("Remove(%s): %v", p, err)
		}
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still exists", p)
		}
	}
	if _, err := os.Stat(filepath.Join(f.outside, "precious")); err != nil {
		t.Fatalf("symlink target was deleted: %v", err)
	}
}

func TestRemoveReadOnlyTree(t *testing.T) {
	f := setup(t)
	d := mk(t, filepath.Join(f.cache, "yay/pkg/src/sub"))
	write(t, filepath.Join(d, "file"))
	os.Chmod(filepath.Join(f.cache, "yay/pkg/src/sub"), 0o500)
	os.Chmod(filepath.Join(f.cache, "yay/pkg/src"), 0o500)
	n, err := f.r.Remove(filepath.Join(f.cache, "yay"), Allow{Roots: []string{f.cache}})
	if err != nil {
		t.Fatalf("Remove read-only tree: %v", err)
	}
	if n <= 0 {
		t.Errorf("freed = %d, want > 0", n)
	}
	if _, err := os.Lstat(filepath.Join(f.cache, "yay")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("tree still exists")
	}
}

func TestRemoveRefusedLeavesData(t *testing.T) {
	f := setup(t)
	p := write(t, filepath.Join(f.home, "doc.txt"))
	if _, err := f.r.Remove(p, Allow{Roots: []string{f.cache}}); !IsRefused(err) {
		t.Fatalf("err = %v, want refusal", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("refused file was removed")
	}
	// Gone paths are not an error.
	if n, err := f.r.Remove(filepath.Join(f.cache, "nope"), Allow{Roots: []string{f.cache}}); err != nil || n != 0 {
		t.Errorf("Remove(missing) = %d, %v", n, err)
	}
}

// failFS fails every mutation; reads go to the real filesystem.
type failFS struct{ OSFS }

func (f failFS) OpenDir(p string) (Dir, error) {
	d, err := f.OSFS.OpenDir(p)
	if err != nil {
		return nil, err
	}
	return failDir{d}, nil
}

type failDir struct{ Dir }

func (d failDir) OpenDir(n string) (Dir, error) {
	s, err := d.Dir.OpenDir(n)
	if err != nil {
		return nil, err
	}
	return failDir{s}, nil
}
func (failDir) Unlink(string, bool) error { return errors.New("mutation attempted") }
func (failDir) ChmodDir(string, fs.FileMode, fs.FileInfo) error {
	return errors.New("mutation attempted")
}

func TestCheckNeverMutates(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.cache, "x/y"))
	r := &Remover{FS: failFS{}, Policy: f.r.Policy}
	if _, err := r.Check(filepath.Join(f.cache, "x"), Allow{Roots: []string{f.cache}}); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if _, err := r.Remove(filepath.Join(f.cache, "x"), Allow{Roots: []string{f.cache}}); err == nil {
		t.Fatal("failFS should make Remove fail (sanity check of the fake)")
	}
}

// A rule root that is itself a symlink (~/.cache/yay -> ~/Documents) must
// not let the rule delete the link's target.
func TestSymlinkedRuleRootRefused(t *testing.T) {
	f := setup(t)
	docs := mk(t, filepath.Join(f.home, "Documents"))
	thesis := write(t, filepath.Join(docs, "thesis.tex"))
	yay := filepath.Join(f.home, ".cache/yay")
	if err := os.Symlink(docs, yay); err != nil {
		t.Fatal(err)
	}
	_, err := f.r.Remove(filepath.Join(yay, "thesis.tex"), Allow{Roots: []string{yay}})
	if !IsRefused(err) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want symlink refusal", err)
	}
	if _, err := os.Stat(thesis); err != nil {
		t.Fatal("symlink target was deleted")
	}

	// A symlink further up (~/.var/app/X -> ~/Documents, root .../X/cache).
	mk(t, filepath.Join(docs, "cache"))
	write(t, filepath.Join(docs, "cache/notes.txt"))
	mk(t, filepath.Join(f.home, ".var/app"))
	app := filepath.Join(f.home, ".var/app/org.X")
	if err := os.Symlink(docs, app); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(app, "cache")
	if _, err := f.r.Remove(filepath.Join(root, "notes.txt"), Allow{Roots: []string{root}}); !IsRefused(err) {
		t.Fatalf("intermediate symlink: err = %v, want refusal", err)
	}
	if _, err := os.Stat(filepath.Join(docs, "cache/notes.txt")); err != nil {
		t.Fatal("file behind an intermediate symlink was deleted")
	}
}

// A relocated XDG base (~/.cache as a symlink inside $HOME) is the user's
// choice and keeps working.
func TestSymlinkedBaseAllowed(t *testing.T) {
	f := setup(t)
	real := mk(t, filepath.Join(f.home, "cache-real/tool"))
	os.RemoveAll(filepath.Join(f.home, ".cache"))
	if err := os.Symlink(filepath.Dir(real), filepath.Join(f.home, ".cache")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(real, "blob/x"))
	root := filepath.Join(f.home, ".cache/tool")
	if _, err := f.r.Remove(filepath.Join(root, "blob"), Allow{Roots: []string{root}}); err != nil {
		t.Fatalf("Remove under a symlinked base: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(real, "blob")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("blob not removed")
	}
}

// swapFS replaces the directory swap with a symlink to target right after
// the walk has stat'ed it, simulating a concurrent writer.
type swapFS struct {
	OSFS
	swap, target string
	mounts       []string
	mntIDs       map[string]uint64
}

func (s *swapFS) OpenDir(p string) (Dir, error) {
	d, err := s.OSFS.OpenDir(p)
	if err != nil {
		return nil, err
	}
	return &swapDir{Dir: d, fs: s, path: p}, nil
}

func (s *swapFS) MountPoints() ([]string, error) {
	if s.mounts != nil {
		return s.mounts, nil
	}
	return s.OSFS.MountPoints()
}

type swapDir struct {
	Dir
	fs   *swapFS
	path string
}

func (d *swapDir) Lstat(n string) (fs.FileInfo, error) {
	fi, err := d.Dir.Lstat(n)
	p := filepath.Join(d.path, n)
	if err == nil && p == d.fs.swap {
		os.RemoveAll(p)
		os.Symlink(d.fs.target, p)
		d.fs.swap = ""
	}
	return fi, err
}

func (d *swapDir) OpenDir(n string) (Dir, error) {
	s, err := d.Dir.OpenDir(n)
	if err != nil {
		return nil, err
	}
	return &swapDir{Dir: s, fs: d.fs, path: filepath.Join(d.path, n)}, nil
}

func (d *swapDir) MountID() (uint64, bool) {
	if id, ok := d.fs.mntIDs[d.path]; ok {
		return id, true
	}
	return d.Dir.MountID()
}

func TestRemoveRaceSwappedForSymlink(t *testing.T) {
	f := setup(t)
	docs := mk(t, filepath.Join(f.home, "Documents"))
	thesis := write(t, filepath.Join(docs, "thesis.tex"))
	src := mk(t, filepath.Join(f.cache, "pkg/src"))
	write(t, filepath.Join(src, "a.c"))
	sfs := &swapFS{swap: src, target: docs}
	r := &Remover{FS: sfs, Policy: f.r.Policy}
	if _, err := r.Remove(filepath.Join(f.cache, "pkg"), Allow{Roots: []string{f.cache}}); err == nil {
		t.Fatal("Remove succeeded although a directory was swapped for a symlink")
	}
	if sfs.swap != "" {
		t.Fatal("the swap hook never ran")
	}
	if _, err := os.Stat(thesis); err != nil {
		t.Fatal("followed a swapped-in symlink and deleted its target")
	}
}

func TestRemoveRefusesTreeWithMountPoint(t *testing.T) {
	f := setup(t)
	bind := mk(t, filepath.Join(f.cache, "pkg/src"))
	keep := write(t, filepath.Join(bind, "thesis.tex"))
	r := &Remover{FS: &swapFS{mounts: []string{"/", f.home, bind}}, Policy: f.r.Policy}
	_, err := r.Remove(filepath.Join(f.cache, "pkg"), Allow{Roots: []string{f.cache}})
	if !IsRefused(err) || !strings.Contains(err.Error(), "mount point") {
		t.Fatalf("err = %v, want mount point refusal", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("data under a bind mount was deleted")
	}

	// A mount that appears mid-walk shows up as a different mount ID.
	sub := mk(t, filepath.Join(f.cache, "pkg2/sub"))
	keep2 := write(t, filepath.Join(sub, "x"))
	r = &Remover{FS: &swapFS{mounts: []string{"/"}, mntIDs: map[string]uint64{f.cache: 1, filepath.Join(f.cache, "pkg2"): 1, sub: 2}}, Policy: f.r.Policy}
	if _, err := r.Remove(filepath.Join(f.cache, "pkg2"), Allow{Roots: []string{f.cache}}); !IsRefused(err) {
		t.Fatalf("mount ID change: err = %v, want refusal", err)
	}
	if _, err := os.Stat(keep2); err != nil {
		t.Fatal("data on another mount was deleted")
	}
}

// Steam's flatpak links ~/.var/app/<id>/cache -> .cache: a link that stays
// inside its own app directory is allowed. A sibling link that leaves it
// (or one whose parent is a shared base) is not.
func TestSymlinkedRootInsideOwnParentAllowed(t *testing.T) {
	f := setup(t)
	app := mk(t, filepath.Join(f.home, ".var/app/com.valvesoftware.Steam"))
	write(t, filepath.Join(app, ".cache/fontconfig/x"))
	if err := os.Symlink(".cache", filepath.Join(app, "cache")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(app, "cache")
	if _, err := f.r.Remove(filepath.Join(root, "fontconfig"), Allow{Roots: []string{root}}); err != nil {
		t.Fatalf("Steam-style cache link refused: %v", err)
	}
	docs := mk(t, filepath.Join(f.home, "Documents"))
	keep := write(t, filepath.Join(docs, "a"))
	other := mk(t, filepath.Join(f.home, ".var/app/org.Y"))
	os.Symlink(docs, filepath.Join(other, "cache"))
	root = filepath.Join(other, "cache")
	if _, err := f.r.Remove(filepath.Join(root, "a"), Allow{Roots: []string{root}}); !IsRefused(err) {
		t.Fatalf("link leaving its app dir: err = %v, want refusal", err)
	}
	// Parent is the shared ~/.cache base: refused even if it stays inside.
	mk(t, filepath.Join(f.home, ".cache/real"))
	write(t, filepath.Join(f.home, ".cache/real/b"))
	os.Symlink("real", filepath.Join(f.home, ".cache/linked"))
	root = filepath.Join(f.home, ".cache/linked")
	if _, err := f.r.Remove(filepath.Join(root, "b"), Allow{Roots: []string{root}}); !IsRefused(err) {
		t.Fatalf("link under a shared base: err = %v, want refusal", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("deleted through a symlink")
	}
}
