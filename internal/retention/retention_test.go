package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// shelf is a made-up repository.
type shelf struct {
	snapshots []Snapshot
	records   map[string]job.RunInfo
	names     map[string][]string
	verified  []string
	removed   []string
	onVerify  func() error
	onRemove  func(id string) error
}

func newShelf() *shelf {
	return &shelf{records: map[string]job.RunInfo{}, names: map[string][]string{}}
}

// add makes one finished backup of a job.
func (s *shelf) add(jobID string, at time.Time) string {
	n := len(s.snapshots)
	tree, record := fmt.Sprintf("tree%d", n), fmt.Sprintf("record%d", n)
	run := fmt.Sprintf("run%d", n)
	s.snapshots = append(s.snapshots, Snapshot{tree, run, "pc", "/source", at}, Snapshot{record, run, "pc", "/run/x", at.Add(time.Minute)})
	s.names[tree], s.names[record] = []string{"file"}, []string{"record.jsonl", job.ManifestName}
	s.records[record] = job.RunInfo{RecordSnapshot: record, TreeSnapshot: tree, JobID: jobID, Created: at, Files: 1, Bytes: 1}
	return record
}

func (s *shelf) loose(id string, at time.Time, names ...string) {
	s.snapshots = append(s.snapshots, Snapshot{id, "run-" + id, "pc", "/source", at})
	s.names[id] = names
}

func (s *shelf) Snapshots(context.Context) ([]Snapshot, error) { return slices.Clone(s.snapshots), nil }

func (s *shelf) TopNames(_ context.Context, id string) ([]string, error) { return s.names[id], nil }

func (s *shelf) Verify(_ context.Context, ids ...string) error {
	s.verified = append(s.verified, ids...)
	if s.onVerify != nil {
		return s.onVerify()
	}
	return nil
}

func (s *shelf) Remove(_ context.Context, id string) error {
	if s.onRemove != nil {
		if err := s.onRemove(id); err != nil {
			return err
		}
	}
	s.removed = append(s.removed, id)
	s.snapshots = slices.DeleteFunc(s.snapshots, func(x Snapshot) bool { return x.ID == id })
	return nil
}

func (s *shelf) describe(_ context.Context, id string) (job.RunInfo, error) {
	if info, ok := s.records[id]; ok {
		return info, nil
	}
	return job.RunInfo{}, invalid()
}

// invalid makes the failure that Describe returns for something else.
func invalid() error { return &job.Failure{Reason: job.InvalidRecord} }

var usual = Policy{Latest: 2, Daily: 7, Weekly: 4, Monthly: 6}

func scope(last string) Scope {
	return Scope{RepositoryID: "repo", JobID: "job", Computer: "pc", Source: "/source", LastGood: last}
}

