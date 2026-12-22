package engine

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
)

func TestKopiaJobContract(t *testing.T) {
	binary := os.Getenv("GC_TEST_KOPIA_BINARY")
	if binary == "" {
		t.Skip("requires explicitly supplied pinned Kopia executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	result, recovered, err := QualifyJob(ctx, binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("job: %+v", result)
	t.Logf("recovery: %+v", recovered)
	if result.State != job.Succeeded || result.Files != 4 || result.Bytes != 4145 || len(result.Unfinished) != 0 {
		t.Fatal("unexpected job result")
	}
	if recovered.Files != 4 || recovered.AttributesRestored != 3 || recovered.Revision != KopiaRevision || len(recovered.Losses) != 0 {
		t.Fatal("unexpected recovery")
	}
	if _, err := recovered.Passport(time.Now()); err != nil {
		t.Fatal(err)
	}
}
