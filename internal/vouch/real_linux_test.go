package vouch

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/recovery"
)

// TestAcrossComputers checks two real computers with a key that exists only in
// memory. Use a scratch folder that contains "repository" and "gc-vouch", never
// a real backup. See docs/DRIVES.md.
func TestAcrossComputers(t *testing.T) {
	repository, role := os.Getenv("GC_TEST_VOUCH_REPOSITORY"), os.Getenv("GC_TEST_VOUCH_ROLE")
	switch role {
	case "":
		t.Skip("set GC_TEST_VOUCH_ROLE to check two real computers")
	case "vouch":
		seen, err := drive.Identify(repository)
		check(t, err)
		enrollment, err := seen.Enroll("test-drive")
		check(t, err)
		public, private, err := ed25519.GenerateKey(rand.Reader)
		check(t, err)
		v, err := NewVoucher(repository, enrollment, private, func(ctx context.Context, folder string) (recovery.DestinationObservation, error) {
			return drive.Observer{Folder: folder, Enrollment: enrollment}.Observe(ctx)
		})
		check(t, err)
		duration, err := time.ParseDuration(os.Getenv("GC_TEST_VOUCH_FOR"))
		check(t, err)
		os.Stdout.WriteString("public key " + hex.EncodeToString(public) + "\n")
		ctx, cancel := context.WithTimeout(context.Background(), duration)
		defer cancel()
		v.Serve(ctx, 250*time.Millisecond, func(err error) {
			if err != nil {
				t.Log(err)
			}
		})
	case "ask":
		key, err := hex.DecodeString(os.Getenv("GC_TEST_VOUCH_KEY"))
		check(t, err)
		o := Observer{Repository: repository, DestinationID: "test-drive", Key: key, Wait: 30 * time.Second}
		for range 3 { // As often as a job asks.
			began := time.Now()
			got, err := o.Observe(context.Background())
			if err != nil || !recovery.DestinationEligible(got) {
				t.Fatalf("%+v %v", got, err)
			}
			t.Logf("vouched for in %v", time.Since(began).Round(time.Millisecond))
		}
		other, _, err := ed25519.GenerateKey(rand.Reader)
		check(t, err)
		o.Key = other
		if got, err := o.Observe(context.Background()); err == nil || errors.Is(err, ErrNoAnswer) {
			t.Fatalf("answer accepted with another key: %+v %v", got, err)
		} else {
			t.Logf("with another key: %v", err)
		}
	case "silence":
		o := Observer{Repository: repository, DestinationID: "test-drive", Key: make([]byte, ed25519.PublicKeySize), Wait: 5 * time.Second}
		if _, err := o.Observe(context.Background()); !errors.Is(err, ErrNoAnswer) {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown role")
	}
}
