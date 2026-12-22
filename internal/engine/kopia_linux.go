package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/kopia"
	"github.com/GoreeCloud/backup/internal/recovery"
)

// The reviewed Kopia release, shared with the adapter.
const (
	KopiaRevision = kopia.Revision
	KopiaDigest   = kopia.Digest
)

// Receipt describes one disposable qualification run. It says nothing about any
// other repository, storage device or real backup.
type Receipt struct {
	Revision              string
	RepositoryID          string
	SnapshotID            string
	Files                 int
	Bytes                 int64
	WrongPasswordRejected bool
	ReadOnlyRecovery      bool
	LostByEngine          int // Entries whose attributes were missing after a plain restore.
	AttributesRestored    int
	FidelityVerified      bool // No difference left from the independent record.
	InterruptionContained bool // A killed backup left no snapshot, and a retry worked.
	MissingDataDetected   bool
	DamagedDataDetected   bool
	CorruptFormatRejected bool
}

// Passport turns a fully successful receipt into portable recovery evidence.
func (r Receipt) Passport(verifiedAt time.Time) (recovery.Passport, error) {
	if !r.WrongPasswordRejected || !r.ReadOnlyRecovery || !r.FidelityVerified || !r.InterruptionContained ||
		!r.MissingDataDetected || !r.DamagedDataDetected || !r.CorruptFormatRejected {
		return recovery.Passport{}, errors.New("receipt is not a complete successful qualification")
	}
	p := recovery.Passport{Version: recovery.PassportVersion, RepositoryID: r.RepositoryID, SnapshotID: r.SnapshotID, EngineRevision: r.Revision,
		VerifiedAt: verifiedAt, IntegrityPassed: true, RestorePassed: true, Files: uint64(r.Files), Bytes: uint64(r.Bytes)}
	if _, err := recovery.EncodePassport(p); err != nil {
		return recovery.Passport{}, err
	}
	return p, nil
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func secret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

var opaque = regexp.MustCompile("^[a-zA-Z0-9]+$")

// drill holds one disposable RAM-backed fixture. Each client name has its own
// configuration and cache, so recovery never depends on the source's own state.
type drill struct {
	root, binary, password string
}

func (d drill) path(parts ...string) string {
	return filepath.Join(append([]string{d.root}, parts...)...)
}

func (d drill) command(ctx context.Context, client, password string, args ...string) *exec.Cmd {
	home := d.path(client)
	base := []string{"--config-file=" + filepath.Join(home, "repository.config"), "--no-use-keyring", "--disable-file-logging"}
	c := exec.CommandContext(ctx, d.binary, append(base, args...)...)
	c.Dir = d.root
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_CACHE_HOME=" + home, "TMPDIR=" + d.root,
		"KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_PASSWORD=" + password}
	return c
}

// run never returns engine output in an error, because it may name files.
func (d drill) run(ctx context.Context, client, password string, args ...string) ([]byte, error) {
	limited, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := d.command(limited, client, password, args...).Output()
	if limited.Err() != nil {
		return nil, limited.Err()
	}
	if err != nil {
		return nil, errRejected
	}
	return out, nil
}

// errRejected means the engine itself reported failure, not a timeout or cancel.
var errRejected = errors.New("Kopia command failed")

// mustReject succeeds only when the engine reported failure on its own.
func mustReject(err error, accepted string) error {
	if err == nil {
		return errors.New(accepted)
	}
	if !errors.Is(err, errRejected) {
		return err
	}
	return nil
}

func (d drill) connect(ctx context.Context, client, password string) error {
	if err := os.Mkdir(d.path(client), 0o700); err != nil {
		return err
	}
	_, err := d.run(ctx, client, password, "repository", "connect", "filesystem", "--path="+d.path("repository"),
		"--readonly", "--no-persist-credentials", "--cache-directory="+d.path(client, "cache"))
	return err
}

type snapshot struct {
	ID               string `json:"id"`
	IncompleteReason string `json:"incompleteReason"`
	RootEntry        struct {
		Obj string `json:"obj"`
	} `json:"rootEntry"`
	Stats struct {
		Errors int `json:"errorCount"`
	} `json:"stats"`
}

func (d drill) snapshots(ctx context.Context, want int) ([]snapshot, error) {
	raw, err := d.run(ctx, "source-client", d.password, "snapshot", "list", "--all", "--incomplete", "--json")
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var found []snapshot
	if err := json.Unmarshal(raw, &found); err != nil || len(found) != want {
		return nil, errors.New("unexpected snapshot list")
	}
	for _, s := range found {
		if s.IncompleteReason != "" || s.Stats.Errors != 0 || !opaque.MatchString(s.ID) || !opaque.MatchString(s.RootEntry.Obj) {
			return nil, errors.New("invalid or incomplete snapshot")
		}
	}
	return found, nil
}

