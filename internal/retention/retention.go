// Package retention decides which old backups may be removed, and removes them.
//
// It is separate from making backups, which cannot delete anything. A plan is
// always shown first and carries a code. Removal needs that exact code, so what is
// removed is what was shown. If anything in the repository is not understood,
// nothing is removed.
package retention

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
)

const (
	minLatest = 2
	// staleAfter stops removal when new backups are no longer being made.
	staleAfter = 7 * 24 * time.Hour
	// unfinishedAfter leaves time to look into a failed run.
	unfinishedAfter = 7 * 24 * time.Hour
	clockSlack      = time.Hour
)

// Policy says how much history to keep. A day, week or month counts only if it
// has a backup, so a gap in the backups never uses up history.
type Policy struct {
	Latest  int `json:"latest"` // The newest backups, whatever their dates.
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

func (p Policy) Validate() error {
	if p.Latest < minLatest {
		return fmt.Errorf("at least the latest %d backups must be kept", minLatest)
	}
	for _, n := range []int{p.Latest, p.Daily, p.Weekly, p.Monthly} {
		if n < 0 || n > 10000 {
			return errors.New("history to keep must be between 0 and 10000")
		}
	}
	return nil
}

// Snapshot is one entry in the repository, whoever made it.
type Snapshot struct {
	ID       string
	RunID    string // Empty if it was not made by a job.
	Computer string
	Source   string
	Start    time.Time
}

// Store is what planning may do: only read.
type Store interface {
	Snapshots(ctx context.Context) ([]Snapshot, error)
	// TopNames lists the names at the top of a snapshot.
	TopNames(ctx context.Context, id string) ([]string, error)
	Verify(ctx context.Context, ids ...string) error
}

// Remover can also delete. Nothing else in this project can.
type Remover interface {
	Store
	Remove(ctx context.Context, id string) error
}

// Scope limits a plan to the backups of one job on one computer.
type Scope struct {
	RepositoryID, JobID, Computer, Source string
	LastGood                              string // Record this computer noted last.
}

// Item is one backup in a plan.
type Item struct {
	Record  string
	Tree    string
	Created time.Time
	Files   int
	Bytes   int64
	Why     []string // Why it is kept. Empty for a removal.
}

// Plan lists every backup of the job, newest first.
type Plan struct {
	Keep       []Item
	Remove     []Item
	Unfinished []Snapshot // Left over from failed runs, to be removed.
	Others     int        // Not from this job. Never touched.
	Code       string

	all []string // Every snapshot when the plan was made.
}

// Empty reports whether there is nothing to remove.
func (p Plan) Empty() bool { return len(p.Remove)+len(p.Unfinished) == 0 }

func stop(format string, a ...any) error {
	return fmt.Errorf("nothing was removed: "+format, a...)
}

// Make reads the whole repository and plans. describe is job.Runner.Describe.
func Make(ctx context.Context, store Store, describe func(ctx context.Context, record string) (job.RunInfo, error), scope Scope, policy Policy, now time.Time, zone *time.Location) (Plan, error) {
	var none Plan
	if err := policy.Validate(); err != nil {
		return none, err
	}
	found, err := store.Snapshots(ctx)
	if err != nil {
		return none, err
	}
	var plan Plan
	exists := map[string]Snapshot{}
	for _, s := range found {
		if s.ID == "" || !exists[s.ID].Start.IsZero() || s.Start.IsZero() {
			return none, stop("the list of backups is not consistent")
		}
		exists[s.ID] = s
		plan.all = append(plan.all, s.ID)
	}
	slices.Sort(plan.all)

	var runs []Item
	used := map[string]bool{} // Snapshots that belong to a finished backup.
	var loose []Snapshot
	for _, s := range found {
		if s.RunID == "" {
			continue
		}
		info, err := describe(ctx, s.ID)
		var f *job.Failure
		if errors.As(err, &f) && f.Reason == job.InvalidRecord {
			loose = append(loose, s)
			continue
		}
		if err != nil {
			return none, err
		}
		if used[s.ID] || used[info.TreeSnapshot] || info.TreeSnapshot == s.ID {
			return none, stop("two backups use the same snapshot")
		}
		if _, ok := exists[info.TreeSnapshot]; !ok {
			return none, stop("a finished backup has lost its files")
		}
		used[s.ID], used[info.TreeSnapshot] = true, true
		if info.JobID != scope.JobID {
			continue
		}
		runs = append(runs, Item{Record: s.ID, Tree: info.TreeSnapshot, Created: info.Created, Files: info.Files, Bytes: info.Bytes})
	}
	// Most of these are the files of finished backups. Of the rest, a record that
	// is damaged or from a newer version must never pass for a leftover.
	loose = slices.DeleteFunc(loose, func(s Snapshot) bool { return used[s.ID] })
	for _, s := range loose {
		names, err := store.TopNames(ctx, s.ID)
		if err != nil {
			return none, err
		}
		if slices.Contains(names, job.ManifestName) {
			return none, stop("a backup record is not understood")
		}
	}
	if len(runs) == 0 {
		return none, stop("this job has no finished backup")
	}
	slices.SortStableFunc(runs, func(a, b Item) int { return b.Created.Compare(a.Created) })
	newest := runs[0]
	switch age := now.Sub(newest.Created); {
	case age < -clockSlack:
		return none, stop("the newest backup is dated in the future; check the clock")
	case age > staleAfter:
		return none, stop("the newest backup is more than seven days old")
	}
	if scope.LastGood != newest.Record {
		return none, stop("the newest backup is not the last good one noted on this computer")
	}

	choose(runs, policy, zone)
	for _, r := range runs {
		if len(r.Why) > 0 {
			plan.Keep = append(plan.Keep, r)
		} else {
			plan.Remove = append(plan.Remove, r)
		}
	}
	for _, s := range loose {
		old := now.Sub(s.Start) > unfinishedAfter && s.Start.Before(newest.Created)
		if s.Computer == scope.Computer && s.Source == scope.Source && old {
			plan.Unfinished = append(plan.Unfinished, s)
		}
	}
	plan.Others = len(found) - 2*len(runs) - len(plan.Unfinished)
	plan.Code, err = code(scope, policy, plan)
	return plan, err
}

// choose marks why each backup is kept. Runs are newest first.
func choose(runs []Item, p Policy, zone *time.Location) {
	for i := range runs {
		if i < p.Latest {
			runs[i].Why = append(runs[i].Why, "latest")
		}
	}
	for _, rule := range []struct {
		name   string
		keep   int
		period func(time.Time) string
	}{
		{"daily", p.Daily, func(t time.Time) string { return t.Format("2006-01-02") }},
		{"weekly", p.Weekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprint(y, "-", w) }},
		{"monthly", p.Monthly, func(t time.Time) string { return t.Format("2006-01") }},
	} {
		seen := map[string]bool{}
		for i := range runs {
			period := rule.period(runs[i].Created.In(zone))
			if !seen[period] && len(seen) < rule.keep {
				seen[period] = true
				runs[i].Why = append(runs[i].Why, rule.name)
			}
		}
	}
}

