package fidelity

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// ErrChanged means the tree was modified while it was being read. Pause the
// writer, or read from a file system snapshot, and capture again.
var ErrChanged = errors.New("tree changed while it was being recorded")

// Capture records every entry below root, including file checksums. It never
// follows a symlink out of root, and any unreadable entry is an error.
func Capture(ctx context.Context, root string) (Record, error) {
	top, err := os.OpenRoot(root)
	if err != nil {
		return Record{}, err
	}
	defer top.Close()
	return (&walk{root: top}).record(ctx)
}

// CaptureAgain is Capture for a tree that was read before. It lists everything
// again, but reads a file only if it may have changed since then. Known may be
// nil. The result can be used for yet another capture.
func CaptureAgain(ctx context.Context, root string, known *Known) (Record, *Known, error) {
	top, err := os.OpenRoot(root)
	if err != nil {
		return Record{}, nil, err
	}
	defer top.Close()
	next, err := newKnown(ctx, top)
	if err != nil {
		return Record{}, nil, err
	}
	r, err := (&walk{root: top, known: known, next: next}).record(ctx)
	return r, next, err
}

// ReadAhead reads a tree that is still in use, so that a later CaptureAgain has
// little left to read. It leaves out whatever changes or cannot be read.
func ReadAhead(ctx context.Context, root string) (*Known, error) {
	top, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer top.Close()
	next, err := newKnown(ctx, top)
	if err != nil {
		return nil, err
	}
	if !next.usable {
		return next, nil // Reading would be of no use later.
	}
	(&walk{root: top, next: next, tolerant: true}).capture(ctx, ".")
	return next, ctx.Err()
}

// walk reads one tree. Tolerant goes on after an error in one entry.
type walk struct {
	root        *os.Root
	known, next *Known
	tolerant    bool
	r           Record
}

func (w *walk) record(ctx context.Context) (Record, error) {
	if err := w.capture(ctx, "."); err != nil {
		return Record{}, err
	}
	slices.SortFunc(w.r.Entries[1:], func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return w.r, w.r.validate()
}

func (w *walk) capture(ctx context.Context, name string) error {
	root, r := w.root, &w.r
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return changedIfGone(err)
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("file details unavailable")
	}
	e := Entry{Path: name, Mode: raw.Mode & 0o7777, ModTime: info.ModTime().UnixNano()}
	switch {
	case info.Mode()&os.ModeSocket != 0:
		r.Sockets++
		return nil
	case info.Mode()&os.ModeSymlink != 0:
		e.Kind, e.Mode, e.ModTime = Symlink, 0, 0
		if e.Target, err = root.Readlink(name); err != nil {
			return changedIfGone(err)
		}
		r.Entries = append(r.Entries, e)
		return nil
	case !info.Mode().IsRegular() && !info.IsDir():
		e.Kind = Special
		r.Entries = append(r.Entries, e)
		return nil
	}
	f, err := openExact(root, name, info)
	if err != nil {
		return err
	}
	defer f.Close()
	if e.Attributes, e.Unrecorded, err = readAttributes(f); err != nil {
		return fmt.Errorf("%q: %w", name, err)
	}
	if info.IsDir() {
		e.Kind = Dir
		r.Entries = append(r.Entries, e)
		children, err := f.Readdirnames(-1)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := w.capture(ctx, path.Join(name, child)); err != nil && (!w.tolerant || ctx.Err() != nil) {
				return err
			}
		}
		return unchanged(f, info)
	}
	e.Kind, e.Size = File, info.Size()
	if raw.Nlink > 1 {
		e.Links = uint64(raw.Nlink)
	}
	// Ask the open file, so that a file swapped under the same name is noticed.
	var before, after syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &before); err != nil {
		return err
	}
	sum, ok := w.known.sum(name, &before)
	if e.SHA256 = sum; !ok {
		h := sha256.New()
		if n, err := io.Copy(h, contextReader{ctx, f}); err != nil {
			return err
		} else if n != e.Size {
			return ErrChanged
		}
		e.SHA256 = hexSum(h)
	}
	if err := syscall.Fstat(int(f.Fd()), &after); err != nil {
		return err
	}
	if w.next != nil {
		w.next.add(name, e.SHA256, &before, &after)
	}
	r.Entries = append(r.Entries, e)
	return unchanged(f, info)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

func changedIfGone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return ErrChanged
	}
	return err
}

func unchanged(f *os.File, before os.FileInfo) error {
	after, err := f.Stat()
	if err != nil {
		return err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return ErrChanged
	}
	return nil
}

