package job

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/strictjson"
)

const (
	recordName   = "record.jsonl"
	manifestName = ManifestName
)

// Runner applies the contract. It does not stop two runs from overlapping; the
// caller must hold a lock for the repository.
type Runner struct {
	Engine      Engine
	Destination Observer
	// Staging is an existing private folder in memory. Records name files, so
	// they must not reach a disk outside the encrypted repository.
	Staging string
	// Pauser is optional. Without one, pause anything that writes to the source
	// before Run; a change is detected, not merged.
	Pauser Pauser
	// MaxPause ends the attempt, not only the pause: a longer pause would do more
	// harm than a missed backup.
	MaxPause time.Duration
	// WarmUp first copies the source while it is in use, so that the pause only
	// has to cover what changed since. That copy is never relied on.
	WarmUp bool
	// Checked is optional. With it, a run reads back only what is new.
	Checked *Checked
	// CheckAgain says how long to wait before each further check, if one fails. A
	// connection that was lost for a moment must not cost a finished backup.
	CheckAgain []time.Duration
}

// Checked names an earlier successful run of the same source. Everything it
// holds was read back once, by that run or by those before it.
type Checked struct {
	TreeSnapshot string
	FullCheck    time.Time
}

// Run makes one backup of source. Only a Succeeded result may be relied on.
func (r Runner) Run(ctx context.Context, spec Spec, source string) (Result, error) {
	result := Result{Version: Version, JobID: spec.JobID, RunID: randomID(), Started: time.Now().UTC()}
	if err := spec.Validate(); err != nil {
		result.JobID = "" // Not known to be safe to repeat.
		result.State, result.Reason, result.Finished = Refused, InvalidJob, time.Now().UTC()
		return result, &Failure{InvalidJob, err}
	}
	limited, cancel := context.WithTimeout(ctx, time.Duration(spec.MaxSeconds)*time.Second)
	defer cancel()
	wrote, failure := r.run(limited, spec, source, &result)
	result.Finished = time.Now().UTC()
	if failure == nil {
		result.State = Succeeded
		return result, nil
	}
	failure = interrupted(ctx, limited, failure)
	result.Reason, result.State = failure.Reason, Refused
	if wrote {
		result.State = Failed
	}
	if failure.Reason == Stopped {
		result.State = Canceled
	}
	return result, failure
}

// interrupted reports a stop or time limit as such, whatever it broke on the way.
func interrupted(caller, limited context.Context, f *Failure) *Failure {
	if errors.Is(caller.Err(), context.Canceled) {
		return &Failure{Stopped, f}
	}
	if limited.Err() != nil {
		return &Failure{TimedOut, f}
	}
	return f
}

func (r Runner) run(ctx context.Context, spec Spec, source string, result *Result) (wrote bool, _ *Failure) {
	if err := checkStaging(r.Staging); err != nil {
		return false, &Failure{UnsafeStaging, err}
	}
	if f := r.checkDestination(ctx, spec); f != nil {
		return false, f
	}
	if !revision.MatchString(r.Engine.Revision()) {
		return false, &Failure{EngineFailed, errors.New("engine revision unknown")}
	}
	var last *Failure
	for result.Attempts < spec.Attempts && ctx.Err() == nil {
		result.Attempts++
		began, f := r.attempt(ctx, spec, source, result)
		wrote = wrote || began
		if f == nil || f.Reason != SourceChanged {
			return wrote, f
		}
		last = f
	}
	if last == nil {
		last = &Failure{TimedOut, ctx.Err()}
	}
	return wrote, last
}

// checkDestination runs before and after writing, so a drive that was swapped or
// removed during the run cannot end in success.
func (r Runner) checkDestination(ctx context.Context, spec Spec) *Failure {
	seen, err := r.Destination.Observe(ctx)
	if err != nil || seen.ExpectedID != spec.DestinationID || !recovery.DestinationEligible(seen) {
		return &Failure{WrongDestination, err}
	}
	id, err := r.Engine.RepositoryID(ctx)
	if err != nil || id != spec.RepositoryID {
		return &Failure{WrongRepository, err}
	}
	return nil
}

// warmUp copies the source while it is in use. The same rules decide whether
// anything may be written at all.
func (r Runner) warmUp(ctx context.Context, spec Spec, source string, known *fidelity.Known, result *Result) (wrote bool, _ *Failure) {
	seen, _, f := r.captureSource(ctx, source, known)
	if f == nil {
		f = accepted(seen, spec)
	}
	if f != nil && f.Reason != SourceChanged {
		return false, f
	}
	got, err := r.Engine.BackUp(ctx, source, result.RunID)
	if opaque.MatchString(got.ID) {
		result.Unfinished = append(result.Unfinished, got.ID)
	}
	if ctx.Err() != nil {
		return true, &Failure{EngineFailed, err}
	}
	return true, nil // Any other error may come from the source being in use.
}