func plan(t *testing.T, s *shelf, last string, p Policy) Plan {
	t.Helper()
	got, err := Make(t.Context(), s, s.describe, scope(last), p, now, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func days(items []Item) string {
	var out []string
	for _, i := range items {
		out = append(out, i.Created.Format("01-02"))
	}
	return strings.Join(out, " ")
}

func TestAYearOfNightlyBackups(t *testing.T) {
	s := newShelf()
	var last string
	for d := 365; d >= 0; d-- {
		last = s.add("job", now.AddDate(0, 0, -d).Add(-9*time.Hour))
	}
	p := plan(t, s, last, usual)
	// Seven days, four Sundays (the last one today's week), six month ends.
	if got, want := days(p.Keep), "12-22 12-21 12-20 12-19 12-18 12-17 12-16 12-13 12-06 11-30 10-31 09-30 08-31 07-31"; got != want {
		t.Fatalf("kept %s\nwant %s", got, want)
	}
	if len(p.Keep)+len(p.Remove) != 366 || p.Others != 0 {
		t.Fatalf("%d kept, %d removed, %d others", len(p.Keep), len(p.Remove), p.Others)
	}
	n, err := Apply(t.Context(), s, p, p.Code)
	if err != nil || n != 2*len(p.Remove) || len(s.snapshots) != 2*len(p.Keep) {
		t.Fatalf("removed %d: %v", n, err)
	}
	if !slices.Equal(s.verified, []string{p.Keep[0].Tree, p.Keep[0].Record}) {
		t.Fatalf("verified %v", s.verified)
	}
	// Doing it again must not eat further into the history.
	if again := plan(t, s, last, usual); !again.Empty() || days(again.Keep) != days(p.Keep) {
		t.Fatalf("second plan: keep %s, remove %s", days(again.Keep), days(again.Remove))
	}
}

func TestGapsDoNotUseUpHistory(t *testing.T) {
	s := newShelf()
	for _, d := range []int{400, 300, 200, 100, 50, 3, 2} {
		s.add("job", now.AddDate(0, 0, -d))
	}
	last := s.add("job", now.Add(-time.Hour))
	if p := plan(t, s, last, usual); !p.Empty() || len(p.Keep) != 8 {
		t.Fatalf("keep %s, remove %s", days(p.Keep), days(p.Remove))
	}
}

func TestDayBoundaryFollowsTheZone(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no time zone data")
	}
	s := newShelf()
	s.add("job", time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC))         // December 20 in Chicago.
	s.add("job", time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC))         // December 21.
	last := s.add("job", time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)) // December 21 again.
	s.add("job", time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC))         // December 20 again.
	p, err := Make(t.Context(), s, s.describe, scope(last), Policy{Latest: 2, Daily: 2}, now, chicago)
	if err != nil || len(p.Keep) != 3 || len(p.Remove) != 1 || p.Remove[0].Record != "record6" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestWeekAcrossTheNewYear(t *testing.T) {
	s := newShelf()
	s.add("job", time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)) // All in ISO week 2026-53.
	s.add("job", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	s.add("job", time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	last := s.add("job", time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	p, err := Make(t.Context(), s, s.describe, scope(last), Policy{Latest: 2, Weekly: 2}, time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC), time.UTC)
	if err != nil || days(p.Remove) != "12-31 12-30" {
		t.Fatalf("remove %s: %v", days(p.Remove), err)
	}
}

func TestOtherBackupsAreNeverTouched(t *testing.T) {
	s := newShelf()
	for d := 40; d > 0; d-- {
		s.add("other-job", now.AddDate(0, 0, -d))
	}
	s.add("job", now.Add(-3*time.Hour))
	s.add("job", now.Add(-2*time.Hour))
	last := s.add("job", now.Add(-time.Hour))
	s.snapshots = append(s.snapshots, Snapshot{"manual", "", "pc", "/source", now.AddDate(-1, 0, 0)},
		Snapshot{"elsewhere", "r1", "pc2", "/source", now.AddDate(-1, 0, 0)}, Snapshot{"folder2", "r2", "pc", "/other", now.AddDate(-1, 0, 0)})
	p := plan(t, s, last, Policy{Latest: 2})
	if len(p.Remove) != 1 || len(p.Unfinished) != 0 || p.Others != 83 {
		t.Fatalf("%d removed, %d unfinished, %d others", len(p.Remove), len(p.Unfinished), p.Others)
	}
	if n, err := Apply(t.Context(), s, p, p.Code); n != 2 || err != nil || len(s.snapshots) != 87 {
		t.Fatalf("%d %v, %d left", n, err, len(s.snapshots))
	}
}

func TestLeftoversOfFailedRuns(t *testing.T) {
	s := newShelf()
	s.loose("old", now.AddDate(0, 0, -20), "file")
	s.loose("recent", now.AddDate(0, 0, -3), "file")
	s.add("job", now.Add(-2*time.Hour))
	last := s.add("job", now.Add(-time.Hour))
	p := plan(t, s, last, usual)
	if len(p.Unfinished) != 1 || p.Unfinished[0].ID != "old" || p.Others != 1 || p.Empty() {
		t.Fatalf("%+v", p)
	}
	if n, err := Apply(t.Context(), s, p, p.Code); n != 1 || err != nil || !slices.Equal(s.removed, []string{"old"}) {
		t.Fatalf("%d %v %v", n, err, s.removed)
	}
}

func TestAnythingUnclearStopsIt(t *testing.T) {
	for name, change := range map[string]func(s *shelf, last *string, p *Policy){
		"damaged or newer record": func(s *shelf, _ *string, _ *Policy) {
			s.loose("strange", now.AddDate(0, 0, -30), "record.jsonl", job.ManifestName, "extra")
		},
		"finished backup without files": func(s *shelf, _ *string, _ *Policy) {
			s.snapshots = slices.DeleteFunc(s.snapshots, func(x Snapshot) bool { return x.ID == "tree0" })
		},
		"two records for the same files": func(s *shelf, _ *string, _ *Policy) {
			r := s.records["record0"]
			r.TreeSnapshot = "tree2"
			s.records["record0"] = r
		},
		"record that names itself": func(s *shelf, _ *string, _ *Policy) {
			r := s.records["record0"]
			r.TreeSnapshot = "record0"
			s.records["record0"] = r
		},
		"listed twice":           func(s *shelf, _ *string, _ *Policy) { s.snapshots = append(s.snapshots, s.snapshots[0]) },
		"no date":                func(s *shelf, _ *string, _ *Policy) { s.snapshots[0].Start = time.Time{} },
		"not the last good one":  func(_ *shelf, last *string, _ *Policy) { *last = "record0" },
		"nothing noted here":     func(_ *shelf, last *string, _ *Policy) { *last = "" },
		"clock wrong":            func(s *shelf, last *string, _ *Policy) { *last = s.add("job", now.Add(3*time.Hour)) },
		"backups have stopped":   func(s *shelf, last *string, _ *Policy) { *s = *newShelf(); *last = s.add("job", now.AddDate(0, 0, -8)) },
		"no backup of this job":  func(s *shelf, last *string, _ *Policy) { *s = *newShelf(); *last = s.add("other", now) },
		"policy keeps only one":  func(_ *shelf, _ *string, p *Policy) { p.Latest = 1 },
		"policy with a negative": func(_ *shelf, _ *string, p *Policy) { p.Daily = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			s := newShelf()
			s.add("job", now.Add(-5*time.Hour))
			s.add("job", now.Add(-4*time.Hour))
			last, p := s.add("job", now.Add(-time.Hour)), Policy{Latest: 2}
			change(s, &last, &p)
			if got, err := Make(t.Context(), s, s.describe, scope(last), p, now, time.UTC); err == nil || got.Code != "" {
				t.Fatalf("planned: %+v", got)
			}
		})
	}
	s := newShelf()
	last := s.add("job", now)
	s.loose("old", now.AddDate(0, 0, -30), "file")
	broken := func(ctx context.Context, id string) (job.RunInfo, error) {
		if id == "old" {
			return job.RunInfo{}, &job.Failure{Reason: job.EngineFailed}
		}
		return s.describe(ctx, id)
	}
	if _, err := Make(t.Context(), s, broken, scope(last), usual, now, time.UTC); err == nil {
		t.Fatal("unreadable backup ignored")
	}
}

