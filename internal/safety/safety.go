// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

// Package safety is the single choke point for every path sweep deletes
// itself. (Delegated commands such as mo, docker or pnpm decide on their own
// what they remove; see the README's "Delegated commands".)
//
// Invariants enforced by Remover.Check before anything is removed:
//
//   - the path is absolute and its parent resolves (symlinks evaluated);
//   - the resolved path lies strictly inside one of the rule's allowed roots,
//     and is never the root itself (only children of a root are removed);
//   - every allowed root lies strictly inside $HOME;
//   - the path is not /, not $HOME, not an XDG base directory, not a project
//     root, not an ancestor of a project root, and not equal to, inside, or an
//     ancestor of any protected path (config.protect plus built-in secrets);
//   - when the rule requires a basename (".turbo", "node_modules") it matches;
//   - the path is owned by the current user and on the same filesystem as its
//     root (mount points are refused);
//   - no component of the rule root below $HOME is a symlink (except the XDG
//     bases and project roots themselves), so a planted link such as
//     ~/.cache/yay -> ~/Documents never turns a cache rule loose elsewhere.
//
// Removal never follows symlinks and is done relative to open directory
// file descriptors (openat with O_NOFOLLOW, unlinkat), so a directory that is
// swapped for a symlink mid-walk is refused instead of followed. A directory
// tree that contains a mount point (including same-device bind mounts, seen
// in /proc/self/mountinfo) is refused before anything is removed, and every
// directory's mount ID and device are compared again during the walk.
package safety

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/albuquerquesz/sweep/internal/mountinfo"
	"golang.org/x/sys/unix"
)

// FS is the filesystem surface the Remover needs. OSFS is the real one.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	EvalSymlinks(path string) (string, error)
	// OpenDir opens a directory without following a symlink in the last
	// path component.
	OpenDir(path string) (Dir, error)
	// MountPoints lists the mount points visible to this process.
	MountPoints() ([]string, error)
}

// Dir is an open directory. Every name is a single path component resolved
// relative to the directory's file descriptor, never through a path string.
type Dir interface {
	// Stat describes the open directory itself (fstat).
	Stat() (fs.FileInfo, error)
	// MountID returns the directory's mount ID when the kernel reports it.
	MountID() (uint64, bool)
	Names() ([]string, error)
	// Lstat stats an entry without following symlinks.
	Lstat(name string) (fs.FileInfo, error)
	// OpenDir opens a subdirectory without following symlinks.
	OpenDir(name string) (Dir, error)
	// Unlink removes an entry (rmdir when dir is true) without following symlinks.
	Unlink(name string, dir bool) error
	// ChmodDir changes the mode of the subdirectory name, but only if it is
	// still the same inode as want.
	ChmodDir(name string, mode fs.FileMode, want fs.FileInfo) error
	Close() error
}

// The unsafe conversion in osDir.Lstat relies on identical layouts.
var _ [unsafe.Sizeof(unix.Stat_t{}) - unsafe.Sizeof(syscall.Stat_t{})]struct{}
var _ [unsafe.Sizeof(syscall.Stat_t{}) - unsafe.Sizeof(unix.Stat_t{})]struct{}

// OSFS implements FS with the os package and *at syscalls.
type OSFS struct{}

func (OSFS) Lstat(n string) (fs.FileInfo, error)   { return os.Lstat(n) }
func (OSFS) EvalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }

// OpenDir implements FS.
func (OSFS) OpenDir(p string) (Dir, error) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	return &osDir{fd: fd, path: p}, nil
}

// MountPoints implements FS.
func (OSFS) MountPoints() ([]string, error) {
	ms, err := mountinfo.Read()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.MountPoint)
	}
	return out, nil
}

type osDir struct {
	fd   int
	path string
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsRune(n, '/') {
		return fmt.Errorf("invalid entry name %q", n)
	}
	return nil
}

