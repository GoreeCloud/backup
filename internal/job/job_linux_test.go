package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/recovery"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fakeEngine keeps plain folder copies and, like Kopia, silently loses extended
// attributes and named pipes. Hooks inject faults at each step.
type fakeEngine struct {
	store      string
	repository string
	backUps    int
	restored   []string
	onBackUp   func(n int, folder string) (skipID bool, err error)
	onVerify   func() error
	misses     func(*Stored) // Makes the snapshot hold something else.
	checkedNew []string      // What VerifyNew was asked for.
	allAnyway  bool          // VerifyNew cannot tell new files apart.
}

func (e *fakeEngine) VerifyNew(ctx context.Context, known, tree, record string) (bool, error) {
	e.checkedNew = []string{known, tree, record}
	return e.allAnyway, e.Verify(ctx, tree, record)
}

func (e *fakeEngine) Revision() string { return strings.Repeat("a", 40) }

func (e *fakeEngine) RepositoryID(ctx context.Context) (string, error) {
	return e.repository, ctx.Err()
}

func (e *fakeEngine) BackUp(ctx context.Context, folder, _ string) (Stored, error) {
	e.backUps++
	id := fmt.Sprintf("snap%d", e.backUps)
	if err := copyTree(folder, filepath.Join(e.store, id)); err != nil {
		return Stored{}, err
	}
	if e.onBackUp != nil {
		if skip, err := e.onBackUp(e.backUps, folder); skip || err != nil {
			return Stored{}, err
		}
	}
	held := Stored{ID: id}
	err := filepath.WalkDir(filepath.Join(e.store, id), func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		switch {
		case err != nil:
			return err
		case d.IsDir():
			held.Folders++
		case d.Type().IsRegular():
			held.Files++
			held.Bytes += info.Size()
		case d.Type()&os.ModeSymlink != 0:
			held.Links++
		}
		return nil
	})
	if e.misses != nil {
		e.misses(&held)
	}
	return held, errors.Join(err, ctx.Err())
}

func (e *fakeEngine) Verify(ctx context.Context, snapshots ...string) error {
	if e.onVerify != nil {
		if err := e.onVerify(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (e *fakeEngine) TopNames(_ context.Context, snapshot string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(e.store, snapshot))
	var names []string
	for _, x := range entries {
		names = append(names, x.Name())
	}
	return names, err
}

func (e *fakeEngine) Restore(ctx context.Context, snapshot, target string) error {
	e.restored = append(e.restored, snapshot)
	return copyTree(filepath.Join(e.store, snapshot), target)
}

func copyTree(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		if err := os.Mkdir(to, 0o700); err != nil {
			return err
		}
		children, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, c := range children {
			if err := copyTree(filepath.Join(from, c.Name()), filepath.Join(to, c.Name())); err != nil {
				return err
			}
		}
	case info.Mode().IsRegular():
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			return err
		}
	case info.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(link, to)
	default:
		return nil
	}
	return errors.Join(os.Chmod(to, info.Mode().Perm()), os.Chtimes(to, info.ModTime(), info.ModTime()))
}

type fakeDrive struct {
	calls int
	see   func(call int) (recovery.DestinationObservation, error)
}

func (d *fakeDrive) Observe(context.Context) (recovery.DestinationObservation, error) {
	d.calls++
	if d.see != nil {
		return d.see(d.calls)
	}
	return good, nil
}

var good = recovery.DestinationObservation{ExpectedID: "drive1", ObservedID: "drive1", Mounted: true, External: true, Writable: true}

type fixture struct {
	Runner
	engine *fakeEngine
	drive  *fakeDrive
	spec   Spec
	source string
}

