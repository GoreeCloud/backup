package kopia

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/retention"
)

const phrase = "synthetic passphrase for tests only"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func folder(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private")
	check(t, os.Mkdir(path, 0o700))
	return path
}

func settings(t *testing.T) Settings {
	t.Helper()
	binary := os.Getenv("GC_TEST_KOPIA_BINARY")
	if binary == "" {
		t.Skip("requires explicitly supplied pinned Kopia executable")
	}
	return Settings{Binary: binary, Repository: folder(t), State: folder(t), Cache: folder(t), Computer: "synthetic",
		Passphrase: func() (string, error) { return phrase, nil }}
}

// created returns the settings of a new repository and its identity.
func created(t *testing.T) (Settings, string) {
	t.Helper()
	s := settings(t)
	id, err := Create(t.Context(), s)
	check(t, err)
	return s, id
}

func open(t *testing.T, s Settings) *Engine {
	t.Helper()
	e, err := Open(t.Context(), s)
	check(t, err)
	t.Cleanup(func() { e.Close() })
	return e
}

// recoverer is another computer that has only the repository and passphrase.
func recoverer(t *testing.T, s Settings) *Engine {
	t.Helper()
	s.State, s.Cache, s.Computer, s.ReadOnly = folder(t), folder(t), "recovery", true
	return open(t, s)
}

func writeAll(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, name)
		check(t, os.MkdirAll(filepath.Dir(path), 0o700))
		check(t, os.WriteFile(path, []byte(text), 0o600))
	}
}

type drive struct{}

func (drive) Observe(context.Context) (recovery.DestinationObservation, error) {
	return recovery.DestinationObservation{ExpectedID: "drive1", ObservedID: "drive1", Mounted: true, External: true, Writable: true}, nil
}