func (d *osDir) perr(op, name string, err error) error {
	return &fs.PathError{Op: op, Path: filepath.Join(d.path, name), Err: err}
}

func (d *osDir) Stat() (fs.FileInfo, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(d.fd, &st); err != nil {
		return nil, d.perr("fstat", "", err)
	}
	return statInfo{name: filepath.Base(d.path), st: st}, nil
}

func (d *osDir) MountID() (uint64, bool) {
	var sx unix.Statx_t
	if err := unix.Statx(d.fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &sx); err != nil {
		return 0, false
	}
	if sx.Mask&unix.STATX_MNT_ID == 0 {
		return 0, false
	}
	return sx.Mnt_id, true
}

func (d *osDir) Names() ([]string, error) {
	nfd, err := unix.Dup(d.fd)
	if err != nil {
		return nil, d.perr("dup", "", err)
	}
	f := os.NewFile(uintptr(nfd), d.path)
	defer f.Close()
	return f.Readdirnames(-1)
}

func (d *osDir) Lstat(name string) (fs.FileInfo, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	var ust unix.Stat_t
	if err := unix.Fstatat(d.fd, name, &ust, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, d.perr("lstat", name, err)
	}
	// x/sys/unix and syscall describe the same kernel struct stat.
	st := *(*syscall.Stat_t)(unsafe.Pointer(&ust))
	return statInfo{name: name, st: st}, nil
}

func (d *osDir) OpenDir(name string) (Dir, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, d.perr("openat", name, err)
	}
	return &osDir{fd: fd, path: filepath.Join(d.path, name)}, nil
}

func (d *osDir) Unlink(name string, dir bool) error {
	if err := validName(name); err != nil {
		return err
	}
	flags := 0
	if dir {
		flags = unix.AT_REMOVEDIR
	}
	if err := unix.Unlinkat(d.fd, name, flags); err != nil {
		return d.perr("unlinkat", name, err)
	}
	return nil
}

func (d *osDir) ChmodDir(name string, mode fs.FileMode, want fs.FileInfo) error {
	if err := validName(name); err != nil {
		return err
	}
	// O_PATH|O_NOFOLLOW|O_DIRECTORY fails on a symlink, needs no read
	// permission, and pins the inode; chmod then goes through the magic
	// /proc/self/fd link, which refers to exactly that inode.
	fd, err := unix.Openat(d.fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return d.perr("openat", name, err)
	}
	defer unix.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return d.perr("fstat", name, err)
	}
	if !SameFile(statInfo{st: st}, want) {
		return &RefusedError{Path: filepath.Join(d.path, name), Reason: "changed while being removed"}
	}
	if err := unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", fd), uint32(mode.Perm())); err != nil {
		return d.perr("chmod", name, err)
	}
	return nil
}

func (d *osDir) Close() error { return unix.Close(d.fd) }

// statInfo is an fs.FileInfo built from a raw stat.
type statInfo struct {
	name string
	st   syscall.Stat_t
}

func (s statInfo) Name() string       { return s.name }
func (s statInfo) Size() int64        { return s.st.Size }
func (s statInfo) ModTime() time.Time { return time.Unix(s.st.Mtim.Sec, s.st.Mtim.Nsec) }
func (s statInfo) IsDir() bool        { return s.Mode().IsDir() }
func (s statInfo) Sys() any           { return &s.st }
func (s statInfo) Mode() fs.FileMode {
	m := fs.FileMode(s.st.Mode & 0o777)
	switch s.st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		m |= fs.ModeDir
	case syscall.S_IFLNK:
		m |= fs.ModeSymlink
	case syscall.S_IFIFO:
		m |= fs.ModeNamedPipe
	case syscall.S_IFSOCK:
		m |= fs.ModeSocket
	case syscall.S_IFCHR:
		m |= fs.ModeDevice | fs.ModeCharDevice
	case syscall.S_IFBLK:
		m |= fs.ModeDevice
	}
	if s.st.Mode&syscall.S_ISUID != 0 {
		m |= fs.ModeSetuid
	}
	if s.st.Mode&syscall.S_ISGID != 0 {
		m |= fs.ModeSetgid
	}
	if s.st.Mode&syscall.S_ISVTX != 0 {
		m |= fs.ModeSticky
	}
	return m
}

