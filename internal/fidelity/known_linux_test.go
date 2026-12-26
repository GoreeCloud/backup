package fidelity

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// marked replaces every remembered checksum, so that a capture shows which files
// it did not read.
func marked(k *Known) string {
	mark := strings.Repeat("0", 64)
	for name, s := range k.files {
		s.sum = mark
		k.files[name] = s
	}
	return mark
}

func sums(r Record) map[string]string {
	out := map[string]string{}
	for _, e := range r.Entries {
		if e.Kind == File {
			out[e.Path] = e.SHA256
		}
	}
	return out
}

func write(t *testing.T, path, text string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(path), 0o700))
	check(t, os.WriteFile(path, []byte(text), 0o600))
}

// settle waits until files written before count as untouched.
func settle() { time.Sleep(settled + 200*time.Millisecond) }

func onDisk(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	f, err := os.Open(root)
	check(t, err)
	defer f.Close()
	if !trusted(f) {
		t.Skip("the temporary folder is on a file system that is always read in full")
	}
	return root
}

func TestOnlyUntouchedFilesAreNotReadAgain(t *testing.T) {
	root := onDisk(t)
	at := func(name string) string { return filepath.Join(root, name) }
	touched := map[string]func(){
		"same size and time": func() {
			info, err := os.Stat(at("same size and time"))
			check(t, err)
			write(t, at("same size and time"), "BBBB")
			check(t, os.Chtimes(at("same size and time"), info.ModTime(), info.ModTime()))
		},
		"replaced": func() {
			info, err := os.Stat(at("replaced"))
			check(t, err)
			write(t, at("new one"), "BBBB")
			check(t, os.Chtimes(at("new one"), info.ModTime(), info.ModTime()))
			check(t, os.Rename(at("new one"), at("replaced")))
		},
		"longer":      func() { write(t, at("longer"), "BBBBBB") },
		"permissions": func() { check(t, os.Chmod(at("permissions"), 0o640)) },
	}
	for name := range touched {
		write(t, at(name), "AAAA")
	}
	write(t, at("folder/untouched"), "AAAA")
	write(t, at("gone"), "AAAA")

	// Written through memory, before and after it is read.
	write(t, at("mapped"), "AAAA")
	f, err := os.OpenFile(at("mapped"), os.O_RDWR, 0)
	check(t, err)
	defer f.Close()
	memory, err := syscall.Mmap(int(f.Fd()), 0, 4, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(t, err)
	defer syscall.Munmap(memory)
	memory[0] = 'B'

	settle()
	write(t, at("just written"), "AAAA")
	known, err := ReadAhead(t.Context(), root)
	check(t, err)
	mark := marked(known)
	for _, change := range touched {
		change()
	}
	memory[1] = 'B'
	check(t, os.Remove(at("gone")))
	write(t, at("added"), "AAAA")

	got, next, err := CaptureAgain(t.Context(), root, known)
	check(t, err)
	fresh, err := Capture(t.Context(), root)
	check(t, err)
	found, want := sums(got), sums(fresh)
	if len(found) != len(want) || found["folder/untouched"] != mark {
		t.Fatalf("%d of %d files, and the untouched one was read again", len(found), len(want))
	}
	for name, sum := range want {
		if name != "folder/untouched" && found[name] != sum {
			t.Errorf("%s: an old checksum was used", name)
		}
	}
	// The second result can be used in turn, and nothing touched since is read.
	if _, ok := next.files["folder/untouched"]; !ok || len(next.files) >= len(want) {
		t.Fatalf("%d files remembered of %d", len(next.files), len(want))
	}
}

func TestReadAheadGoesOnAfterAProblem(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("everything is readable for the administrator")
	}
	root := onDisk(t)
	write(t, filepath.Join(root, "a/private"), "AAAA")
	write(t, filepath.Join(root, "b/other"), "AAAA")
	write(t, filepath.Join(root, "c"), "AAAA")
	check(t, os.Chmod(filepath.Join(root, "a/private"), 0))
	check(t, syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600))
	settle()
	known, err := ReadAhead(t.Context(), root)
	check(t, err)
	if len(known.files) != 2 {
		t.Fatalf("%d files remembered", len(known.files))
	}
	// A capture still reports what cannot be read.
	if _, _, err := CaptureAgain(t.Context(), root, known); err == nil {
		t.Fatal("an unreadable file went unnoticed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadAhead(ctx, root); err == nil {
		t.Fatal("went on after a stop")
	}
	if _, err := ReadAhead(t.Context(), root+"-missing"); err == nil {
		t.Fatal("no error for a missing folder")
	}
}

func TestOtherFileSystemsAreAlwaysReadInFull(t *testing.T) {
	root, err := os.MkdirTemp("/dev/shm", "gc-fidelity-test-")
	check(t, err)
	defer os.RemoveAll(root)
	write(t, filepath.Join(root, "file"), "AAAA")
	settle()
	r, known, err := CaptureAgain(t.Context(), root, nil)
	check(t, err)
	if len(known.files) != 0 || len(sums(r)) != 1 {
		t.Fatal("a file in memory was remembered")
	}
	// A remembered file of another file system is never used.
	var info syscall.Stat_t
	check(t, syscall.Stat(filepath.Join(root, "file"), &info))
	known.files["file"] = seen{stampOf(&info), "x"}
	if _, ok := known.sum("file", &info); !ok {
		t.Fatal("test does not reach the comparison")
	}
	info.Dev++
	if _, ok := known.sum("file", &info); ok {
		t.Fatal("used for a file on another device")
	}
}

func TestSocketsAreLeftOutAndCounted(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "file"), "AAAA")
	before, err := Capture(t.Context(), root)
	check(t, err)
	// Not net.Listen, which only allows short paths.
	check(t, syscall.Mknod(filepath.Join(root, "live"), syscall.S_IFSOCK|0o600, 0))
	r, _, err := CaptureAgain(t.Context(), root, nil)
	check(t, err)
	if r.Sockets != 1 || len(r.Hazards()) != 0 || len(r.Entries) != 2 {
		t.Fatalf("%+v", r)
	}
	for _, d := range Diff(before, r) {
		if d.Path != "." { // The folder itself changed when the socket was made.
			t.Errorf("a socket counts as a change: %+v", d)
		}
	}
	// A pipe or a device is still a loss that needs consent.
	check(t, syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600))
	r, err = Capture(t.Context(), root)
	check(t, err)
	if r.Sockets != 1 || len(r.Hazards()) != 1 || r.Hazards()[0].Kind != SpecialFile {
		t.Fatalf("%+v", r)
	}
}
