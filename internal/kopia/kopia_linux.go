// Package kopia lets a backup job use a lasting Kopia repository.
//
// It runs only the reviewed Kopia program, one user at a time, and refuses a
// repository whose settings could leave files out, delete older backups or run
// commands. Kopia's own defaults do the first two without reporting an error.
//
// Engine implements job.Engine and has no way to delete a snapshot. Only the
// separate Retention type can, and only for the retention package.
package kopia

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/retention"
)

// The reviewed release: Kopia 0.23.1 for Linux x64.
const (
	Revision = "72ec08fd8edb86c67ed27099bf1b955e1f308ffa"
	Digest   = "e306c3d48b47756912928738241baffe68d1a8a16ab804ab3fbabd725a61df7f"
)

const (
	// keepEverything is far more snapshots than a repository will ever hold.
	keepEverything = 1_000_000_000
	// noIgnoreFile replaces .kopiaignore. Clearing that setting is not enough:
	// Kopia then falls back to its built-in default and obeys .kopiaignore.
	noIgnoreFile  = ".goreecloud-backup-ignores-nothing"
	minPassphrase = 20
	maxErrorText  = 16 << 10
	errorFile     = "last-kopia-error.txt"
	clientPrefix  = "client-"
)

var (
	// ErrBusy means another process is using the same state folder.
	ErrBusy = errors.New("another backup is using this repository")
	// ErrUnsafeSettings means the repository could silently lose data.
	ErrUnsafeSettings = errors.New("repository settings could leave out files, delete backups or run commands")
	// ErrFailed means Kopia itself reported a failure. Its message may name
	// private files, so it is only written to the private state folder.
	ErrFailed = errors.New("Kopia reported a failure; see " + errorFile + " in the private state folder")

	opaque = regexp.MustCompile("^[A-Za-z0-9]{1,128}$")
	name   = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")
)

// Settings describe one computer's use of one repository.
type Settings struct {
	Binary     string // The reviewed Kopia program.
	Repository string // An existing folder.
	// State is an existing private folder for the lock, temporary settings and
	// the last error. It holds no backed-up files and no passphrase.
	State string
	// Cache is an existing private folder. It may hold parts of the backup, in
	// encrypted form, so it must be somewhere backups are allowed.
	Cache string
	// Computer names this client inside the repository. Keep it the same.
	Computer string
	// Passphrase is called once. See PassphraseFile.
	Passphrase func() (string, error)
	// ReadOnly is for recovery. It cannot change the repository.
	ReadOnly bool
	// SmallCache suits a cache that is kept in memory.
	SmallCache bool
}

// PassphraseFile reads a passphrase from a file that only its owner can access.
func PassphraseFile(path string) func() (string, error) {
	return func() (string, error) {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", errors.New("passphrase file cannot be opened")
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || !private(info) {
			return "", errors.New("passphrase file is not private")
		}
		b, err := io.ReadAll(io.LimitReader(f, 4097))
		if err != nil || len(b) > 4096 {
			return "", errors.New("passphrase file cannot be read")
		}
		return strings.TrimSuffix(string(b), "\n"), nil
	}
}

func private(info os.FileInfo) bool {
	raw, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(raw.Uid) == os.Geteuid() && info.Mode().Perm()&0o077 == 0
}

// Engine is an open connection. Close it to release the lock.
type Engine struct {
	settings   Settings
	passphrase string
	binary     *os.File
	reviewed   syscall.Stat_t // The program file as it was when it was checked.
	lock       *os.File
	client     string // Temporary folder with this connection's settings.
}

var _ job.Engine = (*Engine)(nil)