func runner(t *testing.T, e *Engine) job.Runner {
	t.Helper()
	staging, err := os.MkdirTemp("/dev/shm", "gc-kopia-test-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(staging) })
	return job.Runner{Engine: e, Destination: drive{}, Staging: staging}
}

func spec(id string) job.Spec {
	return job.Spec{Version: job.Version, JobID: "synthetic", DestinationID: "drive1", RepositoryID: id, MaxSeconds: 170, Attempts: 1}
}

// The source holds what Kopia leaves out by default.
var tricky = map[string]string{
	"plain":               "synthetic\n",
	"folder/.kopiaignore": "*\n",
	"folder/not-ignored":  "still needed\n",
	"cache/CACHEDIR.TAG":  "Signature: 8a477f597d28d172789f06886806bc55\n",
	"cache/not-skipped":   "still needed\n",
	"empty":               "",
}

func TestJobAndRecoveryKeepWhatKopiaWouldLeaveOut(t *testing.T) {
	s, id := created(t)
	source := folder(t)
	writeAll(t, source, tricky)
	check(t, os.Symlink("plain", filepath.Join(source, "link")))
	check(t, syscall.Setxattr(filepath.Join(source, "plain"), "user.label", []byte("kept"), 0))
	want, err := fidelity.Capture(t.Context(), source)
	check(t, err)

	e := open(t, s)
	result, err := runner(t, e).Run(t.Context(), spec(id), source)
	if err != nil || result.State != job.Succeeded || result.Files != len(tricky) {
		t.Fatalf("%+v %v (%v)", result, err, errors.Unwrap(err))
	}
	check(t, e.Close())

	r := recoverer(t, s)
	target := filepath.Join(folder(t), "restored")
	out, err := runner(t, r).Recover(t.Context(), id, result.RecordSnapshot, target)
	if err != nil {
		t.Fatalf("%v (%v)", err, errors.Unwrap(err))
	}
	if left, err := fidelity.Compare(t.Context(), target, want); err != nil || len(left) != 0 {
		t.Fatalf("recovered tree differs: %v %v", left, err)
	}
	if _, err := out.Passport(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.BackUp(t.Context(), source, "run1"); err == nil {
		t.Fatal("read-only connection made a backup")
	}
}

func TestNoBackupIsEverRemoved(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	source := folder(t)
	const runs = 13 // Kopia's own default would keep 10.
	for i := range runs {
		writeAll(t, source, map[string]string{"file": strings.Repeat("x", i)})
		if _, err := e.BackUp(t.Context(), source, "run1"); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := e.list(t.Context()); err != nil || len(found) != runs {
		t.Fatalf("%d backups left of %d: %v", len(found), runs, err)
	}
}

func TestChangeWithTheSameSizeAndTimeIsBackedUp(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	source := folder(t)
	path := filepath.Join(source, "file")
	when := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	var last job.Stored
	for _, text := range []string{"first", "later"} {
		writeAll(t, source, map[string]string{"file": text})
		check(t, os.Chtimes(path, when, when))
		check(t, os.Chtimes(source, when, when))
		var err error
		last, err = e.BackUp(t.Context(), source, "run1")
		check(t, err)
	}
	target := filepath.Join(folder(t), "restored")
	check(t, e.Restore(t.Context(), last.ID, target))
	if b, err := os.ReadFile(filepath.Join(target, "file")); err != nil || string(b) != "later" {
		t.Fatalf("restored %q: %v", b, err)
	}
}

func TestUnsafeSettingsAreRefused(t *testing.T) {
	s, id := created(t)
	source := folder(t)
	writeAll(t, source, tricky)
	for name, change := range map[string][2][]string{
		"deletes older backups":    {{"--global", "--keep-latest=5"}, {"--global", "--keep-latest=1000000000"}},
		"skips identical":          {{"--global", "--ignore-identical-snapshots=true"}, {"--global", "--ignore-identical-snapshots=false"}},
		"default for ignore files": {{"--global", "--clear-dot-ignore"}, {"--global", "--add-dot-ignore=" + noIgnoreFile}},
		"obeys ignore files":       {{"--global", "--add-dot-ignore=.kopiaignore"}, {"--global", "--remove-dot-ignore=.kopiaignore"}},
		"skips cache folders":      {{"--global", "--ignore-cache-dirs=true"}, {"--global", "--ignore-cache-dirs=false"}},
		"default for caches":       {{"--global", "--ignore-cache-dirs=inherit"}, {"--global", "--ignore-cache-dirs=false"}},
		"ignores a pattern":        {{"--global", "--add-ignore=*.tmp"}, {"--global", "--clear-ignore"}},
		"skips large files":        {{"--global", "--max-file-size=1000"}, {"--global", "--max-file-size=0"}},
		"stays on one disk":        {{"--global", "--one-file-system=true"}, {"--global", "--one-file-system=false"}},
		"ignores unreadable":       {{"--global", "--ignore-file-errors=true"}, {"--global", "--ignore-file-errors=false"}},
		"ignores folder errors":    {{"--global", "--ignore-dir-errors=true"}, {"--global", "--ignore-dir-errors=false"}},
		"special rule for a path":  {{source, "--keep-latest=1000000000"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := open(t, s) // Proves the previous case was undone.
			_, err := e.run(t.Context(), append([]string{"policy", "set"}, change[0]...)...)
			check(t, err)
			if _, err := e.BackUp(t.Context(), source, "run1"); !errors.Is(err, ErrUnsafeSettings) {
				t.Fatalf("backup with unsafe settings: %v", err)
			}
			check(t, e.Close())
			if e, err := Open(t.Context(), s); !errors.Is(err, ErrUnsafeSettings) {
				if err == nil {
					e.Close()
				}
				t.Fatalf("opened with unsafe settings: %v", err)
			}
			undo := append([]string{"policy", "set"}, change[1]...)
			if change[1] == nil {
				undo = []string{"policy", "delete", source}
			}
			raw, err := prepare(s) // Skips the settings check.
			check(t, err)
			defer raw.Close()
			_, err = raw.run(t.Context(), append([]string{"repository", "connect", "filesystem"}, raw.connection()...)...)
			check(t, err)
			_, err = raw.run(t.Context(), undo...)
			check(t, err)
		})
	}
	open(t, s).Close()

	// Even if the settings check missed something, the job must notice.
	e := open(t, s)
	_, err := e.run(t.Context(), "policy", "set", "--global", "--add-dot-ignore=.kopiaignore")
	check(t, err)
	result, err := runner(t, e).Run(t.Context(), spec(id), source)
	if err == nil || result.Reason != job.EngineFailed {
		t.Fatalf("%+v %v", result, err)
	}
	r := runner(t, e)
	r.Engine = unchecked{e}
	result, err = r.Run(t.Context(), spec(id), source)
	if err == nil || result.State != job.Failed || result.Reason != job.IncompleteBackup || len(result.Unfinished) != 1 {
		t.Fatalf("missing file not noticed: %+v %v", result, err)
	}
}

// unchecked makes a backup without looking at the settings first.
type unchecked struct{ *Engine }

func (u unchecked) BackUp(ctx context.Context, folder, runID string) (job.Stored, error) {
	if _, err := u.run(ctx, "snapshot", "create", folder, "--tags=run:"+runID); err != nil {
		return job.Stored{}, err
	}
	found, err := u.list(ctx)
	if err != nil {
		return job.Stored{}, err
	}
	s := found[len(found)-1]
	return job.Stored{ID: s.ID, Files: s.Root.Summary.Files, Bytes: s.Root.Summary.Size, Folders: s.Root.Summary.Folders, Links: s.Root.Summary.Links}, nil
}

func TestPolicyRules(t *testing.T) {
	good := func() policy {
		var p policy
		p.Retention.KeepLatest = keepEverything
		p.Files = map[string]json.RawMessage{"ignoreCacheDirs": json.RawMessage("false"), "ignoreDotFiles": json.RawMessage(`["` + noIgnoreFile + `"]`)}
		return p
	}
	if !good().safe() {
		t.Fatal("safe settings refused")
	}
	for name, edit := range map[string]func(*policy){
		"for one computer":      func(p *policy) { p.Target.Host = "x" },
		"for one user":          func(p *policy) { p.Target.User = "x" },
		"runs a command":        func(p *policy) { p.Actions = map[string]json.RawMessage{"beforeSnapshotRoot": json.RawMessage("{}")} },
		"unknown rule":          func(p *policy) { p.Files["newRule"] = json.RawMessage(`["*.db"]`) },
		"no ignore rule stated": func(p *policy) { delete(p.Files, "ignoreDotFiles") },
		"no cache rule stated":  func(p *policy) { delete(p.Files, "ignoreCacheDirs") },
		"nothing set":           func(p *policy) { p.Files = nil },
	} {
		p := good()
		edit(&p)
		if p.safe() {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDamageIsNoticed(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	source := folder(t)
	writeAll(t, source, tricky)
	made, err := e.BackUp(t.Context(), source, "run1")
	check(t, err)
	check(t, recoverer(t, s).Verify(t.Context(), made.ID))
	if err := e.Verify(t.Context()); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("empty request on a sound repository: %v", err)
	}
	check(t, filepath.WalkDir(filepath.Join(s.Repository, "p"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i := 0; i < len(b); i += 16 {
			b[i] ^= 1
		}
		return errors.Join(os.Chmod(path, 0o600), os.WriteFile(path, b, 0o600))
	}))
	r := recoverer(t, s)
	if err := r.Verify(t.Context(), made.ID); !errors.Is(err, ErrFailed) {
		t.Fatalf("damaged data passed verification: %v", err)
	}
	if err := r.Restore(t.Context(), made.ID, filepath.Join(folder(t), "restored")); !errors.Is(err, ErrFailed) {
		t.Fatalf("damaged data restored: %v", err)
	}
}

func TestOneAtATimeAndCleanUp(t *testing.T) {
	s, _ := created(t)
	left := filepath.Join(s.State, clientPrefix+"crashed")
	check(t, os.Mkdir(left, 0o700))
	e := open(t, s)
	if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("settings from a crashed run kept")
	}
	if _, err := Open(t.Context(), s); !errors.Is(err, ErrBusy) {
		t.Fatalf("second connection: %v", err)
	}
	if _, err := os.Stat(e.client); err != nil {
		t.Fatal("second connection disturbed the first")
	}
	check(t, e.Close())
	if _, err := e.RepositoryID(t.Context()); err == nil {
		t.Fatal("closed connection still works")
	}
	check(t, open(t, s).Close())
	entries, err := os.ReadDir(s.State)
	check(t, err)
	for _, x := range entries {
		if x.Name() != "lock" {
			t.Fatalf("left in state folder: %s", x.Name())
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Open(ctx, s); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	check(t, open(t, s).Close()) // The lock was released.
}

func TestOnlyRetentionCanDelete(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	if _, ok := any(e).(retention.Remover); ok {
		t.Fatal("the connection used by jobs can delete")
	}
	source := folder(t)
	writeAll(t, source, map[string]string{"file": "x", "folder/deep": "y"})
	one, err := e.BackUp(t.Context(), source, "run1")
	check(t, err)
	two, err := e.BackUp(t.Context(), source, "run2")
	check(t, err)
	names, err := e.TopNames(t.Context(), one.ID)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"file", "folder"}) {
		t.Fatalf("names: %q %v", names, err)
	}
	found, err := e.Snapshots(t.Context())
	if err != nil || len(found) != 2 || found[0].Source != source || found[0].Computer != "synthetic" || found[0].Start.IsZero() || found[0].RunID == "" {
		t.Fatalf("snapshots: %+v %v", found, err)
	}
	check(t, e.Close())
	reader := s
	reader.ReadOnly = true
	if _, err := OpenRetention(t.Context(), reader); err == nil {
		t.Fatal("read-only connection may delete")
	}
	r, err := OpenRetention(t.Context(), s)
	check(t, err)
	defer r.Close()
	for _, bad := range []string{"", "--all", source} {
		if err := r.Remove(t.Context(), bad); err == nil || errors.Is(err, ErrFailed) {
			t.Fatalf("%q reached Kopia: %v", bad, err)
		}
	}
	check(t, r.Remove(t.Context(), one.ID))
	if found, err := r.Snapshots(t.Context()); err != nil || len(found) != 1 || found[0].ID != two.ID {
		t.Fatalf("left: %+v %v", found, err)
	}
	// Both held the same files. The other backup must still be complete.
	check(t, r.Verify(t.Context(), two.ID))
}

func TestInstantaneousLookDoesNotStopABackup(t *testing.T) {
	s, _ := created(t)
	if Busy(s.State) {
		t.Fatal("busy without a connection")
	}
	lock, err := os.Open(filepath.Join(s.State, "lock"))
	check(t, err)
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_SH)) // As Busy does.
	time.AfterFunc(120*time.Millisecond, func() { lock.Close() })
	e := open(t, s)
	if !Busy(s.State) {
		t.Fatal("open connection not noticed")
	}
	check(t, e.Close())
}

func TestPassphraseStaysPrivate(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	c := e.command(t.Context(), "snapshot", "list")
	if strings.Contains(strings.Join(c.Args, " "), phrase) {
		t.Fatal("passphrase in the arguments")
	}
	if _, err := e.run(t.Context(), "snapshot", "restore", "nothing-"+phrase, "/nonexistent/x"); !errors.Is(err, ErrFailed) || strings.Contains(err.Error(), phrase) {
		t.Fatalf("unexpected error: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(s.State, errorFile))
	check(t, err)
	if len(b) == 0 || strings.Contains(string(b), phrase) || !strings.Contains(string(b), "[hidden]") {
		t.Fatalf("error file: %q", b)
	}
	if info, err := os.Stat(filepath.Join(s.State, errorFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("error file is not private")
	}
	for _, root := range []string{s.State, s.Cache, s.Repository} {
		check(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(path)
			if strings.Contains(string(b), phrase) {
				t.Errorf("passphrase stored in %s", filepath.Base(path))
			}
			return err
		}))
	}
	check(t, e.Close())

	writeAll(t, s.Cache, map[string]string{"unrelated": "keep"})
	right := s.Passphrase
	s.Passphrase = func() (string, error) { return phrase + "!", nil }
	if _, err := Open(t.Context(), s); !errors.Is(err, ErrFailed) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Cache, "unrelated")); err != nil {
		t.Fatalf("a wrong passphrase removed other files: %v", err)
	}
	s.Passphrase = right
	check(t, open(t, s).Close()) // One mistake must not break later runs.
	for name, bad := range map[string]string{"short": "too short", "two lines": phrase + "\nmore", "empty": ""} {
		s.Passphrase = func() (string, error) { return bad, nil }
		if _, err := Open(t.Context(), s); err == nil || errors.Is(err, ErrFailed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPassphraseFile(t *testing.T) {
	path := filepath.Join(folder(t), "passphrase")
	check(t, os.WriteFile(path, []byte(phrase+"\n"), 0o600))
	if got, err := PassphraseFile(path)(); err != nil || got != phrase {
		t.Fatalf("%q %v", got, err)
	}
	link := path + "-link"
	check(t, os.Symlink(path, link))
	pipe := path + "-pipe"
	check(t, syscall.Mkfifo(pipe, 0o600))
	open := path + "-open"
	check(t, os.WriteFile(open, []byte(phrase), 0o600))
	check(t, os.Chmod(open, 0o640))
	large := path + "-large"
	check(t, os.WriteFile(large, make([]byte, 5000), 0o600))
	for _, bad := range []string{link, pipe, open, large, path + "-missing"} {
		if got, err := PassphraseFile(bad)(); err == nil || got != "" {
			t.Errorf("%s accepted", filepath.Base(bad))
		} else if strings.Contains(err.Error(), path) {
			t.Errorf("error names the file: %v", err)
		}
	}
}

func TestOnlyTheReviewedProgramRuns(t *testing.T) {
	s, _ := created(t)
	fake := filepath.Join(folder(t), "kopia")
	ran := filepath.Join(folder(t), "ran")
	impostor := []byte("#!/bin/sh\ntouch " + ran + "\n")
	didNotRun := func() {
		t.Helper()
		if _, err := os.Lstat(ran); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("another program ran")
		}
	}
	check(t, os.WriteFile(fake, impostor, 0o700))
	other := s
	other.Binary = fake
	if _, err := Open(t.Context(), other); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("another program accepted: %v", err)
	}
	didNotRun()

	b, err := os.ReadFile(s.Binary)
	check(t, err)
	check(t, os.WriteFile(fake, b, 0o700))
	e := open(t, other)
	if _, err := e.RepositoryID(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Replacing or changing the program during a run stops the run.
	check(t, os.WriteFile(fake+"-new", impostor, 0o700))
	check(t, os.Rename(fake+"-new", fake))
	if _, err := e.RepositoryID(t.Context()); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("replaced program: %v", err)
	}
	didNotRun()
	check(t, e.Close())
	check(t, os.WriteFile(fake, b, 0o700))
	e = open(t, other)
	f, err := os.OpenFile(fake, os.O_WRONLY|os.O_APPEND, 0)
	check(t, err)
	_, err = f.WriteString("x")
	check(t, errors.Join(err, f.Close()))
	if _, err := e.RepositoryID(t.Context()); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("changed program: %v", err)
	}
}

func TestCreateAndOpenRefusals(t *testing.T) {
	s, _ := created(t)
	if _, err := Create(t.Context(), s); err == nil {
		t.Fatal("created over an existing repository")
	}
	check(t, open(t, s).Close()) // Still intact.
	occupied := s
	occupied.Repository = folder(t)
	writeAll(t, occupied.Repository, map[string]string{"unrelated": "keep"})
	if _, err := Create(t.Context(), occupied); err == nil {
		t.Fatal("created in an occupied folder")
	}
	if entries, err := os.ReadDir(occupied.Repository); err != nil || len(entries) != 1 {
		t.Fatalf("occupied folder was changed: %v %v", entries, err)
	}
	for _, private := range []string{s.Repository, s.State, s.Cache} {
		check(t, os.Chmod(private, 0o750))
		if e, err := Open(t.Context(), s); err == nil {
			e.Close()
			t.Fatal("opened with a shared folder")
		}
		check(t, os.Chmod(private, 0o700))
	}
	check(t, open(t, s).Close())
	for name, edit := range map[string]func(*Settings){
		"missing state":  func(s *Settings) { s.State += "-missing" },
		"relative cache": func(s *Settings) { s.Cache = "." },
		"linked repository": func(s *Settings) {
			link := filepath.Join(folder(t), "link")
			check(t, os.Symlink(s.Repository, link))
			s.Repository = link
		},
		"no name":          func(s *Settings) { s.Computer = "" },
		"no passphrase":    func(s *Settings) { s.Passphrase = nil },
		"empty repository": func(s *Settings) { s.Repository = folder(t) },
	} {
		bad := s
		edit(&bad)
		if e, err := Open(t.Context(), bad); err == nil {
			e.Close()
			t.Errorf("%s: opened", name)
		}
	}
	s.Repository, s.ReadOnly = folder(t), true
	if _, err := Create(t.Context(), s); err == nil {
		t.Fatal("read-only connection created a repository")
	}
}

// packs lists the data files of a repository. Kind p holds file contents, q
// holds folder listings.
func packs(t *testing.T, s Settings, kind string) []string {
	t.Helper()
	var found []string
	check(t, filepath.WalkDir(filepath.Join(s.Repository, kind), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			found = append(found, path)
		}
		return err
	}))
	return found
}

