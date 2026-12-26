// Package fidelity records what a file tree looked like when it was backed up,
// so that a restore can be repaired and proven complete whichever engine made it.
//
// Backup engines may report success while losing parts of a tree. A Record is an
// independent description of the tree. Hazards lists what an engine may be unable
// to keep, before anything relies on the backup. ApplyAttributes puts back what
// the engine dropped, and Compare lists every remaining difference.
//
// A Record names files and holds attribute values, so it is as private as the
// data it describes and must be stored inside the encrypted backup. It is not
// signed, and it does not cover file ownership.
package fidelity

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/GoreeCloud/backup/internal/strictjson"
)

const (
	Format  = "goreecloud-fidelity-record"
	Version = 1
	maxLine = 16 << 20
)

type Kind string

const (
	File    Kind = "file"
	Dir     Kind = "dir"
	Symlink Kind = "symlink"
	Special Kind = "special" // Named pipe or device. In older records also a socket.
)

// Entry describes one path. Paths are relative and slash separated; the root is ".".
type Entry struct {
	Path       string
	Kind       Kind
	Mode       uint32 // Permission, set-ID and sticky bits. Zero for a symlink.
	Size       int64  // Regular files only.
	ModTime    int64  // Nanoseconds since 1970. Zero for a symlink.
	SHA256     string // Regular files only.
	Target     string // Symlinks only.
	Links      uint64 // Set only for a file with more than one hard link.
	Attributes map[string][]byte
	Unrecorded []string // Attributes seen but outside the supported set.
}

type Record struct {
	Entries []Entry
	// Sockets counts what Capture left out. A socket holds no data, and a program
	// makes a new one when it starts. It is not part of an encoded record.
	Sockets int
}

// supportedAttribute limits attributes to those a file's owner can restore.
func supportedAttribute(name string) bool {
	return strings.HasPrefix(name, "user.") && len(name) > len("user.") ||
		name == "system.posix_acl_access" || name == "system.posix_acl_default"
}

type HazardKind string

const (
	NameEncoding         HazardKind = "name-encoding"         // Not valid UTF-8: may be renamed or collide.
	SpecialFile          HazardKind = "special-file"          // May be skipped without an error.
	HardLink             HazardKind = "hard-link"             // May become separate copies.
	UnsupportedAttribute HazardKind = "unsupported-attribute" // Cannot be put back by this package.
)

type Hazard struct {
	Path string
	Kind HazardKind
}

// Hazards lists what ApplyAttributes cannot repair if an engine loses it.
func (r Record) Hazards() []Hazard {
	var found []Hazard
	for _, e := range r.Entries {
		if !utf8.ValidString(e.Path) || !utf8.ValidString(e.Target) {
			found = append(found, Hazard{e.Path, NameEncoding})
		}
		if e.Kind == Special {
			found = append(found, Hazard{e.Path, SpecialFile})
		}
		if e.Links > 1 {
			found = append(found, Hazard{e.Path, HardLink})
		}
		if len(e.Unrecorded) > 0 {
			found = append(found, Hazard{e.Path, UnsupportedAttribute})
		}
	}
	return found
}

// Difference names one property that does not match. It never holds file content.
type Difference struct {
	Path  string
	Field string // missing, unexpected, kind, content, mode, modtime, target or attributes.
}

// Diff compares two records. Hard links and unrecorded attributes are not
// compared; Hazards reports them instead.
func Diff(want, got Record) []Difference {
	var found []Difference
	actual := make(map[string]Entry, len(got.Entries))
	for _, e := range got.Entries {
		actual[e.Path] = e
	}
	for _, w := range want.Entries {
		g, ok := actual[w.Path]
		delete(actual, w.Path)
		add := func(field string) { found = append(found, Difference{w.Path, field}) }
		if !ok {
			add("missing")
			continue
		}
		if w.Kind != g.Kind {
			add("kind")
			continue
		}
		if w.Size != g.Size || w.SHA256 != g.SHA256 {
			add("content")
		}
		if w.Target != g.Target {
			add("target")
		}
		if w.Mode != g.Mode {
			add("mode")
		}
		if w.ModTime != g.ModTime {
			add("modtime")
		}
		if !sameAttributes(w.Attributes, g.Attributes) {
			add("attributes")
		}
	}
	for _, e := range got.Entries {
		if _, extra := actual[e.Path]; extra {
			found = append(found, Difference{e.Path, "unexpected"})
		}
	}
	return found
}

func sameAttributes(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, value := range a {
		other, ok := b[name]
		if !ok || !bytes.Equal(value, other) {
			return false
		}
	}
	return true
}

// text keeps bytes that JSON strings cannot. encoding/json would silently
// replace invalid UTF-8, which is the very loss this package exists to catch.
type text struct {
	Text string `json:"text,omitempty"`
	Raw  []byte `json:"raw,omitempty"`
}

func toText(s string) *text {
	if s == "" {
		return nil
	}
	if utf8.ValidString(s) {
		return &text{Text: s}
	}
	return &text{Raw: []byte(s)}
}

func (t *text) string() (string, error) {
	if t == nil {
		return "", nil
	}
	if (t.Text == "") == (len(t.Raw) == 0) || utf8.Valid(t.Raw) && len(t.Raw) > 0 {
		return "", errors.New("ambiguous name")
	}
	return t.Text + string(t.Raw), nil
}

type header struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
}

