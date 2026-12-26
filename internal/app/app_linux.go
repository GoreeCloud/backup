// Package app is the gc-backup command. It connects the drive check, the Kopia
// repository and the job rules, and keeps a small private history for status.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/kopia"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/retention"
	"github.com/GoreeCloud/backup/internal/strictjson"
	"github.com/GoreeCloud/backup/internal/vouch"
)

// Exit codes, so that a scheduler can tell the outcomes apart.
const (
	OK       = 0
	Problem  = 1 // Something was attempted and failed, or status has a warning.
	Usage    = 2
	Declined = 3 // A rule stopped the command before it wrote anything.
)

const usage = `gc-backup: encrypted backups to an enrolled external drive (development version)

  gc-backup identify --folder FOLDER --name NAME   describe a drive for the settings file
  gc-backup make-key --key-file FILE               make the key that vouch signs with, once
  gc-backup vouch    --config FILE                 confirm this computer's drive to another
                                                   computer, until stopped
  gc-backup create   --config FILE                 make the encrypted repository, once
  gc-backup run      --config FILE                 make one backup
  gc-backup status   --config FILE [--max-age 26h] show the last good backup, or a warning
  gc-backup alert    --config FILE [--max-age 26h] send a warning if there is a new problem
  gc-backup schedule --config FILE --at 03:30 --folder FOLDER [--time-zone ZONE]
                                                   write systemd files for a nightly
                                                   backup and an hourly check
  gc-backup schedule --vouch-config FILE --folder FOLDER
                                                   the same for vouch
  gc-backup list     --config FILE [--limit 20]    list finished backups in the repository
  gc-backup recover  --config FILE --target FOLDER [--name NAME] [--record ID]
                                                   restore into a new folder
  gc-backup resume   --config FILE                 start apps again that a stopped backup
                                                   left paused
  gc-backup prune    --config FILE [--name NAME] [--confirm CODE]
                                                   show which old backups would be
                                                   removed; with the code, remove them

After losing the computer, "list" and "recover" work with a new settings file,
the drive and the passphrase. Add --repository-id, which "create" printed.
`

// Config is the settings file. It holds no secret, only where to find one.
type Config struct {
	Version        int                   `json:"version"`
	JobID          string                `json:"job_id"`
	Computer       string                `json:"computer"`
	Source         string                `json:"source,omitempty"`  // Either one folder,
	Folders        []Folder              `json:"folders,omitempty"` // or several with names.
	Pause          *Pause                `json:"pause,omitempty"`   // Only with source.
	Repository     string                `json:"repository"`
	Cache          string                `json:"cache,omitempty"` // On the same drive. In memory for a remote one.
	State          string                `json:"state"`           // On this computer. No backed-up content.
	Kopia          string                `json:"kopia"`
	PassphraseFile string                `json:"passphrase_file"`
	MaxSeconds     int                   `json:"max_seconds"`
	Attempts       int                   `json:"attempts"`
	Accept         []fidelity.HazardKind `json:"accept"`
	// FullCheckDays is optional. Without it, every backup reads back all of its
	// data. With it, a backup reads back what is new, and all data this often.
	FullCheckDays int `json:"full_check_days,omitempty"`
	// Exactly one of these: a drive on this computer, or on another one.
	Drive  drive.Enrollment `json:"drive,omitzero"`
	Remote *Remote          `json:"remote,omitempty"`
	// Retention is optional. Without it, no backup can be removed.
	Retention *retention.Policy `json:"retention,omitempty"`
	// Alert is optional. Without it, only status shows a problem.
	Alert *Alert `json:"alert,omitempty"`
}

func readSettings(path string, v any) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("the settings file cannot be opened")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(raw.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return errors.New("the settings file can be changed by others")
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return err
	}
	if err := strictjson.Unmarshal(b, v); err != nil {
		return fmt.Errorf("the settings file is not valid: %w", err)
	}
	return nil
}