func accepted(r fidelity.Record, spec Spec) *Failure {
	for _, h := range r.Hazards() {
		if !slices.Contains(spec.Accept, h.Kind) {
			return &Failure{LossNotAccepted, nil}
		}
	}
	return nil
}

// readPaused makes the snapshot of the files. The source is paused for exactly as
// long as it is being read, and always resumed, whatever happens on the way.
func (r Runner) readPaused(ctx context.Context, spec Spec, source string, known *fidelity.Known, result *Result) (_ fidelity.Record, tree string, wrote bool, f *Failure) {
	if r.Pauser == nil {
		return r.read(ctx, spec, source, nil, result)
	}
	began := time.Now()
	defer func() {
		result.StillPaused = r.Pauser.Resume() != nil
		result.PausedSeconds += int(time.Since(began).Round(time.Second).Seconds())
	}()
	limited, cancel := context.WithTimeout(ctx, r.MaxPause)
	defer cancel()
	defer func() {
		if f != nil && limited.Err() != nil { // Run still reports a stop as such.
			f = &Failure{PauseTooLong, f}
		}
	}()
	if err := r.Pauser.Pause(limited); err != nil {
		return fidelity.Record{}, "", false, &Failure{NotPaused, err}
	}
	return r.read(limited, spec, source, known, result)
}

func (r Runner) read(ctx context.Context, spec Spec, source string, known *fidelity.Known, result *Result) (_ fidelity.Record, tree string, wrote bool, _ *Failure) {
	var none fidelity.Record
	before, seen, f := r.captureSource(ctx, source, known)
	if f != nil {
		return none, "", false, f
	}
	result.Hazards = count(before.Hazards())
	result.Files, result.Bytes = totals(before)
	result.Sockets = before.Sockets
	if f := accepted(before, spec); f != nil {
		return none, "", false, f
	}

	tree, stored := r.store(ctx, source, before, result)
	if stored != nil && stored.Reason != IncompleteBackup {
		return none, "", true, stored
	}
	after, _, f := r.captureSource(ctx, source, seen)
	if f != nil {
		return none, "", true, f
	}
	if len(fidelity.Diff(before, after)) != 0 {
		return none, "", true, &Failure{SourceChanged, nil} // Also explains a different count.
	}
	return before, tree, true, stored
}

func (r Runner) attempt(ctx context.Context, spec Spec, source string, result *Result) (wrote bool, _ *Failure) {
	var known *fidelity.Known
	if r.Pauser != nil {
		// Read as much as possible before the pause. A problem here only means that
		// the pause takes longer; anything real shows up again below.
		known, _ = fidelity.ReadAhead(ctx, source)
		if r.WarmUp && result.Attempts == 1 {
			if wrote, f := r.warmUp(ctx, spec, source, known, result); f != nil {
				return wrote, f
			}
			wrote = true
		}
	}
	before, tree, began, f := r.readPaused(ctx, spec, source, known, result)
	if wrote = wrote || began; f != nil {
		return wrote, f
	}
	// The source is in use again. Nothing from here on reads it.

	folder, err := os.MkdirTemp(r.Staging, "run-")
	if err != nil {
		return true, &Failure{StorageError, err}
	}
	defer os.RemoveAll(folder)
	digest, err := writeRecord(filepath.Join(folder, recordName), before)
	if err != nil {
		return true, &Failure{StorageError, err}
	}
	m := manifest{manifestFormat, Version, spec.JobID, result.RunID, spec.RepositoryID, r.Engine.Revision(), tree, digest, spec.Accept, time.Now().UTC()}
	b, err := json.Marshal(m)
	if err == nil {
		err = os.WriteFile(filepath.Join(folder, manifestName), b, 0o600)
	}
	if err != nil {
		return true, &Failure{StorageError, err}
	}
	if f := r.checkDestination(ctx, spec); f != nil {
		return true, f
	}
	described, err := fidelity.Capture(ctx, folder)
	if err != nil {
		return true, &Failure{StorageError, err}
	}
	record, f := r.store(ctx, folder, described, result)
	if f != nil {
		return true, f
	}
	all, f := r.check(ctx, spec, tree, record)
	for _, wait := range r.CheckAgain {
		if f == nil {
			break
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return true, f
		}
		result.ChecksFailed++
		all, f = r.check(ctx, spec, tree, record)
	}
	if f != nil {
		return true, f
	}
	if err := ctx.Err(); err != nil {
		return true, &Failure{TimedOut, err}
	}
	result.Unfinished = result.Unfinished[:len(result.Unfinished)-2] // Both are now vouched for.
	result.RecordSnapshot, result.TreeSnapshot, result.FullCheck = record, tree, all
	if result.LastFullCheck = time.Now().UTC(); !all {
		result.LastFullCheck = r.Checked.FullCheck
	}
	return true, nil
}

