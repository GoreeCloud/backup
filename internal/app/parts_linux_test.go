package app

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/retention"
)

// paused gives a folder a made-up app that notes each call.
func paused(t *testing.T, b *bench, text string) (*Pause, func() string) {
	t.Helper()
	root := t.TempDir()
	log, program := filepath.Join(root, "log"), filepath.Join(root, "app")
	check(t, os.WriteFile(program, []byte("#!/bin/sh\necho \"$1\" >> '"+log+"'\n"+text+"\n"), 0o700))
	return &Pause{Program: program, MaxSeconds: 60}, func() string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.Join(strings.Fields(string(b)), " ")
	}
}

func TestSeveralFolders(t *testing.T) {
	b := needsKopia(t)
	photos := filepath.Join(filepath.Dir(b.c.Source), "private-photos")
	check(t, os.Mkdir(photos, 0o700))
	check(t, os.WriteFile(filepath.Join(photos, "one"), []byte("synthetic photo"), 0o600))
	pause, calls := paused(t, b, "")
	docs := b.c.Source
	b.c.Source, b.c.Folders = "", []Folder{{Name: "docs", Source: docs, Pause: pause}, {Name: "photos", Source: photos}}
	b.c.Retention = &retention.Policy{Latest: 2}
	b.save()
	b.expect(OK, "", "create")
	b.expect(OK, "docs: Backup complete: 2 files, 22 bytes", "run")
	if !strings.Contains(b.out.String(), "photos: Backup complete: 1 files, 15 bytes") || !strings.Contains(b.out.String(), " Paused for ") {
		t.Fatalf("said %q", b.out.String())
	}
	if did := calls(); did != "pause resume" {
		t.Fatalf("app: %q", did)
	}
	b.expect(OK, "docs: ", "status")
	if !strings.Contains(b.out.String(), "photos: ") {
		t.Fatalf("status: %q", b.out.String())
	}

	// One that fails does not keep the other from being backed up, and is not
	// hidden by it.
	check(t, syscall.Mkfifo(filepath.Join(docs, "pipe"), 0o600))
	b.expect(Declined, "photos: Backup complete", "run")
	if !strings.Contains(b.err.String(), "docs: the source holds something") || !strings.Contains(b.err.String(), "folder-docs/last-problem.txt") {
		t.Fatalf("said %q", b.err.String())
	}
	if did := calls(); did != "" {
		t.Fatalf("paused for a backup that was refused before that: %q", did)
	}
	b.expect(Problem, "docs: the backup of", "status")
	if strings.Contains(b.out.String(), "photos: the backup") {
		t.Fatalf("status: %q", b.out.String())
	}
	check(t, os.Remove(filepath.Join(docs, "pipe")))
	b.see = func(_ string, o *recovery.DestinationObservation) error { o.External = false; return nil }
	b.expect(Declined, "photos: the enrolled drive is not there", "run")
	b.expect(Problem, "docs: the backup of", "status")
	b.see = nil
	if did := calls(); did != "" {
		t.Fatalf("paused for a backup that could not start: %q", did)
	}
	b.expect(OK, "", "run")

	b.expect(OK, "synthetic-job_photos", "list")
	b.expect(Usage, "--name: docs, photos", "recover", "--target", filepath.Join(t.TempDir(), "x"))
	b.expect(Usage, "--name: docs, photos", "recover", "--name", "music", "--target", filepath.Join(t.TempDir(), "x"))
	target := filepath.Join(t.TempDir(), "restored")
	b.expect(OK, "Restored and checked: 1 files", "recover", "--name", "photos", "--target", target)
	same(t, photos, target)

	// Removing old backups of one folder leaves the others alone.
	b.expect(Usage, "--name: docs, photos", "prune")
	b.expect(OK, "Would remove 1:", "prune", "--name", "photos")
	fields := strings.Fields(b.out.String())
	b.expect(OK, "Nothing to remove", "prune", "--name", "docs", "--confirm", fields[len(fields)-1])
	b.expect(OK, "Kept 2", "prune", "--name", "photos", "--confirm", fields[len(fields)-1])
	b.expect(OK, "synthetic-job_docs", "list")
	if n := strings.Count(b.out.String(), "_docs"); n != 2 {
		t.Fatalf("%d backups of docs left", n)
	}
	b.expect(OK, "OK", "status")

	// The app comes back late: the backup is good, but this must not go unnoticed.
	bad, _ := paused(t, b, `[ "$1" = pause ]`)
	b.c.Folders[0].Pause = bad
	b.save()
	b.expect(Problem, "docs: an app could not be started again", "run")
	if !strings.Contains(b.out.String(), "docs: Backup complete") || !strings.Contains(b.out.String(), "photos: Backup complete") {
		t.Fatalf("said %q", b.out.String())
	}
	b.expect(Problem, "docs: an app may still be paused since", "status")
	b.c.Folders[0].Pause = pause
	b.save()
	b.expect(OK, "docs: Started again", "run") // Before anything else.
	// Even after a good backup, most is copied before the pause.
	var last job.Result
	check(t, readJSON(b.c.parts()[0].state, successFile, &last))
	if len(last.Unfinished) != 1 {
		t.Fatalf("%d copies were made before the pause", len(last.Unfinished))
	}
	b.expect(OK, "OK", "status")
}