func (d drill) verify(ctx context.Context, client, object string) error {
	_, err := d.run(ctx, client, d.password, "snapshot", "verify", "--directory-id="+object, "--verify-files-percent=100", "--parallel=1", "--file-parallelism=1")
	return err
}

func (d drill) restore(ctx context.Context, client, object, name string) error {
	_, err := d.run(ctx, client, d.password, "snapshot", "restore", object, d.path(name),
		"--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks", "--parallel=1")
	return err
}

// QualifyKopia performs a disposable Linux RAM-backed backup and recovery, then
// interrupts and damages it on purpose. The binary must match the pinned release
// executable. Credentials are synthetic, never passed on argv or returned.
func QualifyKopia(ctx context.Context, binary string) (Receipt, error) {
	d, remove, err := openDrill(ctx, binary)
	if err != nil {
		return Receipt{}, err
	}
	defer remove()
	receipt, err := d.qualify(ctx)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// openDrill checks the binary and prepares an empty fixture in memory. Call the
// returned function to delete it.
func openDrill(ctx context.Context, binary string) (_ drill, remove func(), _ error) {
	var none drill
	fail := func(err error) (drill, func(), error) { return none, nil, err }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	source, err := filepath.Abs(binary)
	if err != nil {
		return fail(err)
	}
	if got, err := digest(source); err != nil || got != KopiaDigest {
		return fail(errors.New("unqualified Kopia executable"))
	}
	kind, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "-n", "-T", "/dev/shm", "-o", "FSTYPE").Output()
	if err != nil || strings.TrimSpace(string(kind)) != "tmpfs" {
		return fail(errors.New("RAM-backed fixture required"))
	}
	root, err := os.MkdirTemp("/dev/shm", "gc-backup-go-drill-")
	if err != nil {
		return fail(err)
	}
	remove = func() { os.RemoveAll(root) }
	d := drill{root: root, binary: filepath.Join(root, "kopia")}
	err = stageBinary(source, d.binary)
	if err == nil {
		d.password, err = secret()
	}
	if err != nil {
		remove()
		return fail(err)
	}
	return d, remove, nil
}

// createRepository makes the disposable repository and returns its identity.
func (d drill) createRepository(ctx context.Context) (string, error) {
	if err := os.MkdirAll(d.path("source-client", "cache"), 0o700); err != nil {
		return "", err
	}
	version, err := d.run(ctx, "source-client", d.password, "--version")
	if err != nil || !strings.Contains(string(version), KopiaRevision) {
		return "", errors.New("engine revision mismatch")
	}
	if _, err := d.run(ctx, "source-client", d.password, "repository", "create", "filesystem", "--path="+d.path("repository"),
		"--no-persist-credentials", "--cache-directory="+d.path("source-client", "cache")); err != nil {
		return "", fmt.Errorf("create: %w", err)
	}
	return d.repositoryID(ctx, "source-client")
}

func (d drill) repositoryID(ctx context.Context, client string) (string, error) {
	raw, err := d.run(ctx, client, d.password, "repository", "status", "--json")
	if err != nil {
		return "", fmt.Errorf("status: %w", err)
	}
	var status struct {
		ID string `json:"uniqueIDHex"`
	}
	if err := json.Unmarshal(raw, &status); err != nil || !opaque.MatchString(status.ID) {
		return "", errors.New("repository identity unavailable")
	}
	return status.ID, nil
}

// stageBinary makes a private copy and checks it again before anything runs it.
func stageBinary(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, b, 0o700); err != nil {
		return err
	}
	if got, err := digest(to); err != nil || got != KopiaDigest {
		return errors.New("staged binary mismatch")
	}
	return nil
}