func damage(t *testing.T, paths []string) (undo func()) {
	t.Helper()
	if len(paths) == 0 {
		t.Fatal("nothing to damage")
	}
	whole := map[string][]byte{}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		check(t, err)
		whole[path] = slices.Clone(b)
		for i := 0; i < len(b); i += 16 {
			b[i] ^= 1
		}
		check(t, errors.Join(os.Chmod(path, 0o600), os.WriteFile(path, b, 0o600)))
	}
	return func() {
		for path, b := range whole {
			check(t, os.WriteFile(path, b, 0o600))
		}
	}
}

func without(all []string, known ...[]string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(path string) bool {
		return slices.ContainsFunc(known, func(k []string) bool { return slices.Contains(k, path) })
	})
}

func TestCheckReadsTheRepositoryAndNotTheCache(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	source := folder(t)
	writeAll(t, source, tricky)
	made, err := e.BackUp(t.Context(), source, "run1")
	check(t, err)
	check(t, e.Verify(t.Context(), made.ID)) // Fills the cache.
	defer damage(t, packs(t, s, "p"))()
	if err := e.Verify(t.Context(), made.ID); !errors.Is(err, ErrFailed) {
		t.Fatalf("damage was hidden by the cache: %v", err)
	}
}

func TestCheckOfWhatIsNew(t *testing.T) {
	s, _ := created(t)
	e := open(t, s)
	source := folder(t)
	writeAll(t, source, tricky)
	big := make([]byte, 12<<20) // Kopia stores this in several parts.
	for i := range big {
		big[i] = byte(i * i >> 7 * 31)
	}
	writeAll(t, source, map[string]string{"big": string(big), "folder/  two\nlines  ": "odd name\n"})
	one, err := e.BackUp(t.Context(), source, "run1")
	check(t, err)
	oldData := packs(t, s, "p")

	// A backup in between puts the new files in two places, to damage one at a time.
	writeAll(t, source, map[string]string{"folder/new": "new and unlike anything else\n"})
	_, err = e.BackUp(t.Context(), source, "between")
	check(t, err)
	writeAll(t, source, map[string]string{"plain": "changed\n", "new/also\nodd": "another\n"})
	check(t, os.Symlink("plain", filepath.Join(source, "link")))
	two, err := e.BackUp(t.Context(), source, "run2")
	check(t, err)
	bothData := packs(t, s, "p")
	listings := packs(t, s, "q")
	aside := folder(t)
	writeAll(t, aside, map[string]string{"record": "stands for a record\n"})
	record, err := e.BackUp(t.Context(), aside, "run2")
	check(t, err)
	newData, recordData := without(bothData, oldData), without(packs(t, s, "p"), bothData)

	good := func(wantAll bool) {
		t.Helper()
		all, err := e.VerifyNew(t.Context(), one.ID, two.ID, record.ID)
		check(t, err)
		if all != wantAll {
			t.Fatalf("read back everything: %v", all)
		}
	}
	bad := func(what string) {
		t.Helper()
		if _, err := e.VerifyNew(t.Context(), one.ID, two.ID, record.ID); !errors.Is(err, ErrFailed) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	good(false)
	for what, paths := range map[string][]string{"new files": newData, "the record": recordData, "folder listings": listings} {
		undo := damage(t, paths)
		bad(what + " damaged")
		undo()
	}
	good(false)

	// Old data that is altered is only found by a full check. If it is gone, both
	// kinds notice.
	undo := damage(t, oldData)
	good(false)
	if err := e.Verify(t.Context(), two.ID, record.ID); !errors.Is(err, ErrFailed) {
		t.Fatalf("a full check missed damage: %v", err)
	}
	undo()
	away := oldData[0] + ".away"
	check(t, os.Rename(oldData[0], away))
	bad("old data missing")
	check(t, os.Rename(away, oldData[0]))

	// Many new files are named in several steps, or not at all.
	defer func(a, b int) { maxNew, maxNamed = a, b }(maxNew, maxNamed)
	maxNamed = 1
	good(false)
	if len(newData) < 2 {
		t.Fatal("the new files are all in one place")
	}
	for _, path := range newData {
		undo = damage(t, []string{path})
		bad("a new file damaged, whichever comes last")
		undo()
	}
	maxNew = 1
	good(true)

	// A listing that does not add up is not trusted.
	maxNew = 100
	list, err := e.list(t.Context())
	check(t, err)
	ids, sound, err := e.contents(t.Context(), list, two.ID)
	want := two.Files + two.Links - 1 // Two of the files hold the same text.
	if err != nil || !sound || len(ids) != want {
		t.Fatalf("%d contents, %v %v; want %d", len(ids), sound, err, want)
	}
	for i := range list {
		list[i].Root.Summary.Files++
	}
	if _, sound, err := e.contents(t.Context(), list, two.ID); err != nil || sound {
		t.Fatalf("%v %v", sound, err)
	}

	// Without the earlier backup there is nothing to compare with.
	if all, err := e.VerifyNew(t.Context(), strings.Repeat("a", 32), two.ID, record.ID); err != nil || !all {
		t.Fatalf("%v %v", all, err)
	}
	if _, err := e.VerifyNew(t.Context(), one.ID, "--all", record.ID); err == nil || errors.Is(err, ErrFailed) {
		t.Fatalf("an option passed as an identifier: %v", err)
	}
}
