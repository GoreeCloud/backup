package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRejectUnqualifiedBinary(t *testing.T) {
	f := filepath.Join(t.TempDir(), "not-kopia")
	if err := os.WriteFile(f, []byte("not an engine"), 0700); err != nil {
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
	if got.Files != 3 || got.Bytes != 4096+len("synthetic native Go recovery\n") || !got.WrongPasswordRejected || !got.ReadOnlyRecovery || !got.MetadataVerified || !got.CorruptFormatRejected || got.Revision != KopiaRevision {
		t.Fatalf("unexpected receipt: %+v", got)
	}
	t.Logf("synthetic recovery: %+v", got)
}

func TestCanceledBeforeWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := QualifyKopia(ctx, "not-a-binary")
	if !errors.Is(err, context.Canceled) || got != (Receipt{}) {
		t.Fatalf("canceled work returned %+v, %v", got, err)
	}
}
