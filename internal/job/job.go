// Package job defines what one backup must prove before it may report success,
// and what one recovery must prove before restored files may be used.
//
// A Runner owns those rules. An Engine only stores and returns data. The Runner
// never deletes a snapshot: removal needs separate retention authority.
//
// Results hold counts and opaque identifiers, never paths or file names.
package job

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/strictjson"
)

const Version = 1

// Engine is the whole surface an adapter may offer. One engine owns each
// repository format. Every error means the operation did not succeed.
type Engine interface {
	// Revision is the exact source revision of the qualified engine.
	Revision() string
	// RepositoryID reads the identity from the repository itself, every time.
	RepositoryID(ctx context.Context) (string, error)
	// BackUp stores folder and reports what the new snapshot really contains, as
	// recorded in the snapshot itself. It must fail, not warn, if any part it
	// supports cannot be read or stored. If it fails after making a snapshot, it
	// still returns the identifier.
	BackUp(ctx context.Context, folder, runID string) (Stored, error)
	// Verify reads back and checks all data of the given snapshots. It must read
	// the repository itself. A cache would hide damage there.
	Verify(ctx context.Context, snapshots ...string) error
	// VerifyNew does the same for record, for every folder listing of tree, and
	// for those files of tree that the snapshot known does not have. It confirms
	// that the data of the other files is still present, without reading it. If it
	// cannot tell them apart, it checks all of tree and returns true.
	VerifyNew(ctx context.Context, known, tree, record string) (all bool, err error)
	// TopNames lists the names at the top of a snapshot without restoring it.
	TopNames(ctx context.Context, snapshot string) ([]string, error)
	// Restore writes a snapshot to target, which does not exist yet.
	Restore(ctx context.Context, snapshot, target string) error
}

// Stored describes the contents of one snapshot. Folders includes the top one.
type Stored struct {
	ID      string
	Files   int
	Bytes   int64
	Folders int
	Links   int
}

// Observer reports what is really attached at the destination right now. It must
// identify the device itself, not trust a path, label or saved setting.
type Observer interface {
	Observe(ctx context.Context) (recovery.DestinationObservation, error)
}

// Pauser stops whatever writes to the source while it is read, and starts it
// again. Both may be called more than once.
type Pauser interface {
	Pause(ctx context.Context) error
	// Resume must work after a run was stopped, so it gets no context.
	Resume() error
}

// Spec is one versioned backup job. Identifiers are opaque: no paths or names.
type Spec struct {
	Version       int    `json:"version"`
	JobID         string `json:"job_id"`
	DestinationID string `json:"destination_id"`
	RepositoryID  string `json:"repository_id"`
	// MaxSeconds bounds the whole run, including checks and further attempts.
	MaxSeconds int `json:"max_seconds"`
	// Attempts is how often to try when the source changes during a backup.
	Attempts int `json:"attempts"`
	// Accept lists losses the owner has knowingly agreed to. Anything else that
	// the engine might lose stops the job before it writes.
	Accept []fidelity.HazardKind `json:"accept"`
}

var opaque = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
var revision = regexp.MustCompile("^[0-9a-f]{40}$")

// acceptable excludes name-encoding on purpose: such files can overwrite each
// other, so accepting it could silently lose content.
var acceptable = []fidelity.HazardKind{fidelity.HardLink, fidelity.SpecialFile, fidelity.UnsupportedAttribute}

func (s Spec) Validate() error {
	switch {
	case s.Version != Version:
		return errors.New("unsupported job version")
	case !opaque.MatchString(s.JobID) || !opaque.MatchString(s.DestinationID) || !opaque.MatchString(s.RepositoryID):
		return errors.New("job, destination and repository need opaque identifiers")
	case s.MaxSeconds < 1 || s.MaxSeconds > 7*24*3600:
		return errors.New("time limit must be between one second and seven days")
	case s.Attempts < 1 || s.Attempts > 10:
		return errors.New("attempts must be between 1 and 10")
	}
	for i, kind := range s.Accept {
		if !slices.Contains(acceptable, kind) {
			return errors.New("this kind of loss cannot be accepted")
		}
		if slices.Contains(s.Accept[:i], kind) {
			return errors.New("accepted loss listed twice")
		}
	}
	return nil
}

// DecodeSpec reads exactly one job and rejects unknown fields, so a misspelled
// or newer safety setting is never silently ignored.
func DecodeSpec(b []byte) (Spec, error) {
	var s Spec
	if err := strictjson.Unmarshal(b, &s); err != nil {
		return Spec{}, errors.New("invalid job document")
	}
	return s, s.Validate()
}

type State string

const (
	Refused   State = "refused"   // A rule stopped the job before it wrote anything.
	Failed    State = "failed"    // Something was attempted and must not be relied on.
	Canceled  State = "canceled"  // Stopped on request.
	Succeeded State = "succeeded" // Every check passed.
)

// Reason is a fixed code that is safe to show, log or send.
type Reason string

const (
	InvalidJob         Reason = "invalid-job"
	UnsafeStaging      Reason = "unsafe-staging"
	WrongDestination   Reason = "wrong-destination"
	WrongRepository    Reason = "wrong-repository"
	SourceUnreadable   Reason = "source-unreadable"
	LossNotAccepted    Reason = "loss-not-accepted"
	SourceChanged      Reason = "source-changed"
	NotPaused          Reason = "not-paused"
	PauseTooLong       Reason = "pause-too-long"
	EngineFailed       Reason = "engine-failed"
	IncompleteBackup   Reason = "incomplete-backup" // The engine left something out.
	VerificationFailed Reason = "verification-failed"
	TimedOut           Reason = "timed-out"
	Stopped            Reason = "stopped"
	TargetExists       Reason = "target-exists"
	InvalidRecord      Reason = "invalid-record"
	RestoreMismatch    Reason = "restore-mismatch"
	StorageError       Reason = "storage-error"
)