// check reads the backup back and makes sure that it came from the right place.
// Each check starts from the beginning, so one that passes proves everything.
func (r Runner) check(ctx context.Context, spec Spec, tree, record string) (all bool, _ *Failure) {
	var err error
	if r.Checked == nil {
		all, err = true, r.Engine.Verify(ctx, tree, record)
	} else {
		all, err = r.Engine.VerifyNew(ctx, r.Checked.TreeSnapshot, tree, record)
	}
	if err != nil {
		return false, &Failure{VerificationFailed, err}
	}
	return all, r.checkDestination(ctx, spec)
}

// store makes one snapshot and compares what it holds with what was there. An
// engine may skip files because of an ignore rule and still report success.
func (r Runner) store(ctx context.Context, folder string, want fidelity.Record, result *Result) (string, *Failure) {
	got, err := r.Engine.BackUp(ctx, folder, result.RunID)
	if opaque.MatchString(got.ID) {
		result.Unfinished = append(result.Unfinished, got.ID)
	} else if err == nil {
		err = errors.New("engine returned no snapshot identifier")
	}
	if err != nil {
		return "", &Failure{EngineFailed, err}
	}
	expected := Stored{ID: got.ID}
	expected.Files, expected.Bytes = totals(want)
	for _, e := range want.Entries {
		switch e.Kind {
		case fidelity.Dir:
			expected.Folders++
		case fidelity.Symlink:
			expected.Links++
		}
	}
	if got != expected {
		return got.ID, &Failure{IncompleteBackup, nil}
	}
	return got.ID, nil
}

// captureSource reads all of the source unless a Pauser stops whatever writes to
// it. Only then is it enough to read again what was touched since the last time.
func (r Runner) captureSource(ctx context.Context, source string, known *fidelity.Known) (_ fidelity.Record, seen *fidelity.Known, _ *Failure) {
	// An engine may store a link itself instead of the folder behind it.
	if info, err := os.Lstat(source); err != nil || !info.IsDir() || !filepath.IsAbs(source) {
		return fidelity.Record{}, nil, &Failure{SourceUnreadable, err}
	}
	var found fidelity.Record
	var err error
	if r.Pauser == nil {
		found, err = fidelity.Capture(ctx, source)
	} else {
		found, seen, err = fidelity.CaptureAgain(ctx, source, known)
	}
	if errors.Is(err, fidelity.ErrChanged) {
		return found, nil, &Failure{SourceChanged, err}
	}
	if err != nil {
		return found, nil, &Failure{SourceUnreadable, err}
	}
	return found, seen, nil
}

// Recover restores a finished run. The files appear at target only after they
// match the record. Until then they stay in target + ".unproven", which is left
// in place on failure because it may be the only copy someone has.
func (r Runner) Recover(ctx context.Context, repositoryID, recordSnapshot, target string) (Recovered, error) {
	out, f := r.recover(ctx, repositoryID, recordSnapshot, target)
	if f == nil {
		return out, nil
	}
	return Recovered{}, interrupted(ctx, ctx, f)
}

func (r Runner) recover(ctx context.Context, repositoryID, recordSnapshot, target string) (Recovered, *Failure) {
	var none Recovered
	if !opaque.MatchString(repositoryID) || !opaque.MatchString(recordSnapshot) || !filepath.IsAbs(target) {
		return none, &Failure{InvalidJob, nil}
	}
	target = filepath.Clean(target)
	if err := checkStaging(r.Staging); err != nil {
		return none, &Failure{UnsafeStaging, err}
	}
	unproven := target + ".unproven"
	for _, path := range []string{target, unproven} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return none, &Failure{TargetExists, err}
		}
	}
	id, err := r.Engine.RepositoryID(ctx)
	if err != nil || id != repositoryID {
		return none, &Failure{WrongRepository, err}
	}
	m, record, f := r.readRecord(ctx, repositoryID, recordSnapshot)
	if f != nil {
		return none, f
	}
	if err := r.Engine.Restore(ctx, m.TreeSnapshot, unproven); err != nil {
		return none, &Failure{EngineFailed, err}
	}
	out := Recovered{RepositoryID: id, RecordSnapshot: recordSnapshot, Revision: m.Revision, Losses: count(record.Hazards())}
	out.Files, out.Bytes = totals(record)
	if out.AttributesRestored, err = fidelity.ApplyAttributes(ctx, unproven, record); err != nil {
		return none, &Failure{RestoreMismatch, err}
	}
	left, err := fidelity.Compare(ctx, unproven, record)
	if err != nil {
		return none, &Failure{RestoreMismatch, err}
	}
	for _, d := range left {
		if d.Field != "missing" || !isSpecial(record, d.Path) {
			return none, &Failure{RestoreMismatch, nil}
		}
	}
	// A rename cannot replace a file or a folder with anything in it.
	if err := os.Rename(unproven, target); err != nil {
		return none, &Failure{TargetExists, err}
	}
	return out, nil
}