func TestNothingStaysPausedAfterACrash(t *testing.T) {
	a := newAlerts(t)
	pause, calls := paused(t, a.bench, "")
	a.c.Pause = pause
	a.save()
	mark := func() { a.put(pausedFile, pausedMark{1, a.now}) }
	a.expect(OK, "", "resume")
	if did := calls(); did != "" {
		t.Fatalf("resumed although nothing was paused: %q", did)
	}
	mark()
	a.expect(Problem, "an app may still be paused since", "status")
	lock, err := os.Create(filepath.Join(a.c.State, "lock"))
	check(t, err)
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	a.expect(OK, "A backup is running", "resume")
	a.silent("a backup is running")
	if did := calls(); did != "" {
		t.Fatalf("resumed during a backup: %q", did)
	}
	check(t, lock.Close())
	a.expect(OK, "Started again", "resume")
	a.expect(OK, "", "resume")
	if did := calls(); did != "resume" {
		t.Fatalf("app: %q", did)
	}
	mark()
	a.silent("the hourly check started it again")
	if did := calls(); did != "resume" {
		t.Fatalf("app: %q", did)
	}
	a.expect(OK, "OK", "status")

	broken, calls := paused(t, a.bench, "exit 1")
	a.c.Pause = broken
	a.save()
	mark()
	a.expect(Problem, "could not be started again", "resume")
	if did := calls(); did != "resume resume resume" {
		t.Fatalf("app: %q", did)
	}
	a.says("warning", "an app may still be paused since")
	a.c.Pause = nil // Forgetting the setting does not start the app.
	a.save()
	a.expect(Problem, "could not be started again", "resume")
	check(t, os.WriteFile(filepath.Join(a.c.State, pausedFile), []byte("{"), 0o600))
	a.expect(Problem, "an app may still be paused", "status")
}

func TestFolderSettings(t *testing.T) {
	b := newBench(t)
	source := b.c.Source
	b.c.Source = ""
	b.c.Folders = []Folder{{Name: "docs", Source: source, Pause: &Pause{"/x", 60}}, {Name: "photos", Source: "/private-photos"}}
	b.save()
	b.expect(Declined, "use create first", "run") // These settings are fine.
	good := b.c
	for name, edit := range map[string]func(c *Config){
		"both kinds":          func(c *Config) { c.Source = source },
		"neither":             func(c *Config) { c.Folders = nil },
		"name with a slash":   func(c *Config) { c.Folders[1].Name = "a/b" },
		"no name":             func(c *Config) { c.Folders[1].Name = "" },
		"underscore":          func(c *Config) { c.Folders[1].Name = "a_b" },
		"same name":           func(c *Config) { c.Folders[1].Name = "docs" },
		"same folder":         func(c *Config) { c.Folders[1].Source = source },
		"relative":            func(c *Config) { c.Folders[1].Source = "photos" },
		"backup in a folder":  func(c *Config) { c.Folders[1].Source = filepath.Dir(c.Repository) },
		"state in a folder":   func(c *Config) { c.Folders[1].Source = c.State },
		"pause for all":       func(c *Config) { c.Pause = &Pause{"/x", 60} },
		"relative program":    func(c *Config) { c.Folders[0].Pause = &Pause{"x", 60} },
		"no limit":            func(c *Config) { c.Folders[0].Pause = &Pause{"/x", 0} },
		"very long pause":     func(c *Config) { c.Folders[0].Pause = &Pause{"/x", 86401} },
		"job name too long":   func(c *Config) { c.JobID = strings.Repeat("j", 125) },
		"name with a capital": func(c *Config) { c.Folders[1].Name = "Docs" },
	} {
		b.c = good
		b.c.Folders = append([]Folder(nil), good.Folders...)
		edit(&b.c)
		b.save()
		if code := b.runContext(t.Context(), "run"); code != Usage {
			t.Errorf("%s: exit %d %s", name, code, b.err.String())
		}
	}
}

func TestScheduleWithPause(t *testing.T) {
	b := newBench(t)
	pause := &Pause{"/x", 60}
	b.c.Folders = []Folder{{Name: "docs", Source: b.c.Source, Pause: pause}, {Name: "photos", Source: "/private-photos"}}
	b.c.Source, b.c.Alert = "", &Alert{"/y"}
	b.save()
	units := t.TempDir()
	if code := (&App{Out: &b.out, Err: &b.err}).Run(t.Context(), []string{"schedule", "--config", b.file, "--folder", units, "--at", "03:30"}); code != OK {
		t.Fatalf("exit %d %s", code, b.err.String())
	}
	if !strings.Contains(b.out.String(), "enable --now gc-backup-synthetic-job.timer gc-backup-synthetic-job-resume.service gc-backup-synthetic-job-check.timer\n") {
		t.Fatalf("said %q", b.out.String())
	}
	text, err := os.ReadFile(filepath.Join(units, "gc-backup-synthetic-job.service"))
	check(t, err)
	resume, alert := strings.Index(string(text), "\"resume\" "), strings.Index(string(text), "\"alert\" ")
	if resume < 0 || alert < resume || !strings.Contains(string(text), "TimeoutStartSec=1240\nTimeoutStopSec=900\n") {
		t.Fatalf("service: %s", text)
	}
	if _, err := os.Stat(filepath.Join(units, "gc-backup-synthetic-job-resume.service")); err != nil {
		t.Fatal(err)
	}
}

func TestWorse(t *testing.T) {
	for _, x := range [][3]int{{OK, OK, OK}, {OK, Declined, Declined}, {Declined, OK, Declined}, {Declined, Problem, Problem}, {Problem, Declined, Problem}, {Problem, OK, Problem}} {
		if got := worse(x[0], x[1]); got != x[2] {
			t.Errorf("%v: %d", x, got)
		}
	}
}