// code identifies exactly this plan. Any new, missing or different backup, or a
// changed policy, gives another code.
func code(scope Scope, policy Policy, p Plan) (string, error) {
	b, err := json.Marshal(struct {
		Scope      Scope
		Policy     Policy
		All        []string
		Keep       []Item
		Remove     []Item
		Unfinished []Snapshot
	}{scope, policy, p.all, p.Keep, p.Remove, p.Unfinished})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6]), nil
}

// Apply removes what the plan lists. The newest backup is read back in full
// first, because older ones are only safe to remove while it is good. Afterwards
// the repository must hold exactly what the plan keeps.
func Apply(ctx context.Context, store Remover, plan Plan, confirmed string) (removed int, _ error) {
	if plan.Code == "" || confirmed != plan.Code {
		return 0, stop("the code does not match; the backups or settings changed since the plan was shown")
	}
	if len(plan.Keep) == 0 || len(plan.Keep) < minLatest && len(plan.Remove) > 0 {
		return 0, stop("too few backups would remain")
	}
	newest := plan.Keep[0]
	if err := store.Verify(ctx, newest.Tree, newest.Record); err != nil {
		return 0, fmt.Errorf("nothing was removed: the newest backup could not be read back: %w", err)
	}
	now, err := ids(ctx, store)
	if err != nil {
		return 0, err
	}
	if !slices.Equal(now, plan.all) {
		return 0, stop("the repository changed in the meantime")
	}
	kept := map[string]bool{}
	for _, k := range plan.Keep {
		kept[k.Record], kept[k.Tree] = true, true
	}
	var order []string
	for _, r := range slices.Backward(plan.Remove) { // Oldest first.
		// The record goes first. If this is interrupted, the files that remain
		// count as unfinished and never as a backup without files.
		order = append(order, r.Record, r.Tree)
	}
	for _, s := range plan.Unfinished {
		order = append(order, s.ID)
	}
	for _, id := range order {
		if kept[id] || !slices.Contains(plan.all, id) {
			return removed, errors.New("stopped: the plan is not consistent")
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if err := store.Remove(ctx, id); err != nil {
			return removed, fmt.Errorf("stopped after %d of %d: %w", removed, len(order), err)
		}
		removed++
	}
	want := slices.DeleteFunc(slices.Clone(plan.all), func(id string) bool { return slices.Contains(order, id) })
	left, err := ids(ctx, store)
	if err != nil {
		return removed, err
	}
	if !slices.Equal(left, want) {
		return removed, errors.New("the repository does not hold what was meant to be kept: " + strings.Join(difference(want, left), ", "))
	}
	return removed, nil
}

func ids(ctx context.Context, store Store) ([]string, error) {
	found, err := store.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range found {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return out, nil
}

func difference(want, got []string) []string {
	var out []string
	for _, id := range want {
		if !slices.Contains(got, id) {
			out = append(out, "missing "+id)
		}
	}
	for _, id := range got {
		if !slices.Contains(want, id) {
			out = append(out, "unexpected "+id)
		}
	}
	return out
}