// Describe reads what a finished run holds, without restoring its files. It
// needs only the repository, so it also works after the computer is lost.
func (r Runner) Describe(ctx context.Context, repositoryID, recordSnapshot string) (RunInfo, error) {
	if !opaque.MatchString(repositoryID) || !opaque.MatchString(recordSnapshot) {
		return RunInfo{}, &Failure{InvalidJob, nil}
	}
	if err := checkStaging(r.Staging); err != nil {
		return RunInfo{}, &Failure{UnsafeStaging, err}
	}
	m, record, f := r.readRecord(ctx, repositoryID, recordSnapshot)
	if f != nil {
		return RunInfo{}, interrupted(ctx, ctx, f)
	}
	info := RunInfo{RecordSnapshot: recordSnapshot, TreeSnapshot: m.TreeSnapshot, JobID: m.JobID, RunID: m.RunID, Created: m.Created, Losses: count(record.Hazards())}
	info.Files, info.Bytes = totals(record)
	return info, nil
}

// readRecord restores and checks the description of a run, in memory.
func (r Runner) readRecord(ctx context.Context, repositoryID, snapshot string) (manifest, fidelity.Record, *Failure) {
	var m manifest
	bad := func(err error) (manifest, fidelity.Record, *Failure) {
		return manifest{}, fidelity.Record{}, &Failure{InvalidRecord, err}
	}
	// Records are restored to memory. The files of a backup may be far larger
	// than memory, so make sure that this is a record first.
	names, err := r.Engine.TopNames(ctx, snapshot)
	if err != nil {
		return manifest{}, fidelity.Record{}, &Failure{EngineFailed, err}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{recordName, manifestName}) {
		return bad(errors.New("this snapshot holds something else"))
	}
	folder, err := os.MkdirTemp(r.Staging, "recover-")
	if err != nil {
		return manifest{}, fidelity.Record{}, &Failure{StorageError, err}
	}
	defer os.RemoveAll(folder)
	restored := filepath.Join(folder, "record")
	if err := r.Engine.Restore(ctx, snapshot, restored); err != nil {
		return manifest{}, fidelity.Record{}, &Failure{EngineFailed, err}
	}
	root, err := os.OpenRoot(restored)
	if err != nil {
		return bad(err)
	}
	defer root.Close()
	f, err := root.Open(manifestName)
	if err != nil {
		return bad(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return bad(err)
	}
	if err := strictjson.Unmarshal(b, &m); err != nil {
		return bad(err)
	}
	if !m.valid(repositoryID) {
		return bad(errors.New("manifest does not describe this repository"))
	}
	stored, err := root.Open(recordName)
	if err != nil {
		return bad(err)
	}
	defer stored.Close()
	record, digest, err := fidelity.Decode(stored)
	if err != nil {
		return bad(err)
	}
	if digest != m.RecordSHA256 {
		return bad(errors.New("record does not belong to this manifest"))
	}
	for _, h := range record.Hazards() {
		if !slices.Contains(m.Accepted, h.Kind) {
			return bad(errors.New("record holds a loss nobody accepted"))
		}
	}
	return m, record, nil
}

func isSpecial(r fidelity.Record, path string) bool {
	return slices.ContainsFunc(r.Entries, func(e fidelity.Entry) bool { return e.Path == path && e.Kind == fidelity.Special })
}

func totals(r fidelity.Record) (files int, bytes int64) {
	for _, e := range r.Entries {
		if e.Kind == fidelity.File {
			files++
			bytes += e.Size
		}
	}
	return files, bytes
}

func writeRecord(path string, r fidelity.Record) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	digest, err := r.Encode(f)
	return digest, errors.Join(err, f.Close())
}

// checkStaging requires a real folder in memory that only its owner can open.
func checkStaging(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || int(raw.Uid) != os.Geteuid() {
		return errors.New("staging folder is not private")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return err
	}
	const tmpfs = 0x01021994
	if fs.Type != tmpfs {
		return errors.New("staging folder is not in memory")
	}
	return nil
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b) // Documented never to fail.
	return hex.EncodeToString(b)
}
