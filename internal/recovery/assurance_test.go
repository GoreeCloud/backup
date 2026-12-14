package recovery

import (
	"testing"
	"time"
)

func TestAssess(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	age := time.Hour
	valid := Evidence{"snapshot", "snapshot", true, true, now}
	for _, tc := range []struct {
		name string
		edit func(*Evidence)
		want Assurance
	}{
		{"valid", func(e *Evidence) {}, Verified},
		{"other snapshot", func(e *Evidence) { e.SnapshotID = "other" }, Unverified},
		{"wrong restored snapshot", func(e *Evidence) { e.RestoredSnapshotID = "other" }, Failed},
		{"integrity failure", func(e *Evidence) { e.IntegrityPassed = false }, Failed},
		{"restore failure", func(e *Evidence) { e.RestorePassed = false }, Failed},
		{"zero time", func(e *Evidence) { e.VerifiedAt = time.Time{} }, Unverified},
		{"future", func(e *Evidence) { e.VerifiedAt = now.Add(time.Nanosecond) }, Unverified},
		{"stale", func(e *Evidence) { e.VerifiedAt = now.Add(-age - time.Nanosecond) }, Stale},
		{"exact boundary", func(e *Evidence) { e.VerifiedAt = now.Add(-age) }, Verified},
		{"failed stale", func(e *Evidence) { e.VerifiedAt = now.Add(-2 * age); e.RestorePassed = false }, Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := valid
			tc.edit(&e)
			got, err := Assess("snapshot", &e, now, age)
			if err != nil || got != tc.want {
				t.Fatalf("got %s, %v; want %s", got, err, tc.want)
			}
		})
	}
	if got, err := Assess("snapshot", nil, now, age); got != Unverified || err != nil {
		t.Fatal("missing evidence accepted")
	}
	for _, tc := range []struct {
		id    string
		clock time.Time
		age   time.Duration
	}{
		{"", now, age}, {"snapshot", time.Time{}, age}, {"snapshot", now, 0}, {"snapshot", now, -age},
	} {
		if got, err := Assess(tc.id, &valid, tc.clock, tc.age); got != Unverified || err == nil {
			t.Fatal("invalid policy accepted")
		}
	}
}

func TestDestinationEligible(t *testing.T) {
	valid := DestinationObservation{"disk", "disk", true, true, true}
	if !DestinationEligible(valid) {
		t.Fatal("valid observation rejected")
	}
	for _, tc := range []struct {
		name string
		edit func(*DestinationObservation)
	}{
		{"empty expected", func(o *DestinationObservation) { o.ExpectedID = "" }},
		{"missing observed", func(o *DestinationObservation) { o.ObservedID = "" }},
		{"wrong disk", func(o *DestinationObservation) { o.ObservedID = "other" }},
		{"unmounted", func(o *DestinationObservation) { o.Mounted = false }},
		{"internal", func(o *DestinationObservation) { o.External = false }},
		{"read only", func(o *DestinationObservation) { o.Writable = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := valid
			tc.edit(&o)
			if DestinationEligible(o) {
				t.Fatal("unsafe observation accepted")
			}
		})
	}
}
