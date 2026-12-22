// Portable recovery evidence is a document, not a credential or authorization.
package recovery

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

const PassportVersion = 1
const MaxPassportBytes = 4096

// Passport contains only recovery evidence and opaque resource identifiers.
// Do not place paths, credentials, personal names, or URLs in these identifiers.
type Passport struct {
	Version         int       `json:"version"`
	RepositoryID    string    `json:"repository_id"`
	SnapshotID      string    `json:"snapshot_id"`
	EngineRevision  string    `json:"engine_revision"`
	VerifiedAt      time.Time `json:"verified_at"`
	IntegrityPassed bool      `json:"integrity_passed"`
	RestorePassed   bool      `json:"restore_passed"`
	Files           uint64    `json:"files"`
	Bytes           uint64    `json:"bytes"`
}

var opaqueID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
var revisionID = regexp.MustCompile("^[0-9a-f]{40}$")

func (p Passport) valid() bool {
	return p.Version == PassportVersion && opaqueID.MatchString(p.RepositoryID) &&
		opaqueID.MatchString(p.SnapshotID) && revisionID.MatchString(p.EngineRevision) &&
		!p.VerifiedAt.IsZero() && (p.Files != 0 || p.Bytes == 0)
}

// EncodePassport returns the exact versioned JSON document bytes. An approved
// external signer may sign these bytes using standard Ed25519. This package
// does not generate, persist or discover trusted production keys.
func EncodePassport(p Passport) ([]byte, error) {
	if !p.valid() {
		return nil, errors.New("invalid passport")
	}
	p.VerifiedAt = p.VerifiedAt.UTC()
	return json.Marshal(p)
}

// VerifyPassport authenticates the exact bytes against a caller-supplied
// trusted public key, then validates resource binding and freshness.
// A signature authenticates the signer's assertion, not the underlying backup.
// This is not a key enrollment, revocation or authorization protocol.
func VerifyPassport(document, signature []byte, trustedKey ed25519.PublicKey, repositoryID, snapshotID string, now time.Time, maxAge time.Duration) (Passport, Assurance, error) {
	var p Passport
	if len(document) == 0 || len(document) > MaxPassportBytes || len(trustedKey) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize ||
		!opaqueID.MatchString(repositoryID) || !opaqueID.MatchString(snapshotID) || now.IsZero() || maxAge <= 0 {
		return p, Unverified, errors.New("invalid passport verification input")
	}
	if !ed25519.Verify(trustedKey, document, signature) {
		return p, Unverified, errors.New("passport signature invalid")
	}
	if err := json.Unmarshal(document, &p); err != nil {
		return Passport{}, Unverified, errors.New("invalid passport document")
	}
	// Require one unambiguous encoding. Reject unknown/duplicate fields,
	// trailing bytes, noncanonical timestamps and alternate field spellings.
	expected, err := EncodePassport(p)
	if err != nil || !bytes.Equal(expected, document) {
		return Passport{}, Unverified, errors.New("noncanonical or invalid passport")
	}
	if p.RepositoryID != repositoryID || p.SnapshotID != snapshotID || p.VerifiedAt.After(now) {
		return Passport{}, Unverified, errors.New("passport binding or timestamp mismatch")
	}
	status, err := Assess(snapshotID, &Evidence{SnapshotID: p.SnapshotID, RestoredSnapshotID: p.SnapshotID, IntegrityPassed: p.IntegrityPassed, RestorePassed: p.RestorePassed, VerifiedAt: p.VerifiedAt}, now, maxAge)
	return p, status, err
}