// SameFile reports whether a and b carry the same device and inode.
func SameFile(a, b fs.FileInfo) bool {
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

// Allow is a rule's permission: where it may delete, and optionally which
// basename the deleted entry must have.
type Allow struct {
	Roots []string
	Name  string
}

// Policy holds the global refusal lists.
type Policy struct {
	Home         string
	ProjectRoots []string // refused themselves and as ancestors
	Protect      []string // refused: equal, inside, or ancestor
	Bases        []string // XDG bases etc.: refused themselves and as ancestors
	UID          int      // required owner; -1 disables the owner check
}

// DefaultPolicy builds a policy with sweep's built-in protected paths.
func DefaultPolicy(home string, xdgBases, projectRoots, protect []string) Policy {
	h := filepath.Clean(home)
	builtinProtect := []string{
		filepath.Join(h, ".ssh"),
		filepath.Join(h, ".gnupg"),
		filepath.Join(h, ".password-store"),
		filepath.Join(h, ".local/share/keyrings"),
		filepath.Join(h, ".config/sweep"),
		filepath.Join(h, ".local/state/sweep"),
		filepath.Join(h, ".local/bin"),
		filepath.Join(h, ".config/systemd"),
	}
	bases := append([]string{
		filepath.Join(h, ".local"),
		filepath.Join(h, ".local/share"),
		filepath.Join(h, ".local/state"),
		filepath.Join(h, ".cache"),
		filepath.Join(h, ".config"),
		filepath.Join(h, ".var/app"),
		filepath.Join(h, ".local/share/Trash"),
	}, xdgBases...)
	return Policy{
		Home:         h,
		ProjectRoots: projectRoots,
		Protect:      append(builtinProtect, protect...),
		Bases:        bases,
		UID:          os.Getuid(),
	}
}

// Remover performs checked deletions.
type Remover struct {
	FS     FS
	Policy Policy
}

// RefusedError reports a deletion that the safety checks blocked.
type RefusedError struct {
	Path   string
	Reason string
}

func (e *RefusedError) Error() string { return fmt.Sprintf("refused %s: %s", e.Path, e.Reason) }

// ErrGone means the path no longer exists; nothing to do.
var ErrGone = errors.New("path does not exist")

// IsRefused reports whether err is a safety refusal.
func IsRefused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}

var systemPaths = []string{
	"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/proc", "/root",
	"/run", "/sbin", "/sys", "/usr", "/var", "/opt", "/srv", "/nix", "/snap", "/tmp", "/home", "/mnt", "/media",
}

// Within reports whether p is strictly inside dir (both cleaned, absolute).
func Within(p, dir string) bool {
	if dir == "/" {
		return p != "/" && strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, dir+string(filepath.Separator))
}

func (r *Remover) resolve(p string) string {
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	if rp, err := r.FS.EvalSymlinks(p); err == nil {
		return filepath.Clean(rp)
	}
	return filepath.Clean(p)
}

