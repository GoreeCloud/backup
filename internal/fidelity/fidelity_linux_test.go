package fidelity

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var when = time.Date(2025, 1, 2, 3, 4, 5, 678, time.UTC)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setAttribute(t *testing.T, path, name string, value []byte) {
	t.Helper()
	if err := syscall.Setxattr(path, name, value, 0); errors.Is(err, syscall.ENOTSUP) {
		t.Skip("file system has no support for " + name)
	} else {
		check(t, err)
	}
}

// accessList grants one extra account read access. The mask is wider than the
// owning group's own permission, which is what makes losing it a widening.
func accessList() []byte {
	b := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range [][3]uint32{{1, 6, ^uint32(0)}, {2, 4, 12345}, {4, 0, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 0, ^uint32(0)}} {
		b = binary.LittleEndian.AppendUint16(b, uint16(e[0]))
		b = binary.LittleEndian.AppendUint16(b, uint16(e[1]))
		b = binary.LittleEndian.AppendUint32(b, e[2])
	}
	return b
}

func tree(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "tree")
	check(t, os.MkdirAll(filepath.Join(root, "folder", "empty"), 0o700))
	check(t, os.WriteFile(filepath.Join(root, "folder", "note"), []byte("synthetic"), 0o600))
	check(t, os.WriteFile(filepath.Join(root, "readonly"), nil, 0o600))
	check(t, os.Symlink("folder/note", filepath.Join(root, "link")))
	check(t, os.Symlink("/nonexistent/outside", filepath.Join(root, "dangling")))
	setAttribute(t, filepath.Join(root, "readonly"), "user.label", []byte{0, 1, 255})
	setAttribute(t, filepath.Join(root, "readonly"), "user.empty", nil)
	setAttribute(t, filepath.Join(root, "folder"), "user.label", []byte("folder"))
	check(t, os.Chmod(filepath.Join(root, "readonly"), 0o400))
	check(t, os.Chmod(filepath.Join(root, "folder"), 0o550))
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "folder"), 0o700) })
	for _, name := range []string{"folder/note", "folder/empty", "folder", "readonly", "."} {
		check(t, os.Chtimes(filepath.Join(root, name), when, when))
	}
	return root
}

// plainCopy imitates an engine that keeps content, modes and times only.
func plainCopy(t *testing.T, r Record, from string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "restored")
	for _, e := range r.Entries {
		path := filepath.Join(to, e.Path)
		switch e.Kind {
		case Dir:
			check(t, os.Mkdir(path, 0o700))
		case File:
			b, err := os.ReadFile(filepath.Join(from, e.Path))
			check(t, err)
			check(t, os.WriteFile(path, b, 0o600))
		case Symlink:
			check(t, os.Symlink(e.Target, path))
		}
	}
	for _, e := range slices.Backward(r.Entries) {
		if e.Kind == Dir || e.Kind == File {
			path := filepath.Join(to, e.Path)
			check(t, os.Chmod(path, os.FileMode(e.Mode)&0o777))
			check(t, os.Chtimes(path, time.Unix(0, e.ModTime), time.Unix(0, e.ModTime)))
			if e.Kind == Dir {
				t.Cleanup(func() { os.Chmod(path, 0o700) })
			}
		}
	}
	return to
}

func TestLostAttributesAreFoundRepairedAndProven(t *testing.T) {
	ctx := context.Background()
	root := tree(t)
	r, err := Capture(ctx, root)
	check(t, err)
	if len(r.Entries) != 7 || len(r.Hazards()) != 0 {
		t.Fatalf("captured %d entries, hazards %v", len(r.Entries), r.Hazards())
	}
	if again, err := Compare(ctx, root, r); err != nil || len(again) != 0 {
		t.Fatalf("source differs from its own record: %v %v", again, err)
	}
	var stored bytes.Buffer
	digest, err := r.Encode(&stored)
	check(t, err)
	decoded, readDigest, err := Decode(&stored)
	check(t, err)
	if len(Diff(r, decoded)) != 0 || len(Diff(decoded, r)) != 0 || digest != readDigest {
		t.Fatal("record changed in storage")
	}
	restored := plainCopy(t, r, root)
	lost, err := Compare(ctx, restored, decoded)
	check(t, err)
	if want := []Difference{{"folder", "attributes"}, {"readonly", "attributes"}}; !reflect.DeepEqual(lost, want) {
		t.Fatalf("losses: %v", lost)
	}
	// An attribute the source never had must not survive the repair.
	setAttribute(t, filepath.Join(restored, "folder", "note"), "user.stray", []byte("x"))
	n, err := ApplyAttributes(ctx, restored, decoded)
	if err != nil || n != 3 {
		t.Fatalf("applied %d: %v", n, err)
	}
	if left, err := Compare(ctx, restored, decoded); err != nil || len(left) != 0 {
		t.Fatalf("still different: %v %v", left, err)
	}
}