func TestApplyRefusals(t *testing.T) {
	setUp := func(t *testing.T) (*shelf, Plan) {
		t.Helper()
		s := newShelf()
		for h := 9; h > 1; h-- {
			s.add("job", now.Add(-time.Duration(h)*time.Hour))
		}
		last := s.add("job", now.Add(-time.Hour))
		p := plan(t, s, last, Policy{Latest: 2})
		if len(p.Remove) != 7 {
			t.Fatalf("%d", len(p.Remove))
		}
		return s, p
	}
	none := func(t *testing.T, s *shelf, p Plan, code string) {
		t.Helper()
		if n, err := Apply(t.Context(), s, p, code); err == nil || n != 0 || len(s.removed) != 0 {
			t.Fatalf("removed %d %v: %v", n, s.removed, err)
		}
	}
	s, p := setUp(t)
	none(t, s, p, "")
	none(t, s, p, "000000000000")
	none(t, s, Plan{}, "")
	p.Code = ""
	none(t, s, p, "")

	s, p = setUp(t)
	s.onVerify = func() error { return errors.New("damaged") }
	none(t, s, p, p.Code)

	s, p = setUp(t) // A backup is made while the owner reads the plan.
	s.add("job", now)
	none(t, s, p, p.Code)

	s, p = setUp(t)
	p.Keep = p.Keep[:1]
	none(t, s, p, p.Code)

	s, p = setUp(t)
	p.Keep, p.Remove = nil, nil
	none(t, s, p, p.Code)

	s, p = setUp(t) // A plan that contradicts itself.
	p.Remove = append(p.Remove, p.Keep[0])
	if _, err := Apply(t.Context(), s, p, p.Code); err == nil || slices.Contains(s.removed, p.Keep[0].Record) || slices.Contains(s.removed, p.Keep[0].Tree) {
		t.Fatalf("removed a kept backup: %v %v", s.removed, err)
	}

	// Interrupted: the record goes before its files, and the rest is untouched.
	s, p = setUp(t)
	count := 0
	s.onRemove = func(string) error {
		if count++; count == 4 {
			return errors.New("unplugged")
		}
		return nil
	}
	n, err := Apply(t.Context(), s, p, p.Code)
	if err == nil || n != 3 || !slices.Equal(s.removed, []string{"record0", "tree0", "record2"}) {
		t.Fatalf("%d %v %v", n, s.removed, err)
	}

	// Something else disappears at the same time.
	s, p = setUp(t)
	s.onRemove = func(id string) error {
		if id == "tree0" {
			s.snapshots = slices.DeleteFunc(s.snapshots, func(x Snapshot) bool { return x.ID == p.Keep[0].Tree })
		}
		return nil
	}
	if _, err := Apply(t.Context(), s, p, p.Code); err == nil || !strings.Contains(err.Error(), "missing "+p.Keep[0].Tree) {
		t.Fatalf("loss not noticed: %v", err)
	}
}

func TestCodeFollowsThePlan(t *testing.T) {
	build := func() (*shelf, string) {
		s := newShelf()
		s.add("job", now.Add(-3*time.Hour))
		s.add("job", now.Add(-2*time.Hour))
		return s, s.add("job", now.Add(-time.Hour))
	}
	s, last := build()
	first := plan(t, s, last, Policy{Latest: 2}).Code
	later, err := Make(t.Context(), s, s.describe, scope(last), Policy{Latest: 2}, now.Add(time.Hour), time.UTC)
	if err != nil || later.Code != first {
		t.Fatal("the code changed although nothing else did")
	}
	if a, b := plan(t, s, last, Policy{Latest: 2, Monthly: 1}), plan(t, s, last, Policy{Latest: 2, Monthly: 2}); a.Code == b.Code || a.Code == first {
		t.Fatal("another policy has the same code")
	}
	s.snapshots = append(s.snapshots, Snapshot{"new", "", "x", "/x", now})
	if plan(t, s, last, Policy{Latest: 2}).Code == first {
		t.Fatal("another snapshot has the same code")
	}
}