// Check validates path against the allow rule and the policy and returns the
// resolved path that would be removed. It never mutates anything.
func (r *Remover) Check(path string, a Allow) (string, error) {
	refuse := func(why string) (string, error) { return "", &RefusedError{Path: path, Reason: why} }
	if path == "" || !filepath.IsAbs(path) {
		return refuse("not an absolute path")
	}
	clean := filepath.Clean(path)
	if clean != path && clean+"/" != path {
		return refuse("path is not clean")
	}
	if clean == "/" {
		return refuse("is /")
	}
	parent, err := r.FS.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrGone
		}
		return refuse("cannot resolve parent: " + err.Error())
	}
	real := filepath.Join(parent, filepath.Base(clean))
	info, err := r.FS.Lstat(real)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrGone
		}
		return refuse("cannot stat: " + err.Error())
	}

	home := r.resolve(r.Policy.Home)
	if home == "" || home == "/" {
		return refuse("HOME is unset or /")
	}
	if real == "/" || real == home {
		return refuse("is / or $HOME")
	}
	if !Within(real, home) {
		return refuse("outside $HOME")
	}
	for _, sp := range systemPaths {
		if real == sp || home == sp {
			return refuse("system path")
		}
	}
	for _, vfs := range []string{"/proc", "/sys", "/dev", "/run"} {
		if Within(real, vfs) {
			return refuse("virtual filesystem")
		}
	}
	if Within(home, real) {
		return refuse("ancestor of $HOME")
	}
	for _, b := range r.Policy.Bases {
		rb := r.resolve(b)
		if rb != "" && (real == rb || Within(rb, real)) {
			return refuse("is a base directory or its parent: " + b)
		}
	}
	for _, pr := range r.Policy.ProjectRoots {
		rp := r.resolve(pr)
		if rp != "" && (real == rp || Within(rp, real)) {
			return refuse("is a project root or its parent: " + pr)
		}
	}
	for _, pp := range r.Policy.Protect {
		rp := r.resolve(pp)
		if rp == "" {
			continue
		}
		if real == rp || Within(real, rp) || Within(rp, real) {
			return refuse("protected path: " + pp)
		}
	}

	var root string
	for _, ar := range a.Roots {
		rr := r.resolve(ar)
		if rr == "" {
			continue
		}
		if rr == home || !Within(rr, home) {
			return refuse("rule root is not strictly inside $HOME: " + ar)
		}
		if real == rr {
			return refuse("is the rule root itself (only its contents may go)")
		}
		if Within(real, rr) {
			if l := r.symlinkInRoot(ar); l != "" {
				return refuse("rule root passes through a symlink (" + l + "); its target is not a cache sweep owns")
			}
			root = rr
			break
		}
	}
	if root == "" {
		return refuse("not under an allowed root for this rule")
	}
	if a.Name != "" && filepath.Base(real) != a.Name {
		return refuse(fmt.Sprintf("name is not %q", a.Name))
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if r.Policy.UID >= 0 && int(st.Uid) != r.Policy.UID {
			return refuse("not owned by the current user")
		}
		if ri, err := r.FS.Lstat(root); err == nil {
			if rs, ok := ri.Sys().(*syscall.Stat_t); ok && rs.Dev != st.Dev {
				return refuse("on a different filesystem than its root (mount point)")
			}
		}
	}
	return real, nil
}

// symlinkInRoot returns the first component of the lexical rule root,
// strictly below $HOME, that is a symlink. XDG bases and project roots are
// allowed to be symlinks (users relocate them on purpose), and so is a link
// that resolves inside its own (non-shared) parent directory; anything else
// is not, because a link such as ~/.cache/yay -> ~/Documents would otherwise
// make the rule delete whatever it points at.
func (r *Remover) symlinkInRoot(root string) string {
	root = filepath.Clean(root)
	home := filepath.Clean(r.Policy.Home)
	isLink := func(p string) bool {
		fi, err := r.FS.Lstat(p)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 || r.trustedLink(p) {
			return false
		}
		// A link that stays inside its own parent directory is fine when
		// that parent belongs to one tool (Steam's ~/.var/app/<id>/cache ->
		// .cache). Not when the parent is $HOME or a shared base such as
		// ~/.cache: ~/.cache/yay -> ~/.cache/... could reach another tool.
		parent := filepath.Dir(p)
		if parent == home || r.isBase(parent) {
			return true
		}
		rp, rt := r.resolve(parent), r.resolve(p)
		return rp == "" || rt == "" || !Within(rt, rp)
	}
	if !Within(root, home) {
		if isLink(root) {
			return root
		}
		return ""
	}
	cur := home
	for _, c := range strings.Split(root[len(home)+1:], "/") {
		cur = filepath.Join(cur, c)
		if isLink(cur) {
			return cur
		}
	}
	return ""
}