func TestAccessListLossWidensAccessAndIsRepaired(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "shared")
	check(t, os.WriteFile(path, []byte("synthetic"), 0o600))
	setAttribute(t, path, "system.posix_acl_access", accessList())
	r, err := Capture(ctx, root)
	check(t, err)
	// The mode shows the mask: a plain restore would let the owning group read.
	if e := r.Entries[1]; e.Mode != 0o640 || len(e.Attributes) != 1 {
		t.Fatalf("unexpected record: %+v", e)
	}
	restored := plainCopy(t, r, root)
	if lost, err := Compare(ctx, restored, r); err != nil || len(lost) != 1 {
		t.Fatalf("loss not reported: %v %v", lost, err)
	}
	_, err = ApplyAttributes(ctx, restored, r)
	check(t, err)
	if left, err := Compare(ctx, restored, r); err != nil || len(left) != 0 {
		t.Fatalf("access list not restored: %v %v", left, err)
	}
}

func TestHazardsAreReportedAndNamesKeptExactly(t *testing.T) {
	root := t.TempDir()
	check(t, os.WriteFile(filepath.Join(root, "caf\xe9"), nil, 0o600))
	check(t, os.WriteFile(filepath.Join(root, "one"), nil, 0o600))
	check(t, os.Link(filepath.Join(root, "one"), filepath.Join(root, "two")))
	check(t, syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600))
	r, err := Capture(context.Background(), root)
	check(t, err)
	want := []Hazard{{"caf\xe9", NameEncoding}, {"one", HardLink}, {"pipe", SpecialFile}, {"two", HardLink}}
	if got := r.Hazards(); !reflect.DeepEqual(got, want) {
		t.Fatalf("hazards: %q", got)
	}
	var b bytes.Buffer
	_, err = r.Encode(&b)
	check(t, err)
	if back, _, err := Decode(&b); err != nil || back.Entries[1].Path != "caf\xe9" {
		t.Fatalf("name changed in storage: %v", err)
	}
	if got := (Record{Entries: []Entry{{Path: "x", Unrecorded: []string{"security.capability"}}}}).Hazards(); len(got) != 1 || got[0].Kind != UnsupportedAttribute {
		t.Fatalf("unsupported attribute not reported: %v", got)
	}
}

