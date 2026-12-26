package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/kopia"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/retention"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type observer struct {
	folder string
	e      drive.Enrollment
	see    func(folder string, o *recovery.DestinationObservation) error
}

func (o observer) Observe(ctx context.Context) (recovery.DestinationObservation, error) {
	out := recovery.DestinationObservation{ExpectedID: o.e.DestinationID, ObservedID: o.e.DestinationID, Mounted: true, External: true, Writable: true}
	if o.see != nil {
		if err := o.see(o.folder, &out); err != nil {
			return recovery.DestinationObservation{}, err
		}
	}
	return out, ctx.Err()
}

// bench is a computer, a drive and a settings file, all made up.
type bench struct {
	t        *testing.T
	c        Config
	file     string
	runtime  string
	see      func(folder string, o *recovery.DestinationObservation) error
	out, err bytes.Buffer
}

func newBench(t *testing.T) *bench {
	t.Helper()
	root := t.TempDir()
	b := &bench{t: t, file: filepath.Join(root, "settings.json")}
	var err error
	b.runtime, err = os.MkdirTemp("/dev/shm", "gc-app-test-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(b.runtime) })
	binary := os.Getenv("GC_TEST_KOPIA_BINARY")
	if binary == "" {
		binary = "/nonexistent/kopia"
	}
	b.c = Config{Version: 1, JobID: "synthetic-job", Computer: "synthetic", Source: filepath.Join(root, "private-source"),
		Repository: filepath.Join(root, "drive/repository"), Cache: filepath.Join(root, "drive/cache"), State: filepath.Join(root, "state/gc-backup"),
		Kopia: binary, PassphraseFile: filepath.Join(root, "passphrase"), MaxSeconds: 170, Attempts: 1, Accept: []fidelity.HazardKind{},
		Drive: drive.Enrollment{Version: 1, DestinationID: "drive1", FilesystemUUID: "11111111-2222-3333-4444-555555555555", FilesystemType: "ext4", HardwareID: strings.Repeat("0", 64)}}
	check(t, errors.Join(os.Mkdir(b.c.Source, 0o700), os.Mkdir(filepath.Join(root, "drive"), 0o700),
		os.WriteFile(b.c.PassphraseFile, []byte("synthetic passphrase for tests only\n"), 0o600),
		os.WriteFile(filepath.Join(b.c.Source, "private-name"), []byte("synthetic"), 0o600),
		os.WriteFile(filepath.Join(b.c.Source, "second"), []byte("synthetic two"), 0o640)))
	b.save()
	return b
}

func needsKopia(t *testing.T) *bench {
	t.Helper()
	if os.Getenv("GC_TEST_KOPIA_BINARY") == "" {
		t.Skip("requires explicitly supplied pinned Kopia executable")
	}
	return newBench(t)
}

func (b *bench) save() {
	b.t.Helper()
	text, err := json.Marshal(b.c)
	check(b.t, err)
	check(b.t, os.WriteFile(b.file, text, 0o600))
}

func (b *bench) runContext(ctx context.Context, arguments ...string) int {
	b.out.Reset()
	b.err.Reset()
	a := &App{Out: &b.out, Err: &b.err, Runtime: b.runtime, every: 10 * time.Millisecond, observer: func(folder string, e drive.Enrollment) job.Observer { return observer{folder, e, b.see} }}
	return a.Run(ctx, append(arguments[:1:1], append([]string{"--config", b.file}, arguments[1:]...)...))
}

// expect runs a command and checks its exit code and a part of what it says.
func (b *bench) expect(code int, says string, arguments ...string) {
	b.t.Helper()
	got := b.runContext(b.t.Context(), arguments...)
	said := b.out.String() + b.err.String()
	if got != code || !strings.Contains(said, says) {
		b.t.Fatalf("%v: exit %d, said %q; want %d and %q", arguments, got, said, code, says)
	}
	if strings.Contains(said, "private-") || strings.Contains(said, "synthetic passphrase") {
		b.t.Fatalf("%v: output names private things: %q", arguments, said)
	}
	if left, err := os.ReadDir(b.runtime); err != nil || len(left) != 0 {
		b.t.Fatalf("%v: left in memory: %v %v", arguments, left, err)
	}
}

func same(t *testing.T, a, b string) {
	t.Helper()
	want, err := fidelity.Capture(t.Context(), a)
	check(t, err)
	if left, err := fidelity.Compare(t.Context(), b, want); err != nil || len(left) != 0 {
		t.Fatalf("restored files differ: %v %v", left, err)
	}
}

func TestWholeLife(t *testing.T) {
	b := needsKopia(t)
	b.expect(Problem, "no good backup is known", "status")
	b.expect(Declined, "use create first", "run")
	b.expect(OK, "Repository created: ", "create")
	id := strings.Fields(b.out.String())[2]
	b.expect(Declined, "already has a repository", "create")
	b.expect(Problem, "no finished backup", "list")
	b.expect(OK, "Backup complete: 2 files, 22 bytes", "run")
	b.expect(OK, "GoreeCloud Backup OK", "status")
	first := filepath.Join(t.TempDir(), "first")
	b.expect(OK, "Restored and checked: 2 files", "recover", "--target", first)
	same(t, b.c.Source, first)
	b.expect(Problem, "already exists", "recover", "--target", first)

	check(t, os.WriteFile(filepath.Join(b.c.Source, "third"), nil, 0o600))
	b.expect(OK, "Backup complete: 3 files", "run")
	b.expect(OK, "", "list")
	lines := strings.Split(strings.TrimSpace(b.out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "3 files") || !strings.Contains(lines[1], "2 files") {
		t.Fatalf("list: %q", lines)
	}
	b.expect(OK, "", "list", "--limit", "1")
	if strings.Count(b.out.String(), "\n") != 1 {
		t.Fatalf("limit ignored: %q", b.out.String())
	}

	// The computer is lost. What remains is the drive, mounted read-only, the
	// passphrase and the identifier that create printed.
	b.c.State = filepath.Join(t.TempDir(), "new-computer")
	b.c.Computer = "replacement"
	b.c.Cache = filepath.Join(filepath.Dir(b.c.Repository), "not-there")
	b.save()
	b.see = func(_ string, o *recovery.DestinationObservation) error { o.Writable = false; return nil }
	readOnly := func(mode os.FileMode) {
		check(t, filepath.WalkDir(b.c.Repository, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				err = os.Chmod(path, mode)
			}
			return err
		}))
	}
	readOnly(0o500)
	t.Cleanup(func() { readOnly(0o700) })
	b.expect(Problem, "add --repository-id", "list")
	b.expect(Problem, "not the expected repository", "list", "--repository-id", "00aa")
	b.expect(OK, "2 files", "list", "--repository-id", id)
	b.expect(Usage, "choose a backup with --record", "recover", "--repository-id", id, "--target", filepath.Join(t.TempDir(), "x"))
	record := strings.Fields(b.out.String() + lines[0])[0]
	second := filepath.Join(t.TempDir(), "second")
	b.expect(OK, "Restored and checked: 3 files", "recover", "--repository-id", id, "--record", record, "--target", second)
	same(t, b.c.Source, second)
	b.expect(Declined, "use create first", "run")
}

