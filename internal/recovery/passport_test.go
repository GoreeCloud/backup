package recovery

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"
)

func TestPassport(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := Passport{Version: 1, RepositoryID: "repo-1", SnapshotID: "snapshot-1", EngineRevision: "72ec08fd8edb86c67ed27099bf1b955e1f308ffa", VerifiedAt: now, IntegrityPassed: true, RestorePassed: true, Files: 3, Bytes: 4125}
	document, err := EncodePassport(p)
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(priv, document)
	got, status, err := VerifyPassport(document, signature, pub, p.RepositoryID, p.SnapshotID, now, time.Hour)
	if err != nil || status != Verified || got != p {
		t.Fatalf("valid passport: %+v %s %v", got, status, err)
	}
	for _, tc := range []struct {
		name       string
		doc, sig   []byte
		key        ed25519.PublicKey
		repo, snap string
		clock      time.Time
	}{
		{"tampered", bytes.Replace(document, []byte("4125"), []byte("4126"), 1), signature, pub, p.RepositoryID, p.SnapshotID, now},
		{"wrong key", document, signature, other, p.RepositoryID, p.SnapshotID, now},
		{"invalid key", document, signature, nil, p.RepositoryID, p.SnapshotID, now},
		{"missing signature", document, nil, pub, p.RepositoryID, p.SnapshotID, now},
		{"wrong repository", document, signature, pub, "other", p.SnapshotID, now},
		{"wrong snapshot", document, signature, pub, p.RepositoryID, "other", now},
		{"future", document, signature, pub, p.RepositoryID, p.SnapshotID, now.Add(-time.Second)},
		{"oversized", make([]byte, MaxPassportBytes+1), signature, pub, p.RepositoryID, p.SnapshotID, now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, status, err := VerifyPassport(tc.doc, tc.sig, tc.key, tc.repo, tc.snap, tc.clock, time.Hour)
			if err == nil || status != Unverified || got != (Passport{}) {
				t.Fatal("invalid passport accepted")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(Passport) Passport
		clock  time.Time
		want   Assurance
	}{
		{"stale", func(p Passport) Passport { return p }, now.Add(2 * time.Hour), Stale},
		{"failed", func(p Passport) Passport { p.RestorePassed = false; return p }, now, Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := EncodePassport(tc.change(p))
			if err != nil {
				t.Fatal(err)
			}
			_, status, err := VerifyPassport(d, ed25519.Sign(priv, d), pub, p.RepositoryID, p.SnapshotID, tc.clock, time.Hour)
			if err != nil || status != tc.want {
				t.Fatalf("got %s %v", status, err)
			}
		})
	}
	for _, d := range [][]byte{
		[]byte("{"),
		append(append([]byte{}, document...), byte(' ')),
		bytes.Replace(document, []byte("\"version\":1"), []byte("\"version\":1,\"version\":1"), 1),
		bytes.Replace(document, []byte("\"version\":1"), []byte("\"version\":1,\"unknown\":true"), 1),
		bytes.Replace(document, []byte("\"version\":1"), []byte("\"version\":2"), 1),
	} {
		if _, status, err := VerifyPassport(d, ed25519.Sign(priv, d), pub, p.RepositoryID, p.SnapshotID, now, time.Hour); err == nil || status != Unverified {
			t.Fatal("invalid signed format accepted")
		}
	}
	p.RepositoryID = "/private/path"
	if _, err := EncodePassport(p); err == nil {
		t.Fatal("path accepted")
	}
}