// Failure carries a safe reason. Its cause may name private files, so show or
// log the cause only where the backed-up data itself may be seen.
type Failure struct {
	Reason Reason
	cause  error
}

func (f *Failure) Error() string { return string(f.Reason) }
func (f *Failure) Unwrap() error { return f.cause }

// Result is the full account of one run.
type Result struct {
	Version        int                         `json:"version"`
	JobID          string                      `json:"job_id,omitempty"`
	RunID          string                      `json:"run_id"`
	State          State                       `json:"state"`
	Reason         Reason                      `json:"reason,omitempty"`
	Started        time.Time                   `json:"started"`
	Finished       time.Time                   `json:"finished"`
	Attempts       int                         `json:"attempts"`
	RecordSnapshot string                      `json:"record_snapshot,omitempty"` // Use this one to recover. Set only on success.
	Files          int                         `json:"files"`
	Bytes          int64                       `json:"bytes"`
	Hazards        map[fidelity.HazardKind]int `json:"hazards,omitempty"`
	// ChecksFailed counts checks that failed before one passed. The backup is as
	// good as any other, but the connection or the drive may not be.
	ChecksFailed int `json:"checks_failed,omitempty"`
	// Sockets were left out. They hold no data.
	Sockets int `json:"sockets,omitempty"`
	// TreeSnapshot holds the files. Set only on success.
	TreeSnapshot string `json:"tree_snapshot,omitempty"`
	// LastFullCheck is when all data of a backup of this source was last read
	// back. FullCheck means that this run did so. Both are set only on success.
	LastFullCheck time.Time `json:"last_full_check,omitzero"`
	FullCheck     bool      `json:"full_check,omitempty"`
	// PausedSeconds is how long the source was paused, in all attempts.
	PausedSeconds int `json:"paused_seconds,omitempty"`
	// StillPaused means that the last attempt to resume failed. The backup itself
	// may be good.
	StillPaused bool `json:"still_paused,omitempty"`
	// Unfinished lists snapshots this run made but cannot vouch for.
	Unfinished []string `json:"unfinished,omitempty"`
}

// Recovered describes a restored tree that matched its record.
type Recovered struct {
	RepositoryID       string
	RecordSnapshot     string
	Revision           string
	Files              int
	Bytes              int64
	AttributesRestored int
	Losses             map[fidelity.HazardKind]int // Accepted when the backup was made.
}

// RunInfo describes a finished run, as recorded inside the repository.
type RunInfo struct {
	RecordSnapshot string                      `json:"record_snapshot"`
	TreeSnapshot   string                      `json:"tree_snapshot"`
	JobID          string                      `json:"job_id"`
	RunID          string                      `json:"run_id"`
	Created        time.Time                   `json:"created"`
	Files          int                         `json:"files"`
	Bytes          int64                       `json:"bytes"`
	Losses         map[fidelity.HazardKind]int `json:"accepted_losses,omitempty"`
}

// Passport turns a proven recovery into portable evidence for signing. This
// passport version has no field for accepted losses, so it cannot describe a
// recovery that has any.
func (r Recovered) Passport(verifiedAt time.Time) (recovery.Passport, error) {
	if len(r.Losses) != 0 {
		return recovery.Passport{}, errors.New("recovery has accepted losses that a passport cannot state")
	}
	p := recovery.Passport{Version: recovery.PassportVersion, RepositoryID: r.RepositoryID, SnapshotID: r.RecordSnapshot, EngineRevision: r.Revision,
		VerifiedAt: verifiedAt, IntegrityPassed: true, RestorePassed: true, Files: uint64(r.Files), Bytes: uint64(r.Bytes)}
	if _, err := recovery.EncodePassport(p); err != nil {
		return recovery.Passport{}, err
	}
	return p, nil
}

// manifest ties a record to the tree snapshot it describes. It is stored beside
// the record in a second snapshot, made last: without it, a run never finished.
type manifest struct {
	Format       string                `json:"format"`
	Version      int                   `json:"version"`
	JobID        string                `json:"job_id"`
	RunID        string                `json:"run_id"`
	RepositoryID string                `json:"repository_id"`
	Revision     string                `json:"engine_revision"`
	TreeSnapshot string                `json:"tree_snapshot"`
	RecordSHA256 string                `json:"record_sha256"`
	Accepted     []fidelity.HazardKind `json:"accepted"`
	Created      time.Time             `json:"created"`
}

// ManifestName is the file that marks a snapshot as the record of a finished run.
const ManifestName = "run.json"

const manifestFormat = "goreecloud-backup-run"

func (m manifest) valid(repositoryID string) bool {
	return m.Format == manifestFormat && m.Version == Version && m.RepositoryID == repositoryID &&
		opaque.MatchString(m.JobID) && opaque.MatchString(m.RunID) && opaque.MatchString(m.TreeSnapshot) && revision.MatchString(m.Revision) &&
		!slices.ContainsFunc(m.Accepted, func(k fidelity.HazardKind) bool { return !slices.Contains(acceptable, k) })
}

func count(hazards []fidelity.Hazard) map[fidelity.HazardKind]int {
	if len(hazards) == 0 {
		return nil
	}
	n := map[fidelity.HazardKind]int{}
	for _, h := range hazards {
		n[h.Kind]++
	}
	return n
}