func TestDriveProblemsAreRefusedAndRemembered(t *testing.T) {
	b := needsKopia(t)
	b.expect(OK, "", "create")
	b.expect(OK, "", "run")
	for name, see := range map[string]func(string, *recovery.DestinationObservation) error{
		"another drive": func(_ string, o *recovery.DestinationObservation) error { o.ObservedID = ""; return nil },
		"internal disk": func(_ string, o *recovery.DestinationObservation) error { o.External = false; return nil },
		"read-only":     func(_ string, o *recovery.DestinationObservation) error { o.Writable = false; return nil },
		"unknown":       func(string, *recovery.DestinationObservation) error { return errors.New("private-detail") },
		"cache elsewhere": func(folder string, o *recovery.DestinationObservation) error {
			o.External = folder != b.c.Cache
			return nil
		},
	} {
		b.see = see
		b.expect(Declined, "the enrolled drive is not there", "run")
		b.expect(Problem, "the enrolled drive is not there", "status")
		if name == "unknown" {
			continue
		}
	}
	b.see = nil
	b.expect(OK, "", "run")
	b.expect(OK, "OK", "status")
	if _, err := os.Stat(filepath.Join(b.c.State, causeFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("old problem kept after a good backup")
	}
}

func TestCreateLeavesNothingInTheWrongPlace(t *testing.T) {
	b := newBench(t)
	b.see = func(_ string, o *recovery.DestinationObservation) error { o.External = false; return nil }
	b.expect(Declined, "not on the enrolled drive", "create")
	if left, err := os.ReadDir(filepath.Dir(b.c.Repository)); err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v %v", left, err)
	}
	check(t, os.Remove(filepath.Dir(b.c.Repository)))
	b.expect(Declined, "is the drive connected?", "create")
	if _, err := os.Lstat(filepath.Dir(b.c.Repository)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("made the missing mount folder")
	}
}