func (r *Remover) isBase(p string) bool {
	for _, b := range r.Policy.Bases {
		if filepath.Clean(b) == p {
			return true
		}
	}
	return false
}

func (r *Remover) trustedLink(p string) bool {
	for _, l := range [][]string{r.Policy.Bases, r.Policy.ProjectRoots} {
		for _, b := range l {
			if filepath.Clean(b) == p {
				return true
			}
		}
	}
	return false
}

// Remove checks path and deletes it without following symlinks. It returns
// the bytes actually released by unlinking (st_blocks*512 of each entry).
func (r *Remover) Remove(path string, a Allow) (int64, error) {
	real, err := r.Check(path, a)
	if err != nil {
		if errors.Is(err, ErrGone) {
			return 0, nil
		}
		return 0, err
	}
	parent, err := r.FS.OpenDir(filepath.Dir(real))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer parent.Close()
	name := filepath.Base(real)
	info, err := parent.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var dev uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		dev = uint64(st.Dev)
	}
	if info.IsDir() {
		// Bind mounts from the same filesystem share st_dev, so look at the
		// mount table: refuse the whole item if anything is mounted inside.
		mps, err := r.FS.MountPoints()
		if err != nil {
			return 0, &RefusedError{Path: real, Reason: "cannot read the mount table: " + err.Error()}
		}
		for _, mp := range mps {
			if mp == real || Within(mp, real) {
				return 0, &RefusedError{Path: real, Reason: "contains a mount point: " + mp}
			}
		}
	}
	mnt, _ := parent.MountID()
	return r.removeEntry(parent, name, real, info, dev, mnt)
}

func blocks(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if st.Nlink > 1 && !fi.IsDir() {
			return 0 // hardlinked elsewhere: unlinking frees nothing yet
		}
		return st.Blocks * 512
	}
	return fi.Size()
}

// removeEntry removes parent/name (whose Lstat is info) and, for a
// directory, everything below it. p is only used in messages.
func (r *Remover) removeEntry(parent Dir, name, p string, info fs.FileInfo, dev, mnt uint64) (int64, error) {
	// Symlinks and other non-directories: unlink the entry itself. Never follow.
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		n := blocks(info)
		if err := parent.Unlink(name, false); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		return n, nil
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && dev != 0 && uint64(st.Dev) != dev {
		return 0, &RefusedError{Path: p, Reason: "crosses a mount point"}
	}
	// Read-only directories (yay build dirs, Go module cache) need u+rwx
	// before their entries can be listed and unlinked.
	if info.Mode().Perm()&0o700 != 0o700 {
		if err := parent.ChmodDir(name, info.Mode().Perm()|0o700, info); err != nil {
			return 0, err
		}
	}
	d, err := parent.OpenDir(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return 0, &RefusedError{Path: p, Reason: "changed while being removed (now a symlink or file)"}
		}
		return 0, err
	}
	defer d.Close()
	if di, err := d.Stat(); err != nil {
		return 0, err
	} else if !SameFile(di, info) {
		return 0, &RefusedError{Path: p, Reason: "changed while being removed"}
	}
	if mnt != 0 {
		if id, ok := d.MountID(); ok && id != mnt {
			return 0, &RefusedError{Path: p, Reason: "crosses a mount point"}
		}
	}
	names, err := d.Names()
	if err != nil {
		return 0, err
	}
	var freed int64
	var firstErr error
	for _, n := range names {
		ci, err := d.Lstat(n)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		got, err := r.removeEntry(d, n, filepath.Join(p, n), ci, dev, mnt)
		freed += got
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return freed, firstErr
	}
	n := blocks(info)
	if err := parent.Unlink(name, true); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return freed, err
	}
	return freed + n, nil
}