// writeFixture builds the synthetic tree, including the details engines lose.
func writeFixture(root string) error {
	when := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	entries := []struct {
		name  string
		data  []byte // nil for a folder
		mode  os.FileMode
		label string
	}{
		{".", nil, 0o700, ""},
		{"nested", nil, 0o750, "synthetic folder"},
		{"empty-dir", nil, 0o710, ""},
		{"plain.txt", []byte("synthetic native Go recovery\n"), 0o600, ""},
		{"nested/binary.dat", bytes.Repeat([]byte{0, 1, 2, 255}, 1024), 0o640, "synthetic\x00binary\xff"},
		{"empty", []byte{}, 0o644, ""},
		{"readonly", []byte("synthetic read-only\n"), 0o400, "synthetic read-only"},
	}
	for _, e := range entries {
		path := filepath.Join(root, e.name)
		var err error
		if e.data == nil {
			err = os.Mkdir(path, 0o700)
		} else {
			err = os.WriteFile(path, e.data, 0o600)
		}
		if err != nil {
			return err
		}
		if e.label != "" {
			if err := syscall.Setxattr(path, "user.goreecloud.test", []byte(e.label), 0); err != nil {
				return fmt.Errorf("fixture attributes: %w", err)
			}
		}
	}
	if err := errors.Join(os.Symlink("plain.txt", filepath.Join(root, "link")), os.Symlink("/nonexistent/synthetic", filepath.Join(root, "dangling"))); err != nil {
		return err
	}
	for i := len(entries) - 1; i >= 0; i-- { // Folders last, so their times hold.
		path := filepath.Join(root, entries[i].name)
		if err := errors.Join(os.Chmod(path, entries[i].mode), os.Chtimes(path, when, when)); err != nil {
			return err
		}
	}
	return nil
}

func (d drill) qualify(ctx context.Context) (Receipt, error) {
	r := Receipt{Revision: KopiaRevision}
	if err := writeFixture(d.path("source")); err != nil {
		return r, err
	}
	record, err := fidelity.Capture(ctx, d.path("source"))
	if err != nil {
		return r, err
	}
	// Use the stored form from here on, as a real recovery would have to.
	var stored bytes.Buffer
	if _, err := record.Encode(&stored); err != nil {
		return r, err
	}
	if record, _, err = fidelity.Decode(&stored); err != nil {
		return r, err
	}
	for _, e := range record.Entries {
		if e.Kind == fidelity.File {
			r.Files++
			r.Bytes += e.Size
		}
	}

	if r.RepositoryID, err = d.createRepository(ctx); err != nil {
		return r, err
	}
	if err := d.backUp(ctx, "source"); err != nil {
		return r, fmt.Errorf("snapshot: %w", err)
	}
	made, err := d.snapshots(ctx, 1)
	if err != nil {
		return r, err
	}
	object := made[0].RootEntry.Obj
	r.SnapshotID = made[0].ID
	if err := d.verify(ctx, "source-client", object); err != nil {
		return r, fmt.Errorf("verify: %w", err)
	}

	wrong, err := secret()
	if err != nil {
		return r, err
	}
	if err := mustReject(d.connect(ctx, "denied-client", wrong), "incorrect password accepted"); err != nil {
		return r, err
	}
	r.WrongPasswordRejected = true
	if err := d.connect(ctx, "recovery-client", d.password); err != nil {
		return r, fmt.Errorf("connect: %w", err)
	}
	if err := d.restore(ctx, "recovery-client", object, "restored"); err != nil {
		return r, fmt.Errorf("restore: %w", err)
	}
	r.ReadOnlyRecovery = true

	lost, err := fidelity.Compare(ctx, d.path("restored"), record)
	if err != nil {
		return r, err
	}
	for _, x := range lost {
		// Attribute loss is known and repaired below. Anything else is a failure.
		if x.Field != "attributes" {
			return r, fmt.Errorf("restored tree mismatch: %s", x.Field)
		}
	}
	r.LostByEngine = len(lost)
	if r.AttributesRestored, err = fidelity.ApplyAttributes(ctx, d.path("restored"), record); err != nil {
		return r, err
	}
	if left, err := fidelity.Compare(ctx, d.path("restored"), record); err != nil || len(left) != 0 {
		return r, errors.New("restored tree still differs after repair")
	}
	r.FidelityVerified = true

	if err := d.interrupt(ctx, object); err != nil {
		return r, err
	}
	r.InterruptionContained = true
	return r, d.damage(ctx, object, &r)
}

func (d drill) backUp(ctx context.Context, name string) error {
	_, err := d.run(ctx, "source-client", d.password, "snapshot", "create", d.path(name), "--fail-fast", "--parallel=1")
	return err
}

// packs lists the repository's data files.
func (d drill) packs() ([]string, error) {
	var found []string
	err := filepath.WalkDir(d.path("repository", "p"), func(path string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // A temporary file was renamed during the walk.
		}
		if err == nil && e.Type().IsRegular() && strings.HasSuffix(path, ".f") {
			found = append(found, path)
		}
		return err
	})
	return found, err
}