func setUp(t *testing.T) *fixture {
	t.Helper()
	staging, err := os.MkdirTemp("/dev/shm", "gc-job-test-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(staging) })
	source := filepath.Join(t.TempDir(), "private-source-name")
	check(t, os.MkdirAll(filepath.Join(source, "folder"), 0o700))
	check(t, os.WriteFile(filepath.Join(source, "folder", "private-file-name"), []byte("synthetic"), 0o600))
	check(t, os.WriteFile(filepath.Join(source, "other"), []byte("synthetic two"), 0o640))
	check(t, os.Symlink("other", filepath.Join(source, "link")))
	if err := syscall.Setxattr(filepath.Join(source, "other"), "user.label", []byte("kept"), 0); err != nil {
		t.Skip("file system has no extended attributes")
	}
	engine := &fakeEngine{store: t.TempDir(), repository: "repo1"}
	drive := &fakeDrive{}
	return &fixture{Runner{Engine: engine, Destination: drive, Staging: staging}, engine, drive,
		Spec{Version: 1, JobID: "job1", DestinationID: "drive1", RepositoryID: "repo1", MaxSeconds: 60, Attempts: 1}, source}
}

// expect runs the job and checks the outcome rules that hold for every failure.
func (f *fixture) expect(t *testing.T, ctx context.Context, state State, reason Reason) Result {
	t.Helper()
	got, err := f.Run(ctx, f.spec, f.source)
	if got.State != state || got.Reason != reason {
		t.Fatalf("got %s %q (%v), want %s %q", got.State, got.Reason, errors.Unwrap(err), state, reason)
	}
	var failure *Failure
	if state == Succeeded {
		check(t, err)
	} else if !errors.As(err, &failure) || got.RecordSnapshot != "" {
		t.Fatalf("a failed run offers something to restore: %+v", got)
	}
	if state == Refused && (f.engine.backUps != 0 || len(got.Unfinished) != 0) {
		t.Fatal("a refused run wrote to the repository")
	}
	b, jsonErr := json.Marshal(got)
	check(t, jsonErr)
	message := string(b)
	if err != nil {
		message += err.Error()
	}
	if strings.Contains(message, "private") || strings.Contains(message, "/") {
		t.Fatalf("result names files: %s", message)
	}
	if left, err := os.ReadDir(f.Staging); err == nil && len(left) != 0 {
		t.Fatal("private record left in staging")
	}
	return got
}

func TestBackUpAndRecover(t *testing.T) {
	f := setUp(t)
	ctx := context.Background()
	got := f.expect(t, ctx, Succeeded, "")
	if got.Files != 2 || got.Bytes != 22 || got.Attempts != 1 || len(got.Unfinished) != 0 || got.RecordSnapshot != "snap2" {
		t.Fatalf("unexpected result: %+v", got)
	}
	want, err := fidelity.Capture(ctx, f.source)
	check(t, err)
	target := filepath.Join(t.TempDir(), "restored")
	out, err := f.Recover(ctx, "repo1", got.RecordSnapshot, target)
	check(t, err)
	if out.AttributesRestored != 1 || out.Files != 2 {
		t.Fatalf("unexpected recovery: %+v", out)
	}
	if left, err := fidelity.Compare(ctx, target, want); err != nil || len(left) != 0 {
		t.Fatalf("recovered tree differs: %v %v", left, err)
	}
	if _, err := os.Lstat(target + ".unproven"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unproven copy left after success")
	}
	if _, err := out.Passport(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestRefusedBeforeWriting(t *testing.T) {
	saw := func(edit func(*recovery.DestinationObservation)) func(*testing.T, *fixture) {
		return func(_ *testing.T, f *fixture) {
			f.drive.see = func(int) (recovery.DestinationObservation, error) { o := good; edit(&o); return o, nil }
		}
	}
	for name, tc := range map[string]struct {
		reason Reason
		edit   func(*testing.T, *fixture)
	}{
		"other drive":     {WrongDestination, saw(func(o *recovery.DestinationObservation) { o.ObservedID = "drive2" })},
		"not mounted":     {WrongDestination, saw(func(o *recovery.DestinationObservation) { o.Mounted = false })},
		"internal disk":   {WrongDestination, saw(func(o *recovery.DestinationObservation) { o.External = false })},
		"read-only drive": {WrongDestination, saw(func(o *recovery.DestinationObservation) { o.Writable = false })},
		"observer mix-up": {WrongDestination, saw(func(o *recovery.DestinationObservation) { o.ExpectedID, o.ObservedID = "drive2", "drive2" })},
		"cannot observe": {WrongDestination, func(_ *testing.T, f *fixture) {
			f.drive.see = func(int) (recovery.DestinationObservation, error) { return good, errors.New("x") }
		}},
		"other repository": {WrongRepository, func(_ *testing.T, f *fixture) { f.engine.repository = "repo2" }},
		"shared staging":   {UnsafeStaging, func(t *testing.T, f *fixture) { check(t, os.Chmod(f.Staging, 0o755)) }},
		"no staging":       {UnsafeStaging, func(_ *testing.T, f *fixture) { f.Staging += "-missing" }},
		"staging on disk": {UnsafeStaging, func(t *testing.T, f *fixture) {
			// The temporary folder may itself be in memory, so also try here.
			for _, parent := range []string{"", "."} {
				folder, err := os.MkdirTemp(parent, "staging-")
				check(t, err)
				t.Cleanup(func() { os.RemoveAll(folder) })
				var fs syscall.Statfs_t
				check(t, syscall.Statfs(folder, &fs))
				if fs.Type != 0x01021994 {
					f.Staging = folder
					return
				}
			}
			t.Skip("no folder on disk available")
		}},
		"named pipe": {LossNotAccepted, func(t *testing.T, f *fixture) { check(t, syscall.Mkfifo(filepath.Join(f.source, "pipe"), 0o600)) }},
		"hard link": {LossNotAccepted, func(t *testing.T, f *fixture) {
			check(t, os.Link(filepath.Join(f.source, "other"), filepath.Join(f.source, "twin")))
			f.spec.Accept = []fidelity.HazardKind{fidelity.SpecialFile} // Accepting one kind is not accepting all.
		}},
		"invalid name": {LossNotAccepted, func(t *testing.T, f *fixture) {
			check(t, os.WriteFile(filepath.Join(f.source, "caf\xe9"), nil, 0o600))
			f.spec.Accept = slices.Clone(acceptable)
		}},
		"missing source": {SourceUnreadable, func(_ *testing.T, f *fixture) { f.source += "-missing" }},
		"linked source": {SourceUnreadable, func(t *testing.T, f *fixture) {
			link := filepath.Join(t.TempDir(), "link")
			check(t, os.Symlink(f.source, link))
			f.source = link
		}},
		"invalid job": {InvalidJob, func(_ *testing.T, f *fixture) { f.spec.JobID = "/private/path" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := setUp(t)
			tc.edit(t, f)
			f.expect(t, context.Background(), Refused, tc.reason)
		})
	}
}

func TestFailuresAfterWriting(t *testing.T) {
	broken := errors.New("private-file-name: input/output error")
	for name, tc := range map[string]struct {
		reason     Reason
		unfinished int
		edit       func(*fixture)
	}{
		"first backup fails": {EngineFailed, 0, func(f *fixture) {
			f.engine.onBackUp = func(int, string) (bool, error) { return false, broken }
		}},
		"record backup fails": {EngineFailed, 1, func(f *fixture) {
			f.engine.onBackUp = func(n int, _ string) (bool, error) {
				if n == 2 {
					return false, broken
				}
				return false, nil
			}
		}},
		"a file was left out":   {IncompleteBackup, 1, func(f *fixture) { f.engine.misses = func(s *Stored) { s.Files-- } }},
		"a folder was left out": {IncompleteBackup, 1, func(f *fixture) { f.engine.misses = func(s *Stored) { s.Folders-- } }},
		"a link was left out":   {IncompleteBackup, 1, func(f *fixture) { f.engine.misses = func(s *Stored) { s.Links-- } }},
		"a file was cut short":  {IncompleteBackup, 1, func(f *fixture) { f.engine.misses = func(s *Stored) { s.Bytes-- } }},
		"part of the record was left out": {IncompleteBackup, 2, func(f *fixture) {
			f.engine.misses = func(s *Stored) {
				if s.ID == "snap2" {
					s.Files--
				}
			}
		}},
		"no identifier": {EngineFailed, 0, func(f *fixture) {
			f.engine.onBackUp = func(int, string) (bool, error) { return true, nil }
		}},
		"verification fails": {VerificationFailed, 2, func(f *fixture) { f.engine.onVerify = func() error { return broken } }},
		"drive swapped during backup": {WrongDestination, 1, func(f *fixture) {
			f.drive.see = func(call int) (recovery.DestinationObservation, error) {
				o := good
				o.Mounted = call == 1
				return o, nil
			}
		}},
		"drive removed at the end": {WrongDestination, 2, func(f *fixture) {
			f.drive.see = func(call int) (recovery.DestinationObservation, error) {
				o := good
				o.Mounted = call < 3
				return o, nil
			}
		}},
		"repository replaced": {WrongRepository, 1, func(f *fixture) {
			f.engine.onBackUp = func(int, string) (bool, error) { f.engine.repository = "repo2"; return false, nil }
		}},
		"source changed": {SourceChanged, 1, func(f *fixture) {
			f.engine.onBackUp = func(int, string) (bool, error) {
				return false, os.WriteFile(filepath.Join(f.source, "late"), nil, 0o600)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := setUp(t)
			tc.edit(f)
			if got := f.expect(t, context.Background(), Failed, tc.reason); len(got.Unfinished) != tc.unfinished {
				t.Fatalf("unfinished snapshots: %v", got.Unfinished)
			}
		})
	}
}

func TestFilesAreNeverLoadedToFindARecord(t *testing.T) {
	f := setUp(t)
	made := f.expect(t, context.Background(), Succeeded, "")
	var failure *Failure
	if _, err := f.Describe(context.Background(), "repo1", "snap1"); !errors.As(err, &failure) || failure.Reason != InvalidRecord {
		t.Fatalf("files taken for a record: %v", err)
	}
	if len(f.engine.restored) != 0 {
		t.Fatal("the files were restored to memory")
	}
	info, err := f.Describe(context.Background(), "repo1", made.RecordSnapshot)
	if err != nil || info.TreeSnapshot != "snap1" || info.JobID != "job1" || info.Files != 2 {
		t.Fatalf("%+v %v", info, err)
	}
	if _, err := f.Describe(context.Background(), "repo2", made.RecordSnapshot); err == nil {
		t.Fatal("record accepted for another repository")
	}
}

func TestRetriesOnlyAChangingSource(t *testing.T) {
	f := setUp(t)
	f.spec.Attempts = 3
	f.engine.onBackUp = func(n int, _ string) (bool, error) {
		if n == 1 {
			return false, os.WriteFile(filepath.Join(f.source, "late"), []byte("x"), 0o600)
		}
		return false, nil
	}
	got := f.expect(t, context.Background(), Succeeded, "")
	if got.Attempts != 2 || got.Files != 3 || !slices.Equal(got.Unfinished, []string{"snap1"}) || got.RecordSnapshot != "snap3" {
		t.Fatalf("unexpected result: %+v", got)
	}

	f = setUp(t)
	f.spec.Attempts = 3
	f.engine.onBackUp = func(int, string) (bool, error) { return false, errors.New("x") }
	if got := f.expect(t, context.Background(), Failed, EngineFailed); got.Attempts != 1 {
		t.Fatalf("retried an engine failure %d times", got.Attempts)
	}
}

func TestStopAndTimeLimit(t *testing.T) {
	f := setUp(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.engine.onBackUp = func(int, string) (bool, error) { cancel(); return false, nil }
	f.expect(t, ctx, Canceled, Stopped)

	f = setUp(t)
	f.spec.MaxSeconds = 1
	f.engine.onVerify = func() error { time.Sleep(1100 * time.Millisecond); return nil }
	f.expect(t, context.Background(), Failed, TimedOut)
}

func TestRecoveryRefusals(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		reason   Reason
		unproven bool
		edit     func(t *testing.T, f *fixture, repository, record, target *string)
	}{
		"altered content": {RestoreMismatch, true, func(t *testing.T, f *fixture, _, _, _ *string) {
			path := filepath.Join(f.engine.store, "snap1", "other")
			info, err := os.Stat(path)
			check(t, err)
			check(t, os.WriteFile(path, []byte("synthetic TWO"), 0o600))
			check(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
		}},
		"missing file": {RestoreMismatch, true, func(t *testing.T, f *fixture, _, _, _ *string) {
			check(t, os.Remove(filepath.Join(f.engine.store, "snap1", "folder", "private-file-name")))
		}},
		"extra file": {RestoreMismatch, true, func(t *testing.T, f *fixture, _, _, _ *string) {
			check(t, os.WriteFile(filepath.Join(f.engine.store, "snap1", "folder", "extra"), nil, 0o600))
		}},
		"tree instead of record": {InvalidRecord, false, func(_ *testing.T, _ *fixture, _, record, _ *string) { *record = "snap1" }},
		"record from another run": {InvalidRecord, false, func(t *testing.T, f *fixture, _, record, _ *string) {
			check(t, os.WriteFile(filepath.Join(f.source, "later"), nil, 0o600))
			second, err := f.Run(ctx, f.spec, f.source)
			check(t, err)
			b, err := os.ReadFile(filepath.Join(f.engine.store, second.RecordSnapshot, recordName))
			check(t, err)
			check(t, os.WriteFile(filepath.Join(f.engine.store, *record, recordName), b, 0o600))
		}},
		"other repository": {WrongRepository, false, func(_ *testing.T, _ *fixture, repository, _, _ *string) { *repository = "repo2" }},
		"unknown snapshot": {EngineFailed, false, func(_ *testing.T, _ *fixture, _, record, _ *string) { *record = "snap9" }},
		"target exists": {TargetExists, false, func(t *testing.T, _ *fixture, _, _, target *string) {
			check(t, os.WriteFile(*target, []byte("keep"), 0o600))
		}},
		"earlier attempt left": {TargetExists, true, func(t *testing.T, _ *fixture, _, _, target *string) {
			check(t, os.Mkdir(*target+".unproven", 0o700))
		}},
		"relative target": {InvalidJob, false, func(_ *testing.T, _ *fixture, _, _, target *string) { *target = "restored" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := setUp(t)
			made := f.expect(t, ctx, Succeeded, "")
			repository, record, target := "repo1", made.RecordSnapshot, filepath.Join(t.TempDir(), "restored")
			tc.edit(t, f, &repository, &record, &target)
			before, _ := os.ReadFile(target)
			out, err := f.Recover(ctx, repository, record, target)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Reason != tc.reason || out.RecordSnapshot != "" {
				t.Fatalf("got %+v %v (%v)", out, err, errors.Unwrap(err))
			}
			if after, err := os.ReadFile(target); err == nil && string(after) != string(before) || err != nil && before != nil {
				t.Fatal("something was changed at the target")
			}
			if info, err := os.Lstat(target); err == nil && info.IsDir() {
				t.Fatal("unproven files reached the target")
			}
			if _, err := os.Lstat(target + ".unproven"); (err == nil) != tc.unproven {
				t.Fatalf("unproven copy: %v", err)
			}
		})
	}
}

func TestAcceptedLossesAreCountedAndKeptOutOfPassports(t *testing.T) {
	f := setUp(t)
	ctx := context.Background()
	check(t, syscall.Mkfifo(filepath.Join(f.source, "pipe"), 0o600))
	check(t, os.Link(filepath.Join(f.source, "other"), filepath.Join(f.source, "twin")))
	f.spec.Accept = []fidelity.HazardKind{fidelity.SpecialFile, fidelity.HardLink}
	got := f.expect(t, ctx, Succeeded, "")
	if got.Hazards[fidelity.SpecialFile] != 1 || got.Hazards[fidelity.HardLink] != 2 {
		t.Fatalf("hazards: %v", got.Hazards)
	}
	target := filepath.Join(t.TempDir(), "restored")
	out, err := f.Recover(ctx, "repo1", got.RecordSnapshot, target)
	check(t, err)
	if out.Losses[fidelity.SpecialFile] != 1 || out.Losses[fidelity.HardLink] != 2 {
		t.Fatalf("losses: %v", out.Losses)
	}
	if _, err := out.Passport(time.Now()); err == nil {
		t.Fatal("passport hides accepted losses")
	}
}

func TestSpecDocuments(t *testing.T) {
	const doc = `{"version":1,"job_id":"job1","destination_id":"d","repository_id":"r","max_seconds":60,"attempts":1,"accept":["hard-link"]}`
	if s, err := DecodeSpec([]byte(doc)); err != nil || s.Accept[0] != fidelity.HardLink {
		t.Fatalf("%+v %v", s, err)
	}
	for name, edit := range map[string][2]string{
		"unknown setting":   {`"attempts"`, `"atempts":1,"attempts"`},
		"future version":    {`"version":1`, `"version":2`},
		"path as id":        {`"job1"`, `"/home/x"`},
		"no destination":    {`"d"`, `""`},
		"no time limit":     {`:60`, `:0`},
		"endless attempts":  {`"attempts":1`, `"attempts":1000`},
		"accept bad names":  {`hard-link`, `name-encoding`},
		"accept unknown":    {`hard-link`, `everything`},
		"accept duplicates": {`"hard-link"`, `"hard-link","hard-link"`},
		"trailing":          {`"]}`, `"]}{}`},
	} {
		if _, err := DecodeSpec([]byte(strings.Replace(doc, edit[0], edit[1], 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckedAgain(t *testing.T) {
	broken := errors.New("broken")
	fails := func(f *fixture, times int) *int {
		calls := new(int)
		f.engine.onVerify = func() error {
			if *calls++; *calls <= times {
				return broken
			}
			return nil
		}
		return calls
	}
	f := setUp(t)
	f.CheckAgain = []time.Duration{time.Millisecond, time.Millisecond}
	calls := fails(f, 2)
	got := f.expect(t, context.Background(), Succeeded, "")
	if *calls != 3 || got.ChecksFailed != 2 || !got.FullCheck || f.engine.backUps != 2 || len(got.Unfinished) != 0 {
		t.Fatalf("%d checks, %+v", *calls, got)
	}

	// One good check is enough.
	f = setUp(t)
	f.CheckAgain = []time.Duration{time.Millisecond, time.Millisecond}
	calls = fails(f, 0)
	if got := f.expect(t, context.Background(), Succeeded, ""); *calls != 1 || got.ChecksFailed != 0 {
		t.Fatalf("%d checks, %+v", *calls, got)
	}

	// Real damage is still damage after the last check.
	f = setUp(t)
	f.CheckAgain = []time.Duration{time.Millisecond, time.Millisecond}
	calls = fails(f, 99)
	f.expect(t, context.Background(), Failed, VerificationFailed)
	if *calls != 3 {
		t.Fatalf("%d checks", *calls)
	}

	// The drive is gone for a moment at the very end: everything is read again.
	f = setUp(t)
	f.CheckAgain = []time.Duration{time.Millisecond}
	calls = fails(f, 0)
	f.drive.see = func(call int) (recovery.DestinationObservation, error) {
		if call == 3 {
			return recovery.DestinationObservation{}, broken
		}
		return good, nil
	}
	if got := f.expect(t, context.Background(), Succeeded, ""); *calls != 2 || got.ChecksFailed != 1 {
		t.Fatalf("%d checks, %+v", *calls, got)
	}

	// A stop does not have to wait.
	f = setUp(t)
	f.CheckAgain = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	f.engine.onVerify = func() error { cancel(); return broken }
	f.expect(t, ctx, Canceled, Stopped)
}
