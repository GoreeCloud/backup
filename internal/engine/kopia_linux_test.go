package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/recovery"
)

func TestRejectUnqualifiedBinary(t *testing.T) {
	f := filepath.Join(t.TempDir(), "not-kopia")
	if err := os.WriteFile(f, []byte("not an engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := QualifyKopia(context.Background(), f); err == nil {
		t.Fatal("unqualified executable accepted")
	}
}

func TestKopiaIntegration(t *testing.T) {
	binary := os.Getenv("GC_TEST_KOPIA_BINARY")
	if binary == "" {
		t.Skip("requires explicitly supplied pinned Kopia executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	got, err := QualifyKopia(ctx, binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("synthetic recovery: %+v", got)
	if got.Revision != KopiaRevision || got.Files != 4 || got.Bytes != 4145 || got.AttributesRestored != 3 {
		t.Fatal("unexpected receipt")
	}
	// The pinned release drops attributes. If this ever changes, the engine
	// notes are out of date and the repair step may be hiding something new.
	if got.LostByEngine != 3 {
		t.Fatalf("engine lost attributes on %d entries, expected 3", got.LostByEngine)
	}

	// The receipt becomes evidence that another device can check on its own.
	now := time.Now()
	p, err := got.Passport(now)
	if err != nil {
		t.Fatal(err)
	}
	document, err := recovery.EncodePassport(p)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, status, err := recovery.VerifyPassport(document, ed25519.Sign(private, document), public, got.RepositoryID, got.SnapshotID, now, time.Hour); err != nil || status != recovery.Verified {
		t.Fatalf("passport: %s %v", status, err)
	}
	if entries, err := filepath.Glob("/dev/shm/gc-backup-go-drill-*"); err != nil || len(entries) != 0 {
		t.Fatalf("fixture left behind: %v %v", entries, err)
	}
}

func TestPassportNeedsEveryCheck(t *testing.T) {
	full := Receipt{KopiaRevision, "repository1", "snapshot1", 4, 4145, true, true, 3, 3, true, true, true, true, true}
	if _, err := full.Passport(time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Receipt){
		"password":     func(r *Receipt) { r.WrongPasswordRejected = false },
		"read-only":    func(r *Receipt) { r.ReadOnlyRecovery = false },
		"fidelity":     func(r *Receipt) { r.FidelityVerified = false },
		"interruption": func(r *Receipt) { r.InterruptionContained = false },
		"missing":      func(r *Receipt) { r.MissingDataDetected = false },
		"damaged":      func(r *Receipt) { r.DamagedDataDetected = false },
		"format":       func(r *Receipt) { r.CorruptFormatRejected = false },
		"snapshot":     func(r *Receipt) { r.SnapshotID = "" },
		"repository":   func(r *Receipt) { r.RepositoryID = "/private/path" },
	} {
		r := full
		edit(&r)
		if _, err := r.Passport(time.Now()); err == nil {
			t.Errorf("%s: incomplete receipt became evidence", name)
		}
	}
	if _, err := full.Passport(time.Time{}); err == nil {
		t.Error("undated evidence accepted")
	}
}

func TestCanceledBeforeWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := QualifyKopia(ctx, "not-a-binary")
	if !errors.Is(err, context.Canceled) || got != (Receipt{}) {
		t.Fatalf("canceled work returned %+v, %v", got, err)
	}
}