// interrupt kills a backup after some of its data has been written. The upload
// is slowed so that the rest of the 64 MB cannot finish first.
func (d drill) interrupt(ctx context.Context, earlier string) error {
	big := make([]byte, 64<<20)
	if _, err := rand.Read(big); err != nil {
		return err
	}
	if err := errors.Join(os.Mkdir(d.path("interrupted"), 0o700), os.WriteFile(d.path("interrupted", "random.dat"), big, 0o600)); err != nil {
		return err
	}
	throttle := func(speed string) error {
		_, err := d.run(ctx, "source-client", d.password, "repository", "throttle", "set", "--upload-bytes-per-second="+speed)
		return err
	}
	before, err := d.packs()
	if err != nil {
		return err
	}
	if err := throttle("10000000"); err != nil {
		return fmt.Errorf("throttle: %w", err)
	}
	c := d.command(ctx, "source-client", d.password, "snapshot", "create", d.path("interrupted"), "--fail-fast", "--parallel=1")
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	deadline := time.After(60 * time.Second)
	for written := false; !written; {
		select {
		case <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("backup ended before it could be interrupted")
		case <-deadline:
			c.Process.Kill()
			<-done
			return errors.New("backup wrote nothing to interrupt")
		case <-time.After(20 * time.Millisecond):
			now, err := d.packs()
			if err != nil {
				c.Process.Kill()
				<-done
				return err
			}
			written = len(now) > len(before)
		}
	}
	if err := c.Process.Kill(); err != nil {
		return err
	}
	if err := <-done; err == nil {
		return errors.New("backup ended before it could be interrupted")
	}
	if _, err := d.snapshots(ctx, 1); err != nil {
		return fmt.Errorf("after interruption: %w", err)
	}
	if err := d.verify(ctx, "source-client", earlier); err != nil {
		return fmt.Errorf("earlier backup after interruption: %w", err)
	}
	if err := throttle("unlimited"); err != nil {
		return fmt.Errorf("throttle: %w", err)
	}
	if err := d.backUp(ctx, "interrupted"); err != nil {
		return fmt.Errorf("retry: %w", err)
	}
	made, err := d.snapshots(ctx, 2)
	if err != nil {
		return fmt.Errorf("after retry: %w", err)
	}
	for _, s := range made {
		if err := d.verify(ctx, "source-client", s.RootEntry.Obj); err != nil {
			return fmt.Errorf("after retry: %w", err)
		}
	}
	return nil
}

// alter changes the disposable repository's data files without resizing them.
func alter(packs []string) error {
	for _, path := range packs {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i := 0; i < len(b); i += 16 { // Packs hold padding, so touch every block.
			b[i] ^= 1
		}
		if err := errors.Join(os.Chmod(path, 0o600), os.WriteFile(path, b, 0o600)); err != nil {
			return err
		}
	}
	return nil
}

// damage removes, then alters, the disposable repository's data. Every check
// uses a client with an empty cache, so a cached copy cannot hide the damage.
func (d drill) damage(ctx context.Context, object string, r *Receipt) error {
	repository := d.path("repository")
	packs, err := d.packs()
	if err != nil || len(packs) == 0 {
		return errors.New("fixture data files not found")
	}
	reject := func(client, accepted string) error {
		if err := d.connect(ctx, client, d.password); err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		if err := mustReject(d.verify(ctx, client, object), accepted+" passed verification"); err != nil {
			return err
		}
		return mustReject(d.restore(ctx, client, object, client+"-restored"), accepted+" restored without an error")
	}

	aside := filepath.Join(repository, "p")
	if err := os.Rename(aside, d.path("aside")); err != nil {
		return err
	}
	if err := reject("missing-client", "missing data"); err != nil {
		return err
	}
	if err := errors.Join(os.RemoveAll(aside), os.Rename(d.path("aside"), aside)); err != nil {
		return err
	}
	// Prove the repository is sound again, so the next rejection has one cause.
	if err := d.connect(ctx, "control-client", d.password); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	if err := d.verify(ctx, "control-client", object); err != nil {
		return fmt.Errorf("control: %w", err)
	}
	r.MissingDataDetected = true

	if err := alter(packs); err != nil {
		return err
	}
	if err := reject("damaged-client", "damaged data"); err != nil {
		return err
	}
	r.DamagedDataDetected = true

	format := filepath.Join(repository, "kopia.repository.f")
	info, err := os.Lstat(format)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("fixture repository format blob missing")
	}
	if err := os.WriteFile(format, []byte("invalid synthetic repository format"), 0o600); err != nil {
		return err
	}
	if err := mustReject(d.connect(ctx, "format-client", d.password), "invalid repository format accepted"); err != nil {
		return err
	}
	r.CorruptFormatRejected = true
	return nil
}