// openExact opens the entry already examined, so a swapped path is not used.
func openExact(root *os.Root, name string, want os.FileInfo) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, changedIfGone(err)
	}
	got, err := f.Stat()
	if err == nil && !os.SameFile(want, got) {
		err = ErrChanged
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// descriptor addresses the open file itself rather than a path that may change.
func descriptor(f *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", f.Fd()) }

func attributeNames(f *os.File) ([]string, error) {
	defer runtime.KeepAlive(f)
	for {
		size, err := syscall.Listxattr(descriptor(f), nil)
		if errors.Is(err, syscall.ENOTSUP) || err == nil && size == 0 {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		b := make([]byte, size)
		n, err := syscall.Listxattr(descriptor(f), b)
		if errors.Is(err, syscall.ERANGE) {
			continue // Grew between the two calls.
		}
		if err != nil {
			return nil, err
		}
		names := strings.FieldsFunc(string(b[:n]), func(c rune) bool { return c == 0 })
		slices.Sort(names)
		return names, nil
	}
}

func readAttributes(f *os.File) (map[string][]byte, []string, error) {
	names, err := attributeNames(f)
	if err != nil {
		return nil, nil, err
	}
	var values map[string][]byte
	var other []string
	for _, name := range names {
		if !supportedAttribute(name) || !utf8.ValidString(name) {
			other = append(other, strings.ToValidUTF8(name, "?"))
			continue
		}
		value, err := readAttribute(f, name)
		if errors.Is(err, syscall.ENODATA) {
			return nil, nil, ErrChanged
		}
		if err != nil {
			return nil, nil, err
		}
		if values == nil {
			values = map[string][]byte{}
		}
		values[name] = value
	}
	return values, other, nil
}

func readAttribute(f *os.File, name string) ([]byte, error) {
	defer runtime.KeepAlive(f)
	for {
		size, err := syscall.Getxattr(descriptor(f), name, nil)
		if err != nil {
			return nil, err
		}
		b := make([]byte, size)
		if size == 0 {
			return b, nil
		}
		n, err := syscall.Getxattr(descriptor(f), name, b)
		if errors.Is(err, syscall.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return b[:n], nil
	}
}

// ApplyAttributes puts recorded attributes, permissions and modification times
// back onto a restored copy and returns how many attributes it set. Supported
// attributes that were not recorded, such as inherited access lists, are removed.
// Use it only on a newly restored folder, then call Compare to prove the result.
func ApplyAttributes(ctx context.Context, target string, r Record) (int, error) {
	if err := r.validate(); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	// Children sort after their folder, so going backwards finishes each folder last.
	count := 0
	for _, e := range slices.Backward(r.Entries) {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if e.Kind != File && e.Kind != Dir {
			continue
		}
		n, err := applyEntry(root, e)
		count += n
		if err != nil {
			return count, fmt.Errorf("%q: %w", e.Path, err)
		}
	}
	return count, nil
}

func applyEntry(root *os.Root, e Entry) (int, error) {
	info, err := root.Lstat(e.Path)
	if err != nil {
		return 0, err
	}
	if e.Kind == Dir && !info.IsDir() || e.Kind == File && !info.Mode().IsRegular() {
		return 0, errors.New("restored entry has a different kind")
	}
	f, err := openExact(root, e.Path, info)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fd := int(f.Fd())
	// Setting an attribute needs write permission, even for the owner.
	if err := syscall.Fchmod(fd, e.Mode|0o600); err != nil {
		return 0, err
	}
	present, err := attributeNames(f)
	if err != nil {
		return 0, err
	}
	for _, name := range present {
		if _, keep := e.Attributes[name]; !keep && supportedAttribute(name) {
			if err := syscall.Removexattr(descriptor(f), name); err != nil {
				return 0, err
			}
		}
	}
	count := 0
	for name, value := range e.Attributes {
		if err := syscall.Setxattr(descriptor(f), name, value, 0); err != nil {
			return count, err
		}
		count++
	}
	if err := syscall.Fchmod(fd, e.Mode); err != nil {
		return count, err
	}
	when := syscall.NsecToTimespec(e.ModTime)
	return count, syscall.UtimesNano(descriptor(f), []syscall.Timespec{when, when})
}

// Compare captures the restored copy and lists every difference from the record.
func Compare(ctx context.Context, target string, want Record) ([]Difference, error) {
	got, err := Capture(ctx, target)
	if err != nil {
		return nil, err
	}
	return Diff(want, got), nil
}