func TestFailuresAreExplainedPrivately(t *testing.T) {
	b := needsKopia(t)
	b.expect(OK, "", "create")
	b.expect(OK, "", "run")
	good, err := os.ReadFile(filepath.Join(b.c.State, successFile))
	check(t, err)

	if os.Geteuid() != 0 {
		secret := filepath.Join(b.c.Source, "private-name")
		check(t, os.Chmod(secret, 0))
		b.expect(Declined, "part of the source cannot be read", "run")
		text, err := os.ReadFile(filepath.Join(b.c.State, causeFile))
		if err != nil || !strings.Contains(string(text), "private-name") {
			t.Fatalf("no detail for the owner: %q %v", text, err)
		}
		if info, err := os.Stat(filepath.Join(b.c.State, causeFile)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("details are not private")
		}
		check(t, os.Chmod(secret, 0o600))
	}
	check(t, syscall.Mkfifo(filepath.Join(b.c.Source, "pipe"), 0o600))
	b.expect(Declined, "cannot keep as it is", "run")
	b.expect(Problem, "cannot keep as it is", "status")
	check(t, os.Remove(filepath.Join(b.c.Source, "pipe")))

	// Another repository in the same place.
	pinned, err := os.ReadFile(filepath.Join(b.c.State, pinFile))
	check(t, err)
	check(t, writeJSON(b.c.State, pinFile, pin{1, strings.Repeat("a", 64)}))
	b.expect(Declined, "a different repository", "run")
	b.expect(Problem, "not the expected repository", "list")
	check(t, os.WriteFile(filepath.Join(b.c.State, pinFile), pinned, 0o600))

	check(t, os.WriteFile(b.c.PassphraseFile, []byte("a different synthetic passphrase\n"), 0o600))
	b.expect(Declined, "Kopia could not do its part", "run")
	check(t, os.WriteFile(b.c.PassphraseFile, []byte("synthetic passphrase for tests only\n"), 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code := b.runContext(ctx, "run"); code != Problem || !strings.Contains(b.err.String(), "stopped") {
		t.Fatalf("canceled: %d %q", code, b.err.String())
	}
	// None of this may replace the last good backup.
	if now, err := os.ReadFile(filepath.Join(b.c.State, successFile)); err != nil || !bytes.Equal(now, good) {
		t.Fatal("a failure changed the last good backup")
	}
	b.expect(OK, "", "run")
}

func TestPrune(t *testing.T) {
	b := needsKopia(t)
	b.expect(OK, "", "create")
	b.expect(Declined, "no retention section", "prune")
	b.c.Retention = &retention.Policy{Latest: 2, Daily: 1}
	b.save()
	b.expect(Declined, "no good backup is known", "prune")
	contents := func(text string) { check(t, os.WriteFile(filepath.Join(b.c.Source, "second"), []byte(text), 0o640)) }
	records := func() []string {
		t.Helper()
		b.expect(OK, "", "list")
		var ids []string
		for line := range strings.Lines(b.out.String()) {
			ids = append(ids, strings.Fields(line)[0])
		}
		return ids
	}
	code := func() string {
		t.Helper()
		b.expect(OK, "Nothing was removed. This cannot be undone.", "prune")
		fields := strings.Fields(b.out.String())
		return fields[len(fields)-1]
	}
	contents("one")
	b.expect(OK, "", "run")
	b.expect(OK, "Nothing to remove", "prune")
	for _, text := range []string{"two", "three", "four"} {
		contents(text)
		b.expect(OK, "", "run")
	}
	before := records()
	old := code()
	if !strings.Contains(b.out.String(), "Would remove 2:") {
		t.Fatalf("plan: %s", b.out.String())
	}
	b.expect(Declined, "code does not match", "prune", "--confirm", "000000000000")
	contents("five")
	b.expect(OK, "", "run")
	b.expect(Declined, "code does not match", "prune", "--confirm", old)
	if now := records(); len(now) != 5 || !slices.Equal(now[1:], before) {
		t.Fatalf("a refused removal changed something: %v", now)
	}

	// The drive must be right for this too.
	fresh := code()
	b.see = func(_ string, o *recovery.DestinationObservation) error { o.Writable = false; return nil }
	b.expect(Declined, "not on the enrolled drive", "prune", "--confirm", fresh)
	b.see = nil
	kept := records()[:2]
	b.expect(OK, "Removed 3 old backups and 0 leftovers. Kept 2.", "prune", "--confirm", fresh)
	if now := records(); !slices.Equal(now, kept) {
		t.Fatalf("left %v, want %v", now, kept)
	}
	b.expect(OK, "OK", "status")
	for i, text := range []string{"five", "four"} {
		target := filepath.Join(t.TempDir(), "restored")
		b.expect(OK, "Restored and checked", "recover", "--record", kept[i], "--target", target)
		if got, err := os.ReadFile(filepath.Join(target, "second")); err != nil || string(got) != text {
			t.Fatalf("backup %d holds %q: %v", i, got, err)
		}
	}
	packs := func() map[string]time.Time {
		t.Helper()
		found := map[string]time.Time{}
		check(t, filepath.WalkDir(filepath.Join(b.c.Repository, "p"), func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			info, err := d.Info()
			found[path] = info.ModTime()
			return err
		}))
		return found
	}
	earlier := packs()
	contents("six")
	b.expect(OK, "", "run") // Backups go on as before.

	// Damage the files of the newest backup, but not its record. The older
	// backups are now all that is left.
	fresh = code()
	var first string
	all := packs()
	for path, at := range all {
		if _, ok := earlier[path]; !ok && (first == "" || at.Before(all[first])) {
			first = path
		}
	}
	text, err := os.ReadFile(first)
	check(t, err)
	for i := range text {
		text[i] ^= 1
	}
	check(t, errors.Join(os.Chmod(first, 0o600), os.WriteFile(first, text, 0o600)))
	check(t, os.RemoveAll(filepath.Join(b.c.Cache, "kopia")))
	b.expect(Problem, "nothing was removed", "prune", "--confirm", fresh)
	settings, staging, err := (&App{Runtime: b.runtime}).kopia(b.c, true)
	check(t, err)
	defer os.RemoveAll(staging)
	e, err := kopia.Open(t.Context(), settings)
	check(t, err)
	defer e.Close()
	if found, err := e.Snapshots(t.Context()); err != nil || len(found) != 6 {
		t.Fatalf("%d snapshots left of 6: %v", len(found), err)
	}
}

func TestFoldersOfKilledCommandsAreRemoved(t *testing.T) {
	root := t.TempDir()
	make := func(name string, age time.Duration) string {
		t.Helper()
		path := filepath.Join(root, name)
		check(t, os.MkdirAll(filepath.Join(path, "cache"), 0o700))
		check(t, os.Chtimes(path, time.Time{}, time.Now().Add(-age)))
		return path
	}
	killed, fresh, other := make("gc-backup-1", time.Hour), make("gc-backup-2", time.Second), make("gc-interim-backup", time.Hour)
	running := &App{Runtime: root}
	used, err := running.private()
	check(t, err)
	check(t, os.Chtimes(used, time.Time{}, time.Now().Add(-time.Hour)))
	mine, err := (&App{Runtime: root}).private()
	check(t, err)
	for path, stays := range map[string]bool{killed: false, fresh: true, other: true, used: true, mine: true} {
		if _, err := os.Stat(path); (err == nil) != stays {
			t.Errorf("%s: %v", filepath.Base(path), err)
		}
	}
	runtime.KeepAlive(running)
	if _, err := (&App{Runtime: filepath.Join(root, "missing")}).private(); err == nil {
		t.Error("made without a folder in memory")
	}
}

func TestStatus(t *testing.T) {
	b := newBench(t)
	check(t, os.MkdirAll(b.c.State, 0o700))
	now := time.Now().UTC()
	put := func(name string, r job.Result) { t.Helper(); check(t, writeJSON(b.c.State, name, r)) }
	done := job.Result{Version: 1, State: job.Succeeded, Started: now, Finished: now, Files: 2, Bytes: 1_500_000}
	put(successFile, done)
	put(attemptFile, done)
	b.expect(OK, "2 files, 1.5 MB", "status")

	old := done
	old.Finished = now.Add(-27 * time.Hour)
	put(successFile, old)
	b.expect(Problem, "the last good backup is from", "status")
	b.expect(OK, "OK", "status", "--max-age", "48h")
	old.Finished = now.Add(2 * time.Hour)
	put(successFile, old)
	b.expect(Problem, "the last good backup is from", "status") // The clock is wrong.
	put(successFile, done)

	put(attemptFile, job.Result{Version: 1, State: inProgress, Started: now})
	b.expect(Problem, "was interrupted", "status")
	lock, err := os.Create(filepath.Join(b.c.State, "lock"))
	check(t, err)
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	b.expect(OK, "A backup is running", "status")
	check(t, lock.Close())

	put(attemptFile, job.Result{Version: 1, State: job.Failed, Reason: job.IncompleteBackup, Started: now})
	b.expect(Problem, "does not hold everything", "status")
	check(t, os.WriteFile(filepath.Join(b.c.State, attemptFile), []byte("{"), 0o600))
	b.expect(Problem, "cannot be read", "status")
}

func TestSettingsAndArguments(t *testing.T) {
	b := newBench(t)
	good := b.c
	for name, edit := range map[string]func(*Config){
		"version":                 func(c *Config) { c.Version = 2 },
		"relative source":         func(c *Config) { c.Source = "home" },
		"unclean path":            func(c *Config) { c.Repository += "/../x" },
		"repository in source":    func(c *Config) { c.Repository = c.Source + "/backup" },
		"source in repository":    func(c *Config) { c.Source = c.Repository + "/x" },
		"state in source":         func(c *Config) { c.State = c.Source + "/state" },
		"no drive":                func(c *Config) { c.Drive = drive.Enrollment{} },
		"keeps too little":        func(c *Config) { c.Retention = &retention.Policy{Latest: 1} },
		"no time limit":           func(c *Config) { c.MaxSeconds = 0 },
		"accepts colliding names": func(c *Config) { c.Accept = []fidelity.HazardKind{fidelity.NameEncoding} },
	} {
		b.c = good
		edit(&b.c)
		b.save()
		if code := b.runContext(t.Context(), "run"); code != Usage {
			t.Errorf("%s: exit %d", name, code)
		}
	}
	b.c = good
	b.save()
	text, err := os.ReadFile(b.file)
	check(t, err)
	check(t, os.WriteFile(b.file, bytes.Replace(text, []byte(`"attempts"`), []byte(`"atempts":1,"attempts"`), 1), 0o600))
	b.expect(Usage, "atempts", "status")
	b.save()
	check(t, os.Chmod(b.file, 0o620))
	b.expect(Usage, "changed by others", "status")
	check(t, os.Chmod(b.file, 0o600))

	b.expect(Usage, "full path", "recover", "--target", "relative")
	for _, bad := range [][]string{{"status", "--target", "/x"}, {"run", "--max-age", "1h"}, {"run", "extra"}, {"list", "--limit", "0"}, {"status", "--max-age", "0s"}, {"delete"}} {
		b.expect(Usage, "gc-backup:", bad...)
	}
	a := &App{Out: &b.out, Err: &b.err}
	if a.Run(t.Context(), nil) != Usage || a.Run(t.Context(), []string{"identify", "--folder", "/x", "--config", "/y"}) != Usage {
		t.Error("bad arguments accepted")
	}
}

func TestInside(t *testing.T) {
	for _, x := range []struct {
		path, folder string
		want         bool
	}{{"/a/b", "/a", true}, {"/a", "/a", true}, {"/ab", "/a", false}, {"/a", "/", true}, {"/a", "/a/b", false}} {
		if got := inside(x.path, x.folder); got != x.want {
			t.Errorf("%v: %v", x, got)
		}
	}
}

func TestWhenEverythingIsReadBack(t *testing.T) {
	b := newBench(t)
	now := time.Now().UTC()
	of := b.c.parts()[0]
	check(t, os.MkdirAll(of.state, 0o700))
	sound := job.Result{Version: 1, State: job.Succeeded, TreeSnapshot: "tree1", LastFullCheck: now.Add(-3 * 24 * time.Hour)}
	light := func(days int, before job.Reason, change func(*job.Result)) bool {
		t.Helper()
		last := sound
		if change != nil {
			change(&last)
		}
		check(t, writeJSON(of.state, successFile, last))
		b.c.FullCheckDays = days
		got := b.c.checked(of, job.Result{Reason: before}, now)
		if got != nil && (got.TreeSnapshot != last.TreeSnapshot || !got.FullCheck.Equal(last.LastFullCheck)) {
			t.Fatalf("%+v", got)
		}
		return got != nil
	}
	if !light(7, "", nil) || !light(4, job.WrongDestination, nil) {
		t.Fatal("read everything back without need")
	}
	since := func(d time.Duration) func(*job.Result) {
		return func(r *job.Result) { r.LastFullCheck = now.Add(-d) }
	}
	for name, got := range map[string]bool{
		"not set":              light(0, "", nil),
		"due":                  light(3, "", nil),
		"due a little earlier": light(7, "", since(7*24*time.Hour-time.Hour)),
		"last check failed":    light(7, job.VerificationFailed, nil),
		"never":                light(7, "", func(r *job.Result) { r.LastFullCheck = time.Time{} }),
		"in the future":        light(7, "", since(-time.Hour)),
		"older version":        light(7, "", func(r *job.Result) { r.TreeSnapshot = "" }),
		"not a good backup":    light(7, "", func(r *job.Result) { r.State = job.Failed }),
	} {
		if got {
			t.Errorf("%s: only new data would be read back", name)
		}
	}
	for days, valid := range map[int]bool{-1: false, 0: true, 31: true, 32: false} {
		b.c.FullCheckDays = days
		b.save()
		if _, err := loadConfig(b.file); (err == nil) != valid {
			t.Errorf("full_check_days %d: %v", days, err)
		}
	}
	b.c.FullCheckDays = 7
	check(t, os.Remove(filepath.Join(of.state, successFile)))
	if b.c.checked(of, job.Result{}, now) != nil {
		t.Error("nothing to compare with")
	}
}

func TestLighterCheck(t *testing.T) {
	b := needsKopia(t)
	b.c.FullCheckDays = 7
	b.save()
	b.expect(OK, "Repository created", "create")
	b.expect(OK, "Backup complete", "run")
	if strings.Contains(b.out.String(), "Read back") {
		t.Fatalf("the first check was not full: %s", b.out.String())
	}
	b.expect(OK, "Read back what is new; all data last on ", "run")
	b.expect(OK, "Read back what is new; all data last on ", "status")

	state := b.c.parts()[0].state
	var last job.Result
	check(t, readJSON(state, successFile, &last))
	last.LastFullCheck = last.LastFullCheck.Add(-8 * 24 * time.Hour)
	check(t, writeJSON(state, successFile, last))
	b.expect(OK, "Backup complete", "run")
	check(t, readJSON(state, successFile, &last))
	if !last.FullCheck || time.Since(last.LastFullCheck) > time.Hour || strings.Contains(b.out.String(), "Read back") {
		t.Fatalf("%+v %s", last, b.out.String())
	}
}

func TestASocketDoesNotStopABackup(t *testing.T) {
	b := needsKopia(t)
	b.expect(OK, "Repository created", "create")
	// Not net.Listen, which only allows short paths.
	check(t, syscall.Mknod(filepath.Join(b.c.Source, "s"), syscall.S_IFSOCK|0o600, 0))
	b.expect(OK, "Backup complete: 2 files", "run")
	if !strings.Contains(b.out.String(), "Left out 1 sockets, which hold no data.") {
		t.Fatalf("said %q", b.out.String())
	}
	target := filepath.Join(t.TempDir(), "restored")
	b.expect(OK, "Restored and checked: 2 files", "recover", "--target", target)
	if _, err := os.Lstat(filepath.Join(target, "s")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("something was restored in its place: %v", err)
	}
}

func TestALostConnectionDoesNotCostABackup(t *testing.T) {
	b := needsKopia(t)
	b.expect(OK, "Repository created", "create")
	looks, lost := 0, 0
	b.see = func(_ string, o *recovery.DestinationObservation) error {
		if looks++; looks == lost {
			o.Mounted = false
		}
		return nil
	}
	b.expect(OK, "Backup complete", "run")
	if strings.Contains(b.out.String(), "failed") {
		t.Fatalf("said %q", b.out.String())
	}
	looks, lost = 0, looks // Gone the last time that it is looked for.
	b.expect(OK, "It passed its check only after 1 failed", "run")
	b.expect(OK, "It passed its check only after 1 failed", "status")
}