type wireEntry struct {
	Path       *text             `json:"path"`
	Kind       Kind              `json:"kind"`
	Mode       uint32            `json:"mode,omitempty"`
	Size       int64             `json:"size,omitempty"`
	ModTime    int64             `json:"mtime_ns,omitempty"`
	SHA256     string            `json:"sha256,omitempty"`
	Target     *text             `json:"target,omitempty"`
	Links      uint64            `json:"links,omitempty"`
	Attributes map[string][]byte `json:"attributes,omitempty"`
	Unrecorded []string          `json:"unrecorded,omitempty"`
}

type trailer struct {
	Entries int    `json:"entries"`
	SHA256  string `json:"sha256"`
}

// Encode writes one JSON document per line: a header, each entry, then a trailer
// with the entry count and a checksum. It returns that checksum. The checksum
// finds truncation and accidental damage; it does not authenticate the record.
func (r Record) Encode(w io.Writer) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	buffered := bufio.NewWriter(w)
	sum := sha256.New()
	line := func(out io.Writer, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if len(b) >= maxLine {
			return errors.New("record entry too large")
		}
		_, err = out.Write(append(b, '\n'))
		return err
	}
	body := io.MultiWriter(buffered, sum)
	if err := line(body, header{Format, Version}); err != nil {
		return "", err
	}
	for _, e := range r.Entries {
		if err := line(body, wireEntry{toText(e.Path), e.Kind, e.Mode, e.Size, e.ModTime, e.SHA256, toText(e.Target), e.Links, e.Attributes, e.Unrecorded}); err != nil {
			return "", err
		}
	}
	digest := hexSum(sum)
	if err := line(buffered, trailer{len(r.Entries), digest}); err != nil {
		return "", err
	}
	return digest, buffered.Flush()
}

// Decode reads a complete record and rejects anything truncated, damaged,
// unknown or unsafe. Limit the reader if its length is not already bounded.
func Decode(in io.Reader) (Record, string, error) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, maxLine)
	scanner.Split(wholeLines)
	fail := func(reason string) (Record, string, error) {
		return Record{}, "", errors.New("invalid fidelity record: " + reason)
	}
	sum := sha256.New()
	var h header
	if !scanner.Scan() || strictjson.Unmarshal(scanner.Bytes(), &h) != nil || h != (header{Format, Version}) {
		return fail("unsupported header")
	}
	sum.Write(scanner.Bytes())
	var r Record
	for scanner.Scan() {
		b := scanner.Bytes()
		var end trailer
		if strictjson.Unmarshal(b, &end) == nil {
			if end.Entries != len(r.Entries) || end.SHA256 != hexSum(sum) {
				return fail("checksum mismatch")
			}
			if scanner.Scan() || scanner.Err() != nil {
				return fail("trailing data")
			}
			if err := r.validate(); err != nil {
				return fail(err.Error())
			}
			return r, end.SHA256, nil
		}
		var w wireEntry
		if strictjson.Unmarshal(b, &w) != nil {
			return fail("malformed entry")
		}
		sum.Write(b)
		name, err := w.Path.string()
		target, targetErr := w.Target.string()
		if err != nil || targetErr != nil {
			return fail("ambiguous name")
		}
		r.Entries = append(r.Entries, Entry{name, w.Kind, w.Mode, w.Size, w.ModTime, w.SHA256, target, w.Links, w.Attributes, w.Unrecorded})
	}
	return fail("incomplete")
}

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// wholeLines keeps the newline so the checksum covers the exact bytes.
func wholeLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, errors.New("unterminated line")
	}
	return 0, nil, nil
}

// validate rejects records that could name anything outside the tree.
func (r Record) validate() error {
	if len(r.Entries) == 0 || r.Entries[0].Path != "." || r.Entries[0].Kind != Dir {
		return errors.New("record must begin with the root folder")
	}
	folders := map[string]bool{".": true}
	for i, e := range r.Entries {
		bad := func(reason string) error { return fmt.Errorf("entry %d: %s", i, reason) }
		if i > 0 {
			if e.Path == "" || e.Path == "." || e.Path == ".." || strings.HasPrefix(e.Path, "/") || strings.HasPrefix(e.Path, "../") || path.Clean(e.Path) != e.Path || strings.ContainsRune(e.Path, 0) {
				return bad("unsafe path")
			}
			if !folders[path.Dir(e.Path)] {
				return bad("parent folder not recorded")
			}
			if i > 1 && r.Entries[i-1].Path >= e.Path {
				return bad("paths not in order")
			}
		}
		switch e.Kind {
		case File:
			if b, err := hex.DecodeString(e.SHA256); err != nil || len(b) != sha256.Size || strings.ToLower(e.SHA256) != e.SHA256 {
				return bad("invalid checksum")
			}
		case Dir:
			folders[e.Path] = true
		case Symlink:
			if e.Target == "" || e.Mode != 0 || e.ModTime != 0 || len(e.Attributes) > 0 {
				return bad("invalid symlink")
			}
		case Special:
			if len(e.Attributes) > 0 {
				return bad("invalid special file")
			}
		default:
			return bad("unknown kind")
		}
		if e.Kind != File && (e.Size != 0 || e.SHA256 != "" || e.Links != 0) || e.Kind != Symlink && e.Target != "" || e.Size < 0 || e.Mode&^0o7777 != 0 || e.Links == 1 {
			return bad("inconsistent fields")
		}
		for name := range e.Attributes {
			if !supportedAttribute(name) || strings.ContainsRune(name, 0) || !utf8.ValidString(name) {
				return bad("unsupported attribute")
			}
		}
		if slices.ContainsFunc(e.Unrecorded, func(name string) bool { return !utf8.ValidString(name) }) {
			return bad("invalid attribute name")
		}
	}
	return nil
}