func TestDiffReportsEachProperty(t *testing.T) {
	ctx := context.Background()
	for field, change := range map[string]func(root string) error{
		"missing":    func(r string) error { return os.Remove(filepath.Join(r, "link")) },
		"unexpected": func(r string) error { return os.WriteFile(filepath.Join(r, "extra"), nil, 0o600) },
		"content": func(r string) error {
			path := filepath.Join(r, "folder", "note")
			if err := os.WriteFile(path, []byte("Synthetic"), 0o600); err != nil {
				return err
			}
			return os.Chtimes(path, when, when)
		},
		"mode":    func(r string) error { return os.Chmod(filepath.Join(r, "readonly"), 0o444) },
		"modtime": func(r string) error { return os.Chtimes(filepath.Join(r, "readonly"), when, when.Add(1)) },
		"target": func(r string) error {
			return errors.Join(os.Remove(filepath.Join(r, "link")), os.Symlink("readonly", filepath.Join(r, "link")))
		},
		"kind": func(r string) error {
			return errors.Join(os.Remove(filepath.Join(r, "link")), os.Mkdir(filepath.Join(r, "link"), 0o700))
		},
	} {
		t.Run(field, func(t *testing.T) {
			root := tree(t)
			r, err := Capture(ctx, root)
			check(t, err)
			check(t, change(root))
			check(t, os.Chtimes(root, when, when))
			got, err := Compare(ctx, root, r)
			check(t, err)
			if len(got) != 1 || got[0].Field != field {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestUnsafeOrDamagedRecordsAreRejected(t *testing.T) {
	sum := strings.Repeat("0", 64)
	root := Entry{Path: ".", Kind: Dir}
	for name, entries := range map[string][]Entry{
		"empty":             nil,
		"no root":           {{Path: "a", Kind: Dir}},
		"escape":            {root, {Path: "../a", Kind: Dir}},
		"absolute":          {root, {Path: "/a", Kind: Dir}},
		"not clean":         {root, {Path: "a//b", Kind: Dir}},
		"no parent":         {root, {Path: "a/b", Kind: Dir}},
		"symlink as parent": {root, {Path: "a", Kind: Symlink, Target: "/"}, {Path: "a/b", Kind: Dir}},
		"duplicate":         {root, {Path: "a", Kind: Dir}, {Path: "a", Kind: Dir}},
		"unknown kind":      {root, {Path: "a", Kind: "other"}},
		"no checksum":       {root, {Path: "a", Kind: File}},
		"negative size":     {root, {Path: "a", Kind: File, SHA256: sum, Size: -1}},
		"type bits in mode": {root, {Path: "a", Kind: File, SHA256: sum, Mode: 0o100644}},
		"empty target":      {root, {Path: "a", Kind: Symlink}},
		"privileged":        {root, {Path: "a", Kind: Dir, Attributes: map[string][]byte{"trusted.x": nil}}},
	} {
		r := Record{Entries: entries}
		if _, err := r.Encode(&bytes.Buffer{}); err == nil {
			t.Errorf("%s: encoded", name)
		}
		if _, err := ApplyAttributes(context.Background(), t.TempDir(), r); err == nil {
			t.Errorf("%s: applied", name)
		}
	}
	good := Record{Entries: []Entry{root, {Path: "a", Kind: File, SHA256: sum}}}
	var b bytes.Buffer
	_, err := good.Encode(&b)
	check(t, err)
	doc := b.String()
	lines := strings.SplitAfter(doc, "\n")
	for name, bad := range map[string]string{
		"nothing":        "",
		"truncated line": doc[:len(doc)-1],
		"no trailer":     lines[0] + lines[1] + lines[2],
		"dropped entry":  lines[0] + lines[1] + lines[3],
		"altered":        strings.Replace(doc, `"a"`, `"b"`, 1),
		"trailing":       doc + "{}\n",
		"unknown field":  strings.Replace(doc, `"kind"`, `"extra":1,"kind"`, 1),
		"future version": strings.Replace(doc, `"version":1`, `"version":2`, 1),
	} {
		if _, _, err := Decode(strings.NewReader(bad)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
	if _, _, err := Decode(strings.NewReader(doc)); err != nil {
		t.Fatal(err)
	}
}

func TestRepairDoesNotFollowASwappedLink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	check(t, os.WriteFile(outside, nil, 0o600))
	target := t.TempDir()
	check(t, os.Symlink(outside, filepath.Join(target, "a")))
	r := Record{Entries: []Entry{{Path: ".", Kind: Dir, Mode: 0o700}, {Path: "a", Kind: File, SHA256: strings.Repeat("0", 64), Mode: 0o777}}}
	if _, err := ApplyAttributes(context.Background(), target, r); err == nil {
		t.Fatal("link followed")
	}
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("file outside the restored folder was changed")
	}
}

func TestUnreadableAndCanceledCaptureFail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	root := tree(t)
	if os.Geteuid() != 0 {
		check(t, os.Chmod(filepath.Join(root, "readonly"), 0))
		if _, err := Capture(ctx, root); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("unreadable file: %v", err)
		}
	}
	cancel()
	if _, err := Capture(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}
