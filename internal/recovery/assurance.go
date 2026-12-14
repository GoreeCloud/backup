// Package recovery evaluates supplied evidence. It performs no storage I/O
// and cannot authenticate evidence or authorize backup or restore operations.
package recovery

import (
	"errors"
	"time"
)

type Assurance string

const (
	Unverified Assurance = "unverified"
	Failed     Assurance = "failed"
	Stale      Assurance = "stale"
	Verified   Assurance = "verified"
)

type Evidence struct {
	SnapshotID         string
	RestoredSnapshotID string
	IntegrityPassed    bool
	RestorePassed      bool
	VerifiedAt         time.Time
}

// Assess binds recovery evidence to the requested snapshot and freshness policy.
// Untrusted observations must never be used as authorization.
func Assess(snapshotID string, evidence *Evidence, now time.Time, maxAge time.Duration) (Assurance, error) {
	if snapshotID == "" || now.IsZero() || maxAge <= 0 {
		return Unverified, errors.New("snapshot, valid timestamp and positive maximum age required")
	}
	if evidence == nil || evidence.SnapshotID != snapshotID || evidence.VerifiedAt.IsZero() || evidence.VerifiedAt.After(now) {
		return Unverified, nil
	}
	if !evidence.IntegrityPassed || !evidence.RestorePassed || evidence.RestoredSnapshotID != snapshotID {
		return Failed, nil
	}
	if now.Sub(evidence.VerifiedAt) > maxAge {
		return Stale, nil
	}
	return Verified, nil
}

type DestinationObservation struct {
	ExpectedID string
	ObservedID string
	Mounted    bool
	External   bool
	Writable   bool
}

// DestinationEligible only evaluates observations, not actual device identity.
// The eventual writer must independently attest identity and prevent mount races.
func DestinationEligible(o DestinationObservation) bool {
	return o.ExpectedID != "" && o.ExpectedID == o.ObservedID && o.Mounted && o.External && o.Writable
}
