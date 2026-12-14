// Package engine provides a narrowly scoped Kopia qualification adapter.
// It never opens operator repositories or accepts user-supplied storage paths.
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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const KopiaRevision = "72ec08fd8edb86c67ed27099bf1b955e1f308ffa"
const KopiaDigest = "e306c3d48b47756912928738241baffe68d1a8a16ab804ab3fbabd725a61df7f"

type Receipt struct {
	Revision              string
	Files                 int
	Bytes                 int
	WrongPasswordRejected bool
	ReadOnlyRecovery      bool
	MetadataVerified      bool
	CorruptFormatRejected bool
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

var objectID = regexp.MustCompile("^[a-zA-Z0-9]+$")

// QualifyKopia performs a disposable Linux RAM-backed snapshot and recovery.
// The binary must match the pinned release executable. Credentials are
// synthetic, never passed on argv or included in returned diagnostics.
func QualifyKopia(ctx context.Context, binary string) (Receipt, error) {
	var receipt Receipt
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	abs, err := filepath.Abs(binary)
	if err != nil {
		return receipt, err
	}
	got, err := digest(abs)
	if err != nil || got != KopiaDigest {
		return receipt, errors.New("unqualified Kopia executable")
	}
	fs, err := exec.CommandContext(ctx, "/usr/bin/findmnt", "-n", "-T", "/dev/shm", "-o", "FSTYPE").Output()
	if err != nil || strings.TrimSpace(string(fs)) != "tmpfs" {
		return receipt, errors.New("RAM-backed fixture required")
	}
	root, err := os.MkdirTemp("/dev/shm", "gc-backup-go-drill-")
	if err != nil {
		return receipt, err
	}
	defer os.RemoveAll(root)
	// Stage a private copy and verify it again before execution.
	staged := filepath.Join(root, "kopia")
	in, err := os.Open(abs)
	if err != nil {
		return receipt, err
	}
	out, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		in.Close()
		return receipt, err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	in.Close()
	if copyErr != nil || closeErr != nil {
		return receipt, errors.New("binary staging failed")
	}
	if got, err := digest(staged); err != nil || got != KopiaDigest {
		return receipt, errors.New("staged binary mismatch")
	}
	for _, name := range []string{"source", "source/nested", "repository", "home", "cache", "recovery-home", "recovery-cache", "denied-home", "denied-cache", "corrupt-home", "corrupt-cache", "source/empty-dir"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			return receipt, err
		}
	}
	files := map[string][]byte{"plain.txt": []byte("synthetic native Go recovery\n"), "nested/binary.dat": bytes.Repeat([]byte{0, 1, 2, 255}, 1024), "empty": {}}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(root, "source", name), data, 0600); err != nil {
			return receipt, err
		}
	}
	// Distinct modes and deterministic modification times exercise Linux metadata.
	fixtureTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	modes := map[string]os.FileMode{"plain.txt": 0600, "nested/binary.dat": 0640, "empty": 0644}
	dirs := map[string]os.FileMode{".": 0700, "nested": 0750, "empty-dir": 0710}
	for name, mode := range modes {
		path := filepath.Join(root, "source", name)
		if err := os.Chmod(path, mode); err != nil {
			return receipt, err
		}
		if err := os.Chtimes(path, fixtureTime, fixtureTime); err != nil {
			return receipt, err
		}
	}
	for name, mode := range dirs {
		path := filepath.Join(root, "source", name)
		if err := os.Chmod(path, mode); err != nil {
			return receipt, err
		}
		if err := os.Chtimes(path, fixtureTime, fixtureTime); err != nil {
			return receipt, err
		}
	}
	pw, err := secret()
	if err != nil {
		return receipt, err
	}
	run := func(home, password string, args ...string) ([]byte, error) {
		c, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		h := filepath.Join(root, home)
		base := []string{"--config-file=" + filepath.Join(h, "repository.config"), "--no-use-keyring", "--disable-file-logging"}
		cmd := exec.CommandContext(c, staged, append(base, args...)...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + h, "XDG_CONFIG_HOME=" + h, "XDG_CACHE_HOME=" + h, "TMPDIR=" + root, "KOPIA_PASSWORD=" + password}
		result, err := cmd.Output()
		if err != nil {
			if c.Err() != nil {
				return nil, c.Err()
			}
			return nil, errors.New("Kopia command failed")
		}
		return result, nil
	}
	version, err := run("home", pw, "--version")
	if err != nil || !strings.Contains(string(version), KopiaRevision) {
		return receipt, errors.New("engine revision mismatch")
	}
	repo := "--path=" + filepath.Join(root, "repository")
	if _, err := run("home", pw, "repository", "create", "filesystem", repo, "--no-persist-credentials", "--cache-directory="+filepath.Join(root, "cache")); err != nil {
		return receipt, fmt.Errorf("create: %w", err)
	}
	if _, err := run("home", pw, "snapshot", "create", filepath.Join(root, "source"), "--fail-fast", "--parallel=1"); err != nil {
		return receipt, fmt.Errorf("snapshot: %w", err)
	}
	raw, err := run("home", pw, "snapshot", "list", "--all", "--json")
	if err != nil {
		return receipt, err
	}
	var snapshots []struct {
		IncompleteReason string `json:"incompleteReason"`
		RootEntry        struct {
			Obj string `json:"obj"`
		} `json:"rootEntry"`
	}
	if err := json.Unmarshal(raw, &snapshots); err != nil || len(snapshots) != 1 || snapshots[0].IncompleteReason != "" || !objectID.MatchString(snapshots[0].RootEntry.Obj) {
		return receipt, errors.New("invalid or incomplete snapshot")
	}
	id := snapshots[0].RootEntry.Obj
	if _, err := run("home", pw, "snapshot", "verify", "--directory-id="+id, "--verify-files-percent=100", "--parallel=1", "--file-parallelism=1"); err != nil {
		return receipt, fmt.Errorf("verify: %w", err)
	}
	wrong, err := secret()
	if err != nil {
		return receipt, err
	}
	if _, err := run("denied-home", wrong, "repository", "connect", "filesystem", repo, "--readonly", "--no-persist-credentials", "--cache-directory="+filepath.Join(root, "denied-cache")); err == nil {
		return receipt, errors.New("incorrect password accepted")
	} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		receipt.WrongPasswordRejected = true
	} else {
		return receipt, err
	}
	if _, err := run("recovery-home", pw, "repository", "connect", "filesystem", repo, "--readonly", "--no-persist-credentials", "--cache-directory="+filepath.Join(root, "recovery-cache")); err != nil {
		return receipt, fmt.Errorf("connect: %w", err)
	}
	dest := filepath.Join(root, "restored")
	if _, err := run("recovery-home", pw, "snapshot", "restore", id, dest, "--no-overwrite-files", "--no-overwrite-directories", "--no-overwrite-symlinks", "--parallel=1"); err != nil {
		return receipt, fmt.Errorf("restore: %w", err)
	}
	seen := map[string]bool{}
	seenDirs := map[string]bool{}
	err = filepath.WalkDir(dest, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			rel, err := filepath.Rel(dest, path)
			if err != nil {
				return err
			}
			mode, ok := dirs[rel]
			info, err := entry.Info()
			if !ok || err != nil || info.Mode().Perm() != mode || !info.ModTime().Equal(fixtureTime) {
				return errors.New("restored directory metadata mismatch")
			}
			seenDirs[rel] = true
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected restored entry")
		}
		rel, err := filepath.Rel(dest, path)
		if err != nil {
			return err
		}
		expected, ok := files[rel]
		if !ok {
			return errors.New("unexpected restored file")
		}
		actual, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(expected, actual) {
			return errors.New("restored content mismatch")
		}
		info, err := entry.Info()
		if err != nil || info.Mode().Perm() != modes[rel] || !info.ModTime().Equal(fixtureTime) {
			return errors.New("restored file metadata mismatch")
		}
		seen[rel] = true
		receipt.Bytes += len(actual)
		return nil
	})
	if err != nil || len(seen) != len(files) || len(seenDirs) != len(dirs) {
		return Receipt{}, errors.New("restored tree mismatch")
	}
	receipt.Files = len(seen)
	receipt.Revision = KopiaRevision
	receipt.ReadOnlyRecovery = true
	receipt.MetadataVerified = true
	// Only the newly created disposable repository is eligible for this negative
	// test. A fresh configuration/cache must not accept an invalid format blob.
	format := filepath.Join(root, "repository", "kopia.repository.f")
	info, err := os.Lstat(format)
	if err != nil || !info.Mode().IsRegular() {
		return Receipt{}, errors.New("fixture repository format blob missing")
	}
	if err := os.WriteFile(format, []byte("invalid synthetic repository format"), 0600); err != nil {
		return Receipt{}, err
	}
	if _, err := run("corrupt-home", pw, "repository", "connect", "filesystem", repo, "--readonly", "--no-persist-credentials", "--cache-directory="+filepath.Join(root, "corrupt-cache")); err == nil {
		return Receipt{}, errors.New("invalid repository format accepted")
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Receipt{}, err
	}
	receipt.CorruptFormatRejected = true
	return receipt, nil
}