// Create makes an encrypted repository in an empty folder, with safe settings.
// Without the passphrase the backups in it are lost for good.
func Create(ctx context.Context, s Settings) (id string, _ error) {
	if s.ReadOnly {
		return "", errors.New("a read-only connection cannot create a repository")
	}
	e, err := prepare(s)
	if err != nil {
		return "", err
	}
	defer e.Close()
	entries, err := os.ReadDir(s.Repository)
	if err != nil {
		return "", err
	}
	if len(entries) != 0 {
		return "", errors.New("repository folder is not empty; nothing was changed")
	}
	if _, err := e.run(ctx, append([]string{"repository", "create", "filesystem"}, e.connection()...)...); err != nil {
		return "", err
	}
	if _, err := e.run(ctx, "policy", "set", "--global",
		fmt.Sprintf("--keep-latest=%d", keepEverything), "--keep-hourly=0", "--keep-daily=0", "--keep-weekly=0", "--keep-monthly=0", "--keep-annual=0",
		"--ignore-identical-snapshots=false", "--clear-ignore", "--remove-dot-ignore=.kopiaignore", "--add-dot-ignore="+noIgnoreFile, "--ignore-cache-dirs=false", "--one-file-system=false",
		"--ignore-file-errors=false", "--ignore-dir-errors=false", "--compression=zstd"); err != nil {
		return "", err
	}
	if err := e.checkSettings(ctx); err != nil {
		return "", err
	}
	return e.RepositoryID(ctx)
}

