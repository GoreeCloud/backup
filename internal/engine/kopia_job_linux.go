package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/recovery"
)

// jobEngine lets the job contract drive Kopia inside a disposable drill. It is
// not exported and can only be built from a drill, so it cannot reach a real
// repository.
type jobEngine struct {
	drill
	client string
}

func (e jobEngine) Revision() string { return KopiaRevision }

func (e jobEngine) RepositoryID(ctx context.Context) (string, error) {
	return e.repositoryID(ctx, e.client)
}

func (e jobEngine) list(ctx context.Context) ([]snapshot, error) {
	raw, err := e.run(ctx, e.client, e.password, "snapshot", "list", "--all", "--incomplete", "--json")
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var found []snapshot
	return found, json.Unmarshal(raw, &found)
}

// BackUp identifies the new snapshot by comparing the list before and after,
// because a repeated attempt has the same folder and run.
func (e jobEngine) BackUp(ctx context.Context, folder, runID string) (string, error) {
	before, err := e.list(ctx)
	if err != nil {
		return "", err
	}
	if _, err := e.run(ctx, e.client, e.password, "snapshot", "create", folder, "--tags=run:"+runID, "--fail-fast", "--parallel=1"); err != nil {
		return "", err
	}
	after, err := e.list(ctx)
	if err != nil {
		return "", err
	}
	added := slices.DeleteFunc(after, func(s snapshot) bool {
		return slices.ContainsFunc(before, func(old snapshot) bool { return old.ID == s.ID })
	})
	if len(added) != 1 || !opaque.MatchString(added[0].ID) {
		return "", errors.New("new snapshot not identified")
	}
	if added[0].IncompleteReason != "" || added[0].Stats.Errors != 0 {
		return added[0].ID, errors.New("snapshot is incomplete")
	}
	return added[0].ID, nil
}

func (e jobEngine) Verify(ctx context.Context, snapshots ...string) error {
	_, err := e.run(ctx, e.client, e.password, append([]string{"snapshot", "verify", "--verify-files-percent=100", "--parallel=1", "--file-parallelism=1"}, snapshots...)...)
	return err
}

func (e jobEngine) Restore(ctx context.Context, id, target string) error {
	_, err := e.run(ctx, e.client, e.password, "snapshot", "restore", id, target,
		"--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks", "--parallel=1")
	return err
}

// syntheticDrive stands in for real device identification, which is not built.
type syntheticDrive struct{}

func (syntheticDrive) Observe(context.Context) (recovery.DestinationObservation, error) {
	return recovery.DestinationObservation{ExpectedID: "synthetic", ObservedID: "synthetic", Mounted: true, External: true, Writable: true}, nil
}

// QualifyJob runs the job contract with real Kopia on a disposable fixture:
// refusal of an unaccepted loss, a backup, a recovery by a separate read-only
// client that knows only the repository and the finished run, and detection of
// damaged data by the same verification call.
func QualifyJob(ctx context.Context, binary string) (job.Result, job.Recovered, error) {
	var none job.Recovered
	d, remove, err := openDrill(ctx, binary)
	if err != nil {
		return job.Result{}, none, err
	}
	defer remove()
	if err := errors.Join(writeFixture(d.path("source")), os.Mkdir(d.path("staging"), 0o700)); err != nil {
		return job.Result{}, none, err
	}
	repository, err := d.createRepository(ctx)
	if err != nil {
		return job.Result{}, none, err
	}
	spec := job.Spec{Version: job.Version, JobID: "synthetic-job", DestinationID: "synthetic", RepositoryID: repository, MaxSeconds: 120, Attempts: 1}
	writer := job.Runner{Engine: jobEngine{d, "source-client"}, Destination: syntheticDrive{}, Staging: d.path("staging")}

	pipe := d.path("source", "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		return job.Result{}, none, err
	}
	var failure *job.Failure
	if refused, err := writer.Run(ctx, spec, d.path("source")); !errors.As(err, &failure) || failure.Reason != job.LossNotAccepted || refused.State != job.Refused {
		return refused, none, errors.New("unaccepted loss was not refused")
	}
	if _, err := d.snapshots(ctx, 0); err != nil {
		return job.Result{}, none, errors.New("refused job wrote a snapshot")
	}
	if err := os.Remove(pipe); err != nil {
		return job.Result{}, none, err
	}

	result, err := writer.Run(ctx, spec, d.path("source"))
	if err != nil {
		return result, none, fmt.Errorf("job: %w", err)
	}
	if _, err := d.snapshots(ctx, 2); err != nil {
		return result, none, err
	}
	want, err := fidelity.Capture(ctx, d.path("source"))
	if err != nil {
		return result, none, err
	}
	if err := d.connect(ctx, "recovery-client", d.password); err != nil {
		return result, none, fmt.Errorf("connect: %w", err)
	}
	reader := job.Runner{Engine: jobEngine{d, "recovery-client"}, Staging: d.path("staging")}
	recovered, err := reader.Recover(ctx, repository, result.RecordSnapshot, d.path("recovered"))
	if err != nil {
		return result, none, fmt.Errorf("recover: %w", err)
	}
	// Check against the live source too, not only the record the job stored.
	if left, err := fidelity.Compare(ctx, d.path("recovered"), want); err != nil || len(left) != 0 {
		return result, none, errors.New("recovered tree differs from the source")
	}

	// The contract trusts Verify, so prove this exact call notices damage. Each
	// client starts with an empty cache, and the first shows the call can pass.
	for _, client := range []string{"sound-client", "damaged-client"} {
		if err := d.connect(ctx, client, d.password); err != nil {
			return result, none, fmt.Errorf("connect: %w", err)
		}
	}
	made, err := d.snapshots(ctx, 2)
	if err != nil {
		return result, none, err
	}
	if err := (jobEngine{d, "sound-client"}).Verify(ctx, made[0].ID, made[1].ID); err != nil {
		return result, none, fmt.Errorf("verify: %w", err)
	}
	packs, err := d.packs()
	if err != nil || len(packs) == 0 {
		return result, none, errors.New("fixture data files not found")
	}
	if err := alter(packs); err != nil {
		return result, none, err
	}
	if err := mustReject((jobEngine{d, "damaged-client"}).Verify(ctx, made[0].ID, made[1].ID), "damaged data passed the job's verification"); err != nil {
		return result, none, err
	}
	return result, recovered, nil
}