func loadConfig(path string) (Config, error) {
	var c Config
	if err := readSettings(path, &c); err != nil {
		return c, err
	}
	if c.Version != 1 {
		return c, errors.New("unsupported settings version")
	}
	for name, path := range map[string]string{"repository": c.Repository, "cache": c.Cache, "state": c.State, "kopia": c.Kopia, "passphrase_file": c.PassphraseFile} {
		if name == "cache" && c.Remote != nil {
			continue
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return c, fmt.Errorf("%s must be a full path", name)
		}
	}
	if err := c.validateParts(); err != nil {
		return c, err
	}
	switch local := c.Drive != (drive.Enrollment{}); {
	case local == (c.Remote != nil):
		return c, errors.New("either drive or remote is needed, not both")
	case local:
		if err := c.Drive.Validate(); err != nil {
			return c, fmt.Errorf("drive: %w", err)
		}
	default:
		if err := c.Remote.validate(c); err != nil {
			return c, fmt.Errorf("remote: %w", err)
		}
	}
	if c.FullCheckDays < 0 || c.FullCheckDays > maxFullCheckDays {
		return c, fmt.Errorf("full_check_days must be between 0 and %d", maxFullCheckDays)
	}
	if c.Retention != nil {
		if err := c.Retention.Validate(); err != nil {
			return c, fmt.Errorf("retention: %w", err)
		}
	}
	if c.Alert != nil {
		if err := c.Alert.validate(); err != nil {
			return c, fmt.Errorf("alert: %w", err)
		}
	}
	for _, p := range c.parts() {
		if err := c.spec(p, "placeholder").Validate(); err != nil {
			return c, err
		}
	}
	return c, nil
}

// maxFullCheckDays limits how long damage to old data can stay unnoticed.
const maxFullCheckDays = 31

// checked returns the last good backup if this one only has to read back what is
// new. In any doubt it returns nil, and all data is read back.
func (c Config) checked(of part, before job.Result, now time.Time) *job.Checked {
	var good job.Result
	if c.FullCheckDays == 0 || before.Reason == job.VerificationFailed || readJSON(of.state, successFile, &good) != nil ||
		good.State != job.Succeeded || good.TreeSnapshot == "" || good.LastFullCheck.IsZero() {
		return nil
	}
	// Two hours less, so that a check is not put off by a day because a backup
	// started a little earlier than the last time.
	age := now.Sub(good.LastFullCheck)
	if age < 0 || age >= time.Duration(c.FullCheckDays)*24*time.Hour-2*time.Hour {
		return nil
	}
	return &job.Checked{TreeSnapshot: good.TreeSnapshot, FullCheck: good.LastFullCheck}
}