// Open connects to an existing repository and checks its settings.
func Open(ctx context.Context, s Settings) (*Engine, error) {
	e, err := prepare(s)
	if err != nil {
		return nil, err
	}
	arguments := append([]string{"repository", "connect", "filesystem"}, e.connection()...)
	if s.ReadOnly {
		arguments = append(arguments, "--readonly")
	}
	if _, err = e.run(ctx, arguments...); err == nil {
		err = e.checkSettings(ctx)
	}
	if err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// prepare checks everything that does not need the repository.
func prepare(s Settings) (_ *Engine, err error) {
	if !name.MatchString(s.Computer) || s.Passphrase == nil {
		return nil, errors.New("computer name and passphrase source are required")
	}
	for _, folder := range []string{s.Repository, s.State, s.Cache} {
		info, err := os.Lstat(folder)
		if err != nil || !filepath.IsAbs(folder) || !info.IsDir() || !private(info) {
			return nil, errors.New("repository, state and cache must be existing private folders")
		}
	}
	e := &Engine{settings: s}
	defer func() {
		if err != nil {
			e.Close()
		}
	}()
	if e.lock, err = os.OpenFile(filepath.Join(s.State, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600); err != nil {
		return nil, err
	}
	// Busy holds the lock for an instant, so one refusal is not enough.
	for tries := 0; ; tries++ {
		err := syscall.Flock(int(e.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		if tries == 10 {
			return nil, ErrBusy
		}
		time.Sleep(50 * time.Millisecond)
	}
	// With the lock held, older connections can only be left over from a crash.
	old, err := filepath.Glob(filepath.Join(s.State, clientPrefix+"*"))
	if err != nil {
		return nil, err
	}
	for _, folder := range old {
		if err := os.RemoveAll(folder); err != nil {
			return nil, err
		}
	}
	if e.client, err = os.MkdirTemp(s.State, clientPrefix); err != nil {
		return nil, err
	}
	// Kopia deletes its whole cache folder after a wrong passphrase. Give it one
	// of its own, so that nothing else can be lost and the next run still works.
	if err := os.Mkdir(e.cache(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if info, err := os.Lstat(e.cache()); err != nil || !info.IsDir() || !private(info) {
		return nil, errors.New("Kopia's part of the cache is not a private folder")
	}
	if err := e.checkBinary(); err != nil {
		return nil, err
	}
	if e.passphrase, err = s.Passphrase(); err != nil {
		return nil, err
	}
	if len(e.passphrase) < minPassphrase || strings.ContainsAny(e.passphrase, "\x00\r\n") {
		return nil, fmt.Errorf("passphrase must be one line of at least %d characters", minPassphrase)
	}
	return e, nil
}

// Busy reports whether a connection that uses this state folder is open.
func Busy(state string) bool {
	f, err := os.OpenFile(filepath.Join(state, "lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

func (e *Engine) checkBinary() error {
	f, err := os.OpenFile(e.settings.Binary, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	e.binary = f
	if err := syscall.Fstat(int(f.Fd()), &e.reviewed); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != Digest {
		return errors.New("this is not the reviewed Kopia program")
	}
	return nil
}

func (e *Engine) cache() string { return filepath.Join(e.settings.Cache, "kopia") }

func (e *Engine) connection() []string {
	arguments := []string{"--path=" + e.settings.Repository, "--no-persist-credentials", "--cache-directory=" + e.cache(),
		"--override-hostname=" + e.settings.Computer, "--override-username=goreecloud"}
	if e.settings.SmallCache {
		arguments = append(arguments, "--content-cache-size-mb=100", "--content-cache-size-limit-mb=200",
			"--metadata-cache-size-mb=100", "--metadata-cache-size-limit-mb=200")
	}
	return arguments
}

// Close releases the lock and removes this connection's temporary settings.
func (e *Engine) Close() error {
	var err error
	if e.client != "" {
		err = os.RemoveAll(e.client)
	}
	for _, f := range []*os.File{e.binary, e.lock} {
		if f != nil {
			f.Close() // Closing the lock file also releases it.
		}
	}
	e.client, e.binary, e.lock, e.passphrase = "", nil, nil, ""
	return err
}

// command starts the very file that was checked, not whatever is at its path
// now. The passphrase goes through the environment, which other accounts cannot
// read, and never through the arguments, which they can.
func (e *Engine) command(ctx context.Context, arguments ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "/proc/self/fd/3", append([]string{
		"--config-file=" + filepath.Join(e.client, "repository.config"), "--no-use-keyring", "--disable-file-logging", "--no-progress"}, arguments...)...)
	c.ExtraFiles = []*os.File{e.binary}
	c.Dir = e.client
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + e.client, "XDG_CONFIG_HOME=" + e.client, "XDG_CACHE_HOME=" + e.client, "TMPDIR=" + e.client,
		"KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_PASSWORD=" + e.passphrase}
	c.WaitDelay = 10 * time.Second
	return c
}

func (e *Engine) run(ctx context.Context, arguments ...string) ([]byte, error) {
	if e.binary == nil {
		return nil, errors.New("repository connection is closed")
	}
	var now syscall.Stat_t
	if err := syscall.Fstat(int(e.binary.Fd()), &now); err != nil {
		return nil, err
	}
	if now.Size != e.reviewed.Size || now.Mtim != e.reviewed.Mtim || now.Ctim != e.reviewed.Ctim {
		return nil, errors.New("the Kopia program changed after it was checked")
	}
	c := e.command(ctx, arguments...)
	message := &tail{limit: maxErrorText}
	c.Stderr = message
	out, err := c.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		text := strings.ReplaceAll(string(message.b), e.passphrase, "[hidden]")
		e.saveError(text)
		return nil, ErrFailed
	}
	return out, nil
}

// saveError keeps the last failure for the owner. It is best effort.
func (e *Engine) saveError(text string) {
	b := make([]byte, 8)
	rand.Read(b)
	temporary := filepath.Join(e.settings.State, errorFile+"."+hex.EncodeToString(b))
	if os.WriteFile(temporary, []byte(text), 0o600) != nil || os.Rename(temporary, filepath.Join(e.settings.State, errorFile)) != nil {
		os.Remove(temporary)
	}
}

// tail keeps the end of a possibly endless message.
type tail struct {
	b     []byte
	limit int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if extra := len(t.b) - t.limit; extra > 0 {
		t.b = append(t.b[:0], t.b[extra:]...)
	}
	return len(p), nil
}

type policy struct {
	Target struct {
		Host string `json:"host"`
		User string `json:"userName"`
		Path string `json:"path"`
	} `json:"target"`
	Retention struct {
		KeepLatest      int  `json:"keepLatest"`
		IgnoreIdentical bool `json:"ignoreIdenticalSnapshots"`
	} `json:"retention"`
	Files  map[string]json.RawMessage `json:"files"`
	Errors struct {
		IgnoreFiles   bool `json:"ignoreFileErrors"`
		IgnoreFolders bool `json:"ignoreDirectoryErrors"`
	} `json:"errorHandling"`
	Actions map[string]json.RawMessage `json:"actions"`
}

func (p policy) safe() bool {
	if p.Target.Host != "" || p.Target.User != "" || p.Target.Path != "" { // Would override the global one.
		return false
	}
	if p.Retention.KeepLatest < keepEverything || p.Retention.IgnoreIdentical || p.Errors.IgnoreFiles || p.Errors.IgnoreFolders || len(p.Actions) != 0 {
		return false
	}
	// Both must be stated: without them, Kopia leaves files out by default.
	var ignoreFiles []string
	if string(p.Files["ignoreCacheDirs"]) != "false" || json.Unmarshal(p.Files["ignoreDotFiles"], &ignoreFiles) != nil || !slices.Equal(ignoreFiles, []string{noIgnoreFile}) {
		return false
	}
	for setting, value := range p.Files {
		if setting == "ignoreDotFiles" {
			continue
		}
		if v := string(value); v != "false" && v != "null" && v != "[]" && v != "0" {
			return false // Every other setting here exists to leave files out.
		}
	}
	return true
}

func (e *Engine) checkSettings(ctx context.Context) error {
	b, err := e.run(ctx, "policy", "list", "--json")
	if err != nil {
		return err
	}
	var found []policy
	if err := json.Unmarshal(b, &found); err != nil {
		return errors.New("repository settings cannot be read")
	}
	if len(found) != 1 || !found[0].safe() {
		return ErrUnsafeSettings
	}
	return nil
}

func (e *Engine) Revision() string { return Revision }

func (e *Engine) RepositoryID(ctx context.Context) (string, error) {
	b, err := e.run(ctx, "repository", "status", "--json")
	if err != nil {
		return "", err
	}
	var status struct {
		ID string `json:"uniqueIDHex"`
	}
	if err := json.Unmarshal(b, &status); err != nil || !opaque.MatchString(status.ID) {
		return "", errors.New("repository identity unavailable")
	}
	return status.ID, nil
}

type snapshot struct {
	ID         string            `json:"id"`
	Incomplete string            `json:"incompleteReason"`
	Start      time.Time         `json:"startTime"`
	Tags       map[string]string `json:"tags"`
	Source     struct {
		Host string `json:"host"`
		Path string `json:"path"`
	} `json:"source"`
	Stats struct {
		Errors  int `json:"errorCount"`
		Ignored int `json:"ignoredErrorCount"`
	} `json:"stats"`
	Root struct {
		Summary struct {
			Size    int64 `json:"size"`
			Files   int   `json:"files"`
			Links   int   `json:"symlinks"`
			Folders int   `json:"dirs"`
			Failed  int   `json:"numFailed"`
		} `json:"summ"`
	} `json:"rootEntry"`
}

func (e *Engine) list(ctx context.Context) ([]snapshot, error) {
	b, err := e.run(ctx, "snapshot", "list", "--all", "--incomplete", "--json")
	if err != nil {
		return nil, err
	}
	var found []snapshot
	if err := json.Unmarshal(b, &found); err != nil {
		return nil, errors.New("snapshot list cannot be read")
	}
	return found, nil
}

// BackUp checks the settings again, because another computer may have changed
// them. It reads every file, so a change that kept the size and time is seen. The
// new snapshot is found by comparing the list before and after.
func (e *Engine) BackUp(ctx context.Context, folder, runID string) (job.Stored, error) {
	var none job.Stored
	if e.settings.ReadOnly {
		return none, errors.New("this connection is read-only")
	}
	if !opaque.MatchString(runID) || !filepath.IsAbs(folder) {
		return none, errors.New("invalid backup request")
	}
	if err := e.checkSettings(ctx); err != nil {
		return none, err
	}
	before, err := e.list(ctx)
	if err != nil {
		return none, err
	}
	if _, err := e.run(ctx, "snapshot", "create", folder, "--tags=run:"+runID, "--fail-fast", "--force-hash=100"); err != nil {
		return none, err
	}
	after, err := e.list(ctx)
	if err != nil {
		return none, err
	}
	known := func(list []snapshot, s snapshot) bool {
		return slices.ContainsFunc(list, func(o snapshot) bool { return o.ID == s.ID })
	}
	added := slices.DeleteFunc(slices.Clone(after), func(s snapshot) bool { return known(before, s) })
	if len(added) != 1 || !opaque.MatchString(added[0].ID) {
		return none, errors.New("new snapshot not identified")
	}
	s := added[0]
	stored := job.Stored{ID: s.ID, Files: s.Root.Summary.Files, Bytes: s.Root.Summary.Size, Folders: s.Root.Summary.Folders, Links: s.Root.Summary.Links}
	if s.Incomplete != "" || s.Stats.Errors != 0 || s.Stats.Ignored != 0 || s.Root.Summary.Failed != 0 {
		return stored, errors.New("snapshot is incomplete")
	}
	if slices.ContainsFunc(before, func(old snapshot) bool { return !known(after, old) }) {
		return stored, errors.New("an earlier backup disappeared")
	}
	return stored, nil
}

// Newest returns the last snapshot of each run, newest run first. In a finished
// run that is its record. job.Runner.Describe tells whether it really is.
func (e *Engine) Newest(ctx context.Context) ([]string, error) {
	all, err := e.list(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(all, func(a, b snapshot) int { return b.Start.Compare(a.Start) })
	seen := map[string]bool{}
	var ids []string
	for _, s := range all {
		if run := s.Tags["tag:run"]; run != "" && !seen[run] && opaque.MatchString(s.ID) {
			seen[run] = true
			ids = append(ids, s.ID)
		}
	}
	return ids, nil
}

// Snapshots lists everything in the repository, whoever made it.
func (e *Engine) Snapshots(ctx context.Context) ([]retention.Snapshot, error) {
	all, err := e.list(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]retention.Snapshot, 0, len(all))
	for _, s := range all {
		if !opaque.MatchString(s.ID) {
			return nil, errors.New("snapshot list cannot be read")
		}
		out = append(out, retention.Snapshot{ID: s.ID, RunID: s.Tags["tag:run"], Computer: s.Source.Host, Source: s.Source.Path, Start: s.Start})
	}
	return out, nil
}

// TopNames lists the names at the top of a snapshot.
func (e *Engine) TopNames(ctx context.Context, id string) ([]string, error) {
	if !opaque.MatchString(id) {
		return nil, errors.New("invalid snapshot identifier")
	}
	b, err := e.run(ctx, "ls", id)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"), nil
}

// Retention is a connection that may also delete snapshots. Jobs never get one.
type Retention struct{ *Engine }

var _ retention.Remover = Retention{}

// OpenRetention connects for removing old backups.
func OpenRetention(ctx context.Context, s Settings) (Retention, error) {
	if s.ReadOnly {
		return Retention{}, errors.New("this connection is read-only")
	}
	e, err := Open(ctx, s)
	return Retention{e}, err
}

// Remove deletes one snapshot from the list. Kopia frees the space later, during
// maintenance, and only for data that no other snapshot uses.
func (r Retention) Remove(ctx context.Context, id string) error {
	if !opaque.MatchString(id) {
		return errors.New("invalid snapshot identifier")
	}
	_, err := r.run(ctx, "snapshot", "delete", id, "--delete")
	return err
}

// Verify reads back all data of the given snapshots.
func (e *Engine) Verify(ctx context.Context, snapshots ...string) error {
	if len(snapshots) == 0 || slices.ContainsFunc(snapshots, func(id string) bool { return !opaque.MatchString(id) }) {
		return errors.New("invalid snapshot identifier") // None would mean all.
	}
	if err := e.forget(ctx); err != nil {
		return err
	}
	_, err := e.run(ctx, append([]string{"snapshot", "verify", "--verify-files-percent=100"}, snapshots...)...)
	return err
}

// forget empties the cache. Kopia would otherwise check its own copies and
// report success although the repository is damaged.
func (e *Engine) forget(ctx context.Context) error {
	_, err := e.run(ctx, "cache", "clear")
	return err
}

// Variables only so that tests can reach them with few files.
var (
	// maxNew is where naming each new file stops being worth it.
	maxNew = 20_000
	// maxNamed keeps one command well below the limit for its arguments.
	maxNamed = 1000
)

// VerifyNew tells files apart by the identifier of their contents. Files with
// the same one share the same data in the repository.
func (e *Engine) VerifyNew(ctx context.Context, known, tree, record string) (all bool, _ error) {
	for _, id := range []string{known, tree, record} {
		if !opaque.MatchString(id) {
			return false, errors.New("invalid snapshot identifier")
		}
	}
	if err := e.forget(ctx); err != nil {
		return false, err
	}
	list, err := e.list(ctx)
	if err != nil {
		return false, err
	}
	old, haveOld, err := e.contents(ctx, list, known)
	if err != nil {
		return false, err
	}
	now, haveNow, err := e.contents(ctx, list, tree)
	if err != nil {
		return false, err
	}
	var added []string
	for id := range now {
		if !old[id] {
			added = append(added, id)
		}
	}
	if !haveOld || !haveNow || len(added) > maxNew {
		return true, e.Verify(ctx, tree, record)
	}
	slices.Sort(added)
	// Without a percentage, this reads the folder listings and looks up the rest.
	if _, err := e.run(ctx, "snapshot", "verify", "--verify-files-percent=0", tree); err != nil {
		return false, err
	}
	for first := true; first || len(added) > 0; first = false {
		n := min(len(added), maxNamed)
		arguments := []string{"snapshot", "verify", "--verify-files-percent=100", record}
		for _, id := range added[:n] {
			arguments = append(arguments, "--file-id="+id)
		}
		if _, err := e.run(ctx, arguments...); err != nil {
			return false, err
		}
		added = added[n:]
	}
	return false, nil
}

var object = regexp.MustCompile("^[A-Za-z]{0,8}[0-9a-f]{32,128}$")

// contents returns the identifiers of all file contents in a snapshot. It returns
// false if the snapshot is gone or its listing does not add up.
func (e *Engine) contents(ctx context.Context, list []snapshot, id string) (map[string]bool, bool, error) {
	i := slices.IndexFunc(list, func(s snapshot) bool { return s.ID == id })
	if i < 0 {
		return nil, false, nil
	}
	b, err := e.run(ctx, "ls", "--recursive", "--show-object-id", id)
	if err != nil {
		return nil, false, err
	}
	found, entries := map[string]bool{}, 0
	for line := range strings.Lines(string(b)) {
		// A line is an identifier and a path that starts with the snapshot. Any
		// other line is the rest of a name with a line break in it.
		o, path, ok := strings.Cut(line, " ")
		if !ok || !object.MatchString(o) || !strings.HasPrefix(strings.TrimLeft(path, " "), id+"/") {
			continue
		}
		entries++
		if !strings.HasPrefix(strings.TrimLeft(o, "I"), "k") { // Kopia's mark for a folder.
			found[o] = true
		}
	}
	s := list[i].Root.Summary
	return found, entries == s.Files+s.Links+s.Folders-1, nil
}

// Restore writes a snapshot to a folder that does not exist yet.
func (e *Engine) Restore(ctx context.Context, id, target string) error {
	if !opaque.MatchString(id) || !filepath.IsAbs(target) {
		return errors.New("invalid restore request")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return errors.New("restore target already exists")
	}
	_, err := e.run(ctx, "snapshot", "restore", id, target, "--skip-owners",
		"--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks")
	return err
}