func inside(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// onDrive lists the folders that must be on the drive.
func (c Config) onDrive() []string {
	if c.Remote != nil {
		return []string{c.Repository}
	}
	return []string{c.Repository, c.Cache}
}

func (c Config) destinationID() string {
	if c.Remote != nil {
		return c.Remote.DestinationID
	}
	return c.Drive.DestinationID
}

func (c Config) spec(p part, repositoryID string) job.Spec {
	return job.Spec{Version: job.Version, JobID: p.jobID, DestinationID: c.destinationID(), RepositoryID: repositoryID,
		MaxSeconds: c.MaxSeconds, Attempts: c.Attempts, Accept: c.Accept}
}

const (
	privatePrefix = "gc-backup-"
	// privateGrace is far longer than it takes to lock a new folder.
	privateGrace = time.Minute
)

// private makes a folder in memory. First it removes those of commands that were
// killed, which would otherwise stay until a restart. A folder is locked while
// its command runs, and the kernel drops the lock however that ends.
func (a *App) private() (string, error) {
	entries, err := os.ReadDir(a.Runtime)
	if err != nil {
		return "", err
	}
	for _, x := range entries {
		info, err := x.Info()
		if err != nil || !info.IsDir() || !strings.HasPrefix(x.Name(), privatePrefix) || time.Since(info.ModTime()) < privateGrace {
			continue
		}
		path := filepath.Join(a.Runtime, x.Name())
		if f, err := lockFolder(path); err == nil {
			os.RemoveAll(path)
			f.Close()
		}
	}
	folder, err := os.MkdirTemp(a.Runtime, privatePrefix)
	if err != nil {
		return "", err
	}
	f, err := lockFolder(folder)
	if err != nil {
		os.RemoveAll(folder)
		return "", err
	}
	a.memory = append(a.memory, f)
	return folder, nil
}

func lockFolder(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// kopia makes the settings and a private folder in memory. A restore keeps the
// cache there because the drive may be read-only, and a remote drive because a
// cache behind a network is slower than none.
func (a *App) kopia(c Config, readOnly bool) (kopia.Settings, string, error) {
	s := kopia.Settings{Binary: c.Kopia, Repository: c.Repository, State: c.State, Cache: c.Cache, Computer: c.Computer,
		Passphrase: kopia.PassphraseFile(c.PassphraseFile), ReadOnly: readOnly}
	staging, err := a.private()
	if err != nil {
		return s, "", errNoMemory
	}
	if readOnly || c.Remote != nil {
		s.Cache, s.SmallCache = filepath.Join(staging, "cache"), true
		if err := os.Mkdir(s.Cache, 0o700); err != nil {
			os.RemoveAll(staging)
			return s, "", errNoMemory
		}
	}
	return s, staging, nil
}

// App runs one command.
type App struct {
	Out, Err io.Writer
	// Runtime is a private folder in memory, normally /run/user/<id>.
	Runtime string
	// observer is replaced in tests, which have no USB drive.
	observer func(folder string, e drive.Enrollment) job.Observer
	every    time.Duration // Shorter in tests.
	memory   []*os.File    // Keeps this command's folders in memory locked.
}

// New returns the command as the program uses it.
func New(out, errors io.Writer, runtime string) *App {
	return &App{Out: out, Err: errors, Runtime: runtime, observer: func(folder string, e drive.Enrollment) job.Observer {
		return drive.Observer{Folder: folder, Enrollment: e}
	}}
}

// Run executes the arguments and returns the exit code.
func (a *App) Run(ctx context.Context, arguments []string) int {
	if len(arguments) == 0 {
		fmt.Fprint(a.Err, usage)
		return Usage
	}
	f := flag.NewFlagSet(arguments[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	config, keyFile := f.String("config", "", ""), f.String("key-file", "", "")
	folder, name := f.String("folder", "", ""), f.String("name", "", "")
	confirm := f.String("confirm", "", "")
	vouchFile, at, zone := f.String("vouch-config", "", ""), f.String("at", "", ""), f.String("time-zone", "", "")
	target, record, repositoryID := f.String("target", "", ""), f.String("record", "", ""), f.String("repository-id", "", "")
	maxAge, limit := f.Duration("max-age", 26*time.Hour, ""), f.Int("limit", 20, "")
	allowed := map[string][]string{"identify": {"folder", "name"}, "make-key": {"key-file"}, "vouch": {"config"}, "create": {"config"}, "run": {"config"}, "status": {"config", "max-age"},
		"alert": {"config", "max-age"}, "schedule": {"config", "vouch-config", "folder", "at", "time-zone"}, "resume": {"config"}, "prune": {"config", "name", "confirm"}, "list": {"config", "limit", "repository-id"}, "recover": {"config", "name", "target", "record", "repository-id"}}[arguments[0]]
	bad := allowed == nil || f.Parse(arguments[1:]) != nil || f.NArg() != 0
	f.Visit(func(x *flag.Flag) {
		known := false
		for _, n := range allowed {
			known = known || n == x.Name
		}
		bad = bad || !known
	})
	if bad || *limit < 1 || *maxAge <= 0 {
		fmt.Fprint(a.Err, usage)
		return Usage
	}
	switch arguments[0] {
	case "identify":
		return a.identify(*folder, *name)
	case "make-key":
		return a.makeKey(*keyFile)
	case "vouch":
		return a.vouch(ctx, *config)
	case "schedule":
		return a.schedule(*config, *vouchFile, *folder, *at, *zone)
	}
	c, err := loadConfig(*config)
	if err != nil {
		return a.fail(Usage, err)
	}
	switch arguments[0] {
	case "create":
		return a.create(ctx, c)
	case "run":
		return a.run(ctx, c)
	case "status":
		return a.status(c, *maxAge)
	case "alert":
		return a.alert(ctx, c, *maxAge)
	case "resume":
		return a.resume(c)
	case "prune":
		return a.prune(ctx, c, *name, *confirm)
	case "list":
		return a.list(ctx, c, *repositoryID, *limit)
	default:
		return a.recover(ctx, c, *repositoryID, *name, *record, *target)
	}
}

func (a *App) fail(code int, err error) int {
	fmt.Fprintf(a.Err, "gc-backup: %v\n", err)
	return code
}

func (a *App) identify(folder, name string) int {
	seen, err := drive.Identify(folder)
	if err != nil {
		return a.fail(Problem, err)
	}
	e, err := seen.Enroll(name)
	if err != nil {
		return a.fail(Declined, err)
	}
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return a.fail(Problem, err)
	}
	fmt.Fprintf(a.Out, "%s\n", b)
	if !seen.HasSerial {
		fmt.Fprintln(a.Err, "Note: this drive reports no serial number, so another drive of the same model is harder to tell apart.")
	}
	fmt.Fprintln(a.Err, "Check that this is the drive you mean, then put the text above in the settings file as \"drive\".")
	return OK
}

// onDrive requires that folders are on the enrolled drive. The cache is held to
// the same rule, because it holds parts of the backup.
func (a *App) onDrive(ctx context.Context, c Config, write bool, folders ...string) error {
	var observers []job.Observer
	switch {
	case c.Remote == nil:
		for _, folder := range folders {
			observers = append(observers, a.observer(folder, c.Drive))
		}
	case write:
		observers = append(observers, c.Remote.observer(c.Repository))
	default:
		// Asking needs the other computer and write access. A restore must not
		// depend on either: the repository identifier and the backup record
		// already show whether the right thing is being read.
	}
	for _, o := range observers {
		seen, err := o.Observe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !write {
			seen.Writable = true // Reading is enough, and safer, for a restore.
		}
		if errors.Is(err, vouch.ErrNoAnswer) || errors.Is(err, vouch.ErrWrongKey) {
			return fmt.Errorf("%w: %w", errNotOnDrive, err)
		}
		if err != nil || seen.ExpectedID != c.destinationID() || !recovery.DestinationEligible(seen) {
			return errNotOnDrive
		}
	}
	return nil
}

var (
	errNotOnDrive = errors.New("the backup folders are not on the enrolled drive, or it cannot be written")
	errNoMemory   = errors.New("no private folder in memory is available")
)

func (a *App) create(ctx context.Context, c Config) int {
	if err := os.MkdirAll(c.State, 0o700); err != nil {
		return a.fail(Problem, err)
	}
	if _, err := os.Lstat(filepath.Join(c.State, pinFile)); !errors.Is(err, os.ErrNotExist) {
		return a.fail(Declined, errors.New("this computer already has a repository; nothing was changed"))
	}
	// Mkdir, not MkdirAll: a missing parent usually means a missing drive.
	var made []string
	undo := func() {
		if c.Cache != "" {
			os.Remove(filepath.Join(c.Cache, "kopia"))
		}
		for _, folder := range made {
			os.Remove(folder) // Only succeeds while empty.
		}
	}
	for _, folder := range c.onDrive() {
		if err := os.Mkdir(folder, 0o700); err == nil {
			made = append(made, folder)
		} else if !errors.Is(err, os.ErrExist) {
			undo()
			return a.fail(Declined, errors.New("the folder that should hold the backups does not exist; is the drive connected?"))
		}
	}
	if err := a.onDrive(ctx, c, true, c.onDrive()...); err != nil {
		undo()
		return a.fail(Declined, err)
	}
	settings, staging, err := a.kopia(c, false)
	if err != nil {
		undo()
		return a.fail(Declined, err)
	}
	defer os.RemoveAll(staging)
	id, err := kopia.Create(ctx, settings)
	if err != nil {
		undo()
		return a.fail(Problem, err)
	}
	if err := writeJSON(c.State, pinFile, pin{1, id}); err != nil {
		return a.fail(Problem, fmt.Errorf("the repository %s was made but could not be noted here: %w", id, err))
	}
	fmt.Fprintf(a.Out, "Repository created: %s\n", id)
	fmt.Fprintln(a.Out, "Keep this identifier and the passphrase somewhere away from this computer. Without the passphrase the backups are lost.")
	return OK
}

// open checks the drive before it touches the repository.
func (a *App) open(ctx context.Context, c Config, readOnly bool) (*kopia.Engine, string, error) {
	folders := c.onDrive()
	if readOnly {
		folders = folders[:1]
	}
	if err := a.onDrive(ctx, c, !readOnly, folders...); err != nil {
		return nil, "", err
	}
	settings, staging, err := a.kopia(c, readOnly)
	if err != nil {
		return nil, "", err
	}
	e, err := kopia.Open(ctx, settings)
	if err != nil {
		os.RemoveAll(staging)
		return nil, "", err
	}
	return e, staging, nil
}

func (a *App) run(ctx context.Context, c Config) int {
	var p pin
	if err := readJSON(c.State, pinFile, &p); err != nil {
		return a.fail(Declined, errors.New("no repository is known here; use create first"))
	}
	if !kopia.Busy(c.State) {
		a.resumeLeft(c) // Whatever happens next, do not leave it paused.
	}
	started := time.Now().UTC()
	e, staging, err := a.open(ctx, c, false)
	if errors.Is(err, kopia.ErrBusy) {
		return a.fail(Declined, err) // Leave the history to the run in progress.
	}
	if err != nil {
		// Worth remembering: this is how an unplugged drive shows up in status.
		code := OK
		for _, of := range c.parts() {
			code = worse(code, a.finish(c, of, notStarted(ctx, of, started, err), err))
		}
		return code
	}
	defer os.RemoveAll(staging)
	defer e.Close()
	code := OK
	for _, of := range c.parts() {
		// One folder that fails must not keep the others from being backed up.
		code = worse(code, a.runPart(ctx, c, of, p.RepositoryID, e, staging))
	}
	return code
}

// worse combines exit codes: a failure counts for more than a refusal.
func worse(a, b int) int {
	if a == OK || b == Problem {
		return b
	}
	return a
}

// notStarted describes a run that ended before anything was written.
func notStarted(ctx context.Context, of part, started time.Time, err error) job.Result {
	r := job.Result{Version: job.Version, JobID: of.jobID, State: job.Refused, Started: started, Finished: time.Now().UTC()}
	switch {
	case ctx.Err() != nil:
		r.State, r.Reason = job.Canceled, job.Stopped
	case errors.Is(err, errNotOnDrive):
		r.Reason = job.WrongDestination
	case errors.Is(err, errNoMemory):
		r.Reason = job.UnsafeStaging
	default:
		r.Reason = job.EngineFailed
	}
	return r
}

func (a *App) runPart(ctx context.Context, c Config, of part, repositoryID string, e job.Engine, staging string) int {
	if ctx.Err() != nil {
		return a.finish(c, of, notStarted(ctx, of, time.Now().UTC(), ctx.Err()), ctx.Err())
	}
	if err := os.MkdirAll(of.state, 0o700); err != nil {
		return a.fail(Problem, err)
	}
	var before job.Result
	readJSON(of.state, attemptFile, &before) // Without one, nothing is known to have failed.
	attempt := job.Result{Version: job.Version, JobID: of.jobID, State: inProgress, Started: time.Now().UTC()}
	if err := writeJSON(of.state, attemptFile, attempt); err != nil {
		return a.fail(Problem, err)
	}
	r := job.Runner{Engine: e, Staging: staging, Checked: c.checked(of, before, time.Now()), CheckAgain: []time.Duration{time.Minute, 5 * time.Minute}}
	if a.every != 0 {
		r.CheckAgain = []time.Duration{a.every, a.every}
	}
	if c.Remote != nil {
		r.Destination = c.Remote.observer(c.Repository)
	} else {
		r.Destination = a.observer(c.Repository, c.Drive)
	}
	if of.pause != nil {
		r.Pauser, r.MaxPause = a.pauser(of), time.Duration(of.pause.MaxSeconds)*time.Second
		// Always, not only the first time: a day's changes may take minutes to
		// copy over a network.
		r.WarmUp = true
	}
	result, err := r.Run(ctx, c.spec(of, repositoryID), of.source)
	return a.finish(c, of, result, err)
}

func (a *App) finish(c Config, of part, result job.Result, cause error) int {
	saved := os.MkdirAll(of.state, 0o700)
	if saved == nil {
		saved = writeJSON(of.state, attemptFile, result)
	}
	if result.StillPaused {
		fmt.Fprintf(a.Err, "gc-backup: %san app could not be started again; try gc-backup resume\n", of.label())
	}
	if result.State == job.Succeeded {
		// Success is only reported once status will also show it.
		if err := errors.Join(saved, writeJSON(of.state, successFile, result)); err != nil {
			return a.fail(Problem, fmt.Errorf("the backup is complete but could not be noted: %w", err))
		}
		os.Remove(filepath.Join(of.state, causeFile))
		paused := ""
		if of.pause != nil {
			paused = fmt.Sprintf(" Paused for %d seconds.", result.PausedSeconds)
		}
		sockets := ""
		if result.Sockets > 0 {
			sockets = fmt.Sprintf(" Left out %d sockets, which hold no data.", result.Sockets)
		}
		fmt.Fprintf(a.Out, "%sBackup complete: %d files, %s. Record %s.%s%s%s\n", of.label(), result.Files, size(result.Bytes), result.RecordSnapshot, notes(result), paused, sockets)
		if result.StillPaused {
			return Problem
		}
		return OK
	}
	// The cause may name private files, and output often ends up in a log.
	var text strings.Builder
	for e := cause; e != nil; e = errors.Unwrap(e) {
		fmt.Fprintln(&text, e)
	}
	writePrivate(of.state, causeFile, []byte(text.String()))
	details, _ := filepath.Rel(c.State, filepath.Join(of.state, causeFile))
	fmt.Fprintf(a.Err, "gc-backup: %s%s\nDetails are in %s in the state folder. They may name private files.\n", of.label(), explain(result.Reason), details)
	if result.State == job.Refused && !result.StillPaused {
		return Declined
	}
	return Problem
}

// notes says what the owner should know about a good backup. Usually nothing.
func notes(r job.Result) string {
	text := ""
	if !r.FullCheck && !r.LastFullCheck.IsZero() {
		text = " Read back what is new; all data last on " + when(r.LastFullCheck) + "."
	}
	if r.ChecksFailed > 0 {
		text += fmt.Sprintf(" It passed its check only after %d failed; look at the drive and its connection if this happens often.", r.ChecksFailed)
	}
	return text
}

func (a *App) status(c Config, maxAge time.Duration) int {
	now := look(c, maxAge)
	found := append(now.found, alertProblems(c)...)
	if !now.running.IsZero() {
		fmt.Fprintln(a.Out, "A backup is running since "+when(now.running)+".")
	}
	if len(found) == 0 {
		fmt.Fprintf(a.Out, "GoreeCloud Backup OK. Last good backup: %s\n", strings.Join(now.good, "\n  "))
		return OK
	}
	fmt.Fprintln(a.Out, "GoreeCloud Backup WARNING")
	for _, w := range found {
		fmt.Fprintln(a.Out, "  - "+w)
	}
	return Problem
}

func (c Config) repositoryID(given string) (string, error) {
	var p pin
	err := readJSON(c.State, pinFile, &p)
	switch {
	case err == nil && given != "" && given != p.RepositoryID:
		return "", errors.New("this computer is set up for a different repository")
	case err == nil:
		return p.RepositoryID, nil
	case errors.Is(err, os.ErrNotExist) && given != "":
		return given, nil
	case errors.Is(err, os.ErrNotExist):
		return "", errors.New("add --repository-id, which create printed")
	}
	return "", err
}

// reader opens the repository read-only, also on a new computer.
func (a *App) reader(ctx context.Context, c Config, given string) (job.Runner, *kopia.Engine, string, func(), error) {
	id, err := c.repositoryID(given)
	if err == nil {
		err = os.MkdirAll(c.State, 0o700)
	}
	if err != nil {
		return job.Runner{}, nil, "", nil, err
	}
	e, staging, err := a.open(ctx, c, true)
	if err != nil {
		return job.Runner{}, nil, "", nil, err
	}
	done := func() { e.Close(); os.RemoveAll(staging) }
	if real, err := e.RepositoryID(ctx); err != nil || real != id {
		done()
		return job.Runner{}, nil, "", nil, errors.Join(errors.New("this is not the expected repository"), err)
	}
	return job.Runner{Engine: e, Staging: staging}, e, id, done, nil
}

func (a *App) list(ctx context.Context, c Config, given string, limit int) int {
	r, e, id, done, err := a.reader(ctx, c, given)
	if err != nil {
		return a.fail(Problem, err)
	}
	defer done()
	newest, err := e.Newest(ctx)
	if err != nil {
		return a.fail(Problem, err)
	}
	shown, unfinished := 0, 0
	for _, snapshot := range newest {
		if shown == limit {
			break
		}
		info, err := r.Describe(ctx, id, snapshot)
		var f *job.Failure
		if errors.As(err, &f) && f.Reason == job.InvalidRecord {
			unfinished++ // Holds files, not a record: the run never finished.
			continue
		}
		if err != nil {
			return a.fail(Problem, err)
		}
		shown++
		fmt.Fprintf(a.Out, "%s  %s  %d files  %s  %s\n", info.RecordSnapshot, when(info.Created), info.Files, size(info.Bytes), info.JobID)
	}
	if unfinished > 0 {
		fmt.Fprintf(a.Err, "%d unfinished runs are not shown. They cannot be restored.\n", unfinished)
	}
	if shown == 0 {
		return a.fail(Problem, errors.New("no finished backup was found"))
	}
	return OK
}

func (a *App) recover(ctx context.Context, c Config, given, name, record, target string) int {
	if !filepath.IsAbs(target) {
		return a.fail(Usage, errors.New("--target must be the full path of a folder that does not exist yet"))
	}
	state := c.State
	if record == "" || name != "" {
		p, err := c.part(name)
		if err != nil {
			return a.fail(Usage, err)
		}
		state = p.state
	}
	if record == "" {
		var last job.Result
		if err := readJSON(state, successFile, &last); err != nil {
			return a.fail(Usage, errors.New("choose a backup with --record; list shows them"))
		}
		record = last.RecordSnapshot
	}
	r, _, id, done, err := a.reader(ctx, c, given)
	if err != nil {
		return a.fail(Problem, err)
	}
	defer done()
	out, err := r.Recover(ctx, id, record, target)
	if err != nil {
		var f *job.Failure
		if errors.As(err, &f) {
			writePrivate(state, causeFile, []byte(fmt.Sprintln(f, errors.Unwrap(f))))
			fmt.Fprintf(a.Err, "gc-backup: %s\n", explain(f.Reason))
			if _, err := os.Lstat(target + ".unproven"); err == nil {
				fmt.Fprintln(a.Err, "The files restored so far are beside the target, in a folder that ends in .unproven. Do not rely on them.")
			}
			return Problem
		}
		return a.fail(Problem, err)
	}
	fmt.Fprintf(a.Out, "Restored and checked: %d files, %s\n", out.Files, size(out.Bytes))
	for kind, n := range out.Losses {
		fmt.Fprintf(a.Out, "Accepted when the backup was made: %d entries of kind %s were not kept as they were.\n", n, kind)
	}
	return OK
}

// prune shows what would be removed, or removes it when given the plan's code.
func (a *App) prune(ctx context.Context, c Config, name, confirm string) int {
	if c.Retention == nil {
		return a.fail(Declined, errors.New("nothing was removed: the settings file has no retention section"))
	}
	of, err := c.part(name)
	if err != nil {
		return a.fail(Usage, err)
	}
	var p pin
	var last job.Result
	if err := readJSON(c.State, pinFile, &p); err != nil {
		return a.fail(Declined, errors.New("nothing was removed: no repository is known here"))
	}
	if err := readJSON(of.state, successFile, &last); err != nil {
		return a.fail(Declined, errors.New("nothing was removed: no good backup is known here"))
	}
	r, e, _, done, err := a.reader(ctx, c, "")
	if err != nil {
		return a.fail(Problem, err)
	}
	finish := done
	defer func() { finish() }()
	scope := retention.Scope{RepositoryID: p.RepositoryID, JobID: of.jobID, Computer: c.Computer, Source: of.source, LastGood: last.RecordSnapshot}
	plan, err := retention.Make(ctx, e, func(ctx context.Context, id string) (job.RunInfo, error) { return r.Describe(ctx, p.RepositoryID, id) },
		scope, *c.Retention, time.Now(), time.Local)
	if err != nil {
		return a.fail(Declined, err)
	}
	if confirm == "" {
		a.show(plan)
		return OK
	}
	if plan.Empty() {
		fmt.Fprintln(a.Out, "Nothing to remove.")
		return OK
	}
	if confirm != plan.Code {
		return a.fail(Declined, errors.New("nothing was removed: the code does not match; look at the plan again"))
	}
	// Planning was read-only. Only now open a connection that can delete, and let
	// Apply check that the repository is still the same.
	finish()
	finish = func() {}
	if err := a.onDrive(ctx, c, true, c.onDrive()...); err != nil {
		return a.fail(Declined, err)
	}
	settings, staging, err := a.kopia(c, false)
	if err != nil {
		return a.fail(Declined, err)
	}
	defer os.RemoveAll(staging)
	w, err := kopia.OpenRetention(ctx, settings)
	if err != nil {
		return a.fail(Problem, err)
	}
	defer w.Close()
	if real, err := w.RepositoryID(ctx); err != nil || real != p.RepositoryID {
		return a.fail(Declined, errors.New("nothing was removed: this is not the expected repository"))
	}
	removed, err := retention.Apply(ctx, w, plan, confirm)
	if err != nil {
		return a.fail(Problem, err)
	}
	fmt.Fprintf(a.Out, "Removed %d old backups and %d leftovers. Kept %d.\n", len(plan.Remove), len(plan.Unfinished), len(plan.Keep))
	fmt.Fprintf(a.Out, "%d snapshots were deleted. The space is freed during later backups.\n", removed)
	return OK
}

func (a *App) show(p retention.Plan) {
	line := func(i retention.Item) {
		fmt.Fprintf(a.Out, "  %s  %s  %d files  %s  %s\n", i.Record, when(i.Created), i.Files, size(i.Bytes), strings.Join(i.Why, ", "))
	}
	fmt.Fprintf(a.Out, "Keep %d:\n", len(p.Keep))
	for _, i := range p.Keep {
		line(i)
	}
	if p.Others > 0 {
		fmt.Fprintf(a.Out, "Never touched here: %d snapshots that are recent leftovers or from something else.\n", p.Others)
	}
	if p.Empty() {
		fmt.Fprintln(a.Out, "Nothing to remove.")
		return
	}
	fmt.Fprintf(a.Out, "Would remove %d:\n", len(p.Remove))
	for _, i := range p.Remove {
		line(i)
	}
	if len(p.Unfinished) > 0 {
		fmt.Fprintf(a.Out, "Would remove %d leftovers of failed backups:\n", len(p.Unfinished))
		for _, s := range p.Unfinished {
			fmt.Fprintf(a.Out, "  %s  %s\n", s.ID, when(s.Start))
		}
	}
	fmt.Fprintf(a.Out, "Nothing was removed. This cannot be undone. To remove exactly these, add: --confirm %s\n", p.Code)
}

func when(t time.Time) string { return t.Local().Format("2006-01-02 15:04 MST") }

func size(b int64) string {
	units := []string{"bytes", "kB", "MB", "GB", "TB"}
	v, i := float64(b), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d bytes", b)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func explain(r job.Reason) string {
	if text, ok := map[job.Reason]string{
		job.InvalidJob:         "the settings are not valid",
		job.UnsafeStaging:      "no private folder in memory is available",
		job.WrongDestination:   "the enrolled drive is not there, cannot be written or was not confirmed",
		job.WrongRepository:    "the drive holds a different repository",
		job.SourceUnreadable:   "part of the source cannot be read",
		job.LossNotAccepted:    "the source holds something the backup cannot keep as it is; see docs/JOBS.md",
		job.SourceChanged:      "the source kept changing during the backup",
		job.NotPaused:          "the app could not be paused",
		job.PauseTooLong:       "the app was paused for too long, so the backup was given up",
		job.EngineFailed:       "Kopia could not do its part",
		job.IncompleteBackup:   "the backup does not hold everything",
		job.VerificationFailed: "the backup could not be read back",
		job.TimedOut:           "the time limit was reached",
		job.Stopped:            "the backup was stopped",
		job.TargetExists:       "the target, or an earlier unproven copy beside it, already exists",
		job.InvalidRecord:      "this is not the record of a finished backup",
		job.RestoreMismatch:    "the restored files do not match the backup record",
		job.StorageError:       "a temporary file could not be written",
	}[r]; ok {
		return text
	}
	return "unknown problem"
}
