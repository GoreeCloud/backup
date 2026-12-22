package app

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
)

// alerts is a computer with a made-up alert program that keeps every message.
type alerts struct {
	*bench
	inbox string
	now   time.Time
	good  job.Result
}

func newAlerts(t *testing.T) *alerts {
	t.Helper()
	b := newBench(t)
	root := filepath.Dir(b.file)
	a := &alerts{bench: b, inbox: filepath.Join(root, "inbox"), now: time.Now().UTC()}
	b.c.Alert = &Alert{Program: filepath.Join(root, "send")}
	a.program("{ echo \"[$1]\"; cat; } >> '" + a.inbox + "'")
	b.save()
	check(t, os.MkdirAll(b.c.State, 0o700))
	a.good = job.Result{Version: 1, State: job.Succeeded, Started: a.now, Finished: a.now, Files: 2, Bytes: 22}
	a.put(successFile, a.good)
	a.put(attemptFile, a.good)
	return a
}

func (a *alerts) program(text string) {
	a.t.Helper()
	os.Remove(a.c.Alert.Program)
	check(a.t, os.WriteFile(a.c.Alert.Program, []byte("#!/bin/sh\n"+text+"\n"), 0o700))
}

func (a *alerts) put(name string, v any) {
	a.t.Helper()
	check(a.t, writeJSON(a.c.State, name, v))
}

func (a *alerts) failed(started time.Time) {
	a.t.Helper()
	a.put(attemptFile, job.Result{Version: 1, State: job.Failed, Reason: job.IncompleteBackup, Started: started})
}

// told runs the check and returns the new messages.
func (a *alerts) told(code int) string {
	a.t.Helper()
	os.Remove(a.inbox)
	a.expect(code, "", "alert")
	text, err := os.ReadFile(a.inbox)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.t.Fatal(err)
	}
	return string(text)
}

// earlier makes the last message look older.
func (a *alerts) earlier(age time.Duration) {
	a.t.Helper()
	var last alerted
	check(a.t, readJSON(a.c.State, alertFile, &last))
	last.Sent = last.Sent.Add(-age)
	a.put(alertFile, last)
}

func (a *alerts) silent(why string) {
	a.t.Helper()
	if got := a.told(OK); got != "" {
		a.t.Fatalf("%s: said %q", why, got)
	}
}

func (a *alerts) says(state, part string) {
	a.t.Helper()
	got := a.told(OK)
	if !strings.HasPrefix(got, "["+state+"]\nGoreeCloud Backup on synthetic, job synthetic-job: ") || !strings.Contains(got, part) || strings.Count(got, "GoreeCloud") != 1 {
		a.t.Fatalf("said %q, want %s and %q", got, state, part)
	}
}

func TestAlertsSayEachThingOnce(t *testing.T) {
	a := newAlerts(t)
	a.expect(Problem, "never been checked", "status")
	a.silent("all is well")
	a.expect(OK, "OK", "status")

	a.failed(a.now)
	a.says("warning", "does not hold everything")
	a.silent("already said")
	a.earlier(23 * time.Hour)
	a.silent("said today")
	a.earlier(time.Hour)
	a.says("warning", "does not hold everything") // Every day.
	a.earlier(-48 * time.Hour)
	a.says("warning", "does not hold everything") // The clock was wrong then.
	a.failed(a.now.Add(-time.Hour))
	a.says("warning", "does not hold everything") // Another night, another failure.

	// A backup in progress hides the failure, but it is not good news yet.
	a.put(attemptFile, job.Result{Version: 1, State: inProgress, Started: a.now})
	lock, err := os.Create(filepath.Join(a.c.State, "lock"))
	check(t, err)
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	a.silent("still running")
	check(t, lock.Close())
	a.says("warning", "was interrupted")

	a.put(attemptFile, a.good)
	a.says("ok", "OK again")
	a.silent("already said")

	old := a.good
	old.Finished = a.now.Add(-27 * time.Hour)
	a.put(successFile, old)
	a.says("warning", "the last good backup is from")
	a.silent("already said")
	a.failed(a.now)
	a.says("warning", "does not hold everything")
	a.put(attemptFile, a.good)
	a.silent("only one problem left")
	a.put(successFile, a.good)
	a.says("ok", "OK again")
}

func TestAlertsThatCannotBeSent(t *testing.T) {
	a := newAlerts(t)
	a.failed(a.now)
	send, err := os.ReadFile(a.c.Alert.Program)
	check(t, err)
	a.program("exit 1")
	if a.told(Problem) != "" {
		t.Fatal("something arrived")
	}
	a.expect(Problem, "the last alert could not be sent", "status")
	check(t, os.WriteFile(a.c.Alert.Program, send, 0o700))
	a.says("warning", "does not hold everything")
	a.expect(Problem, "does not hold everything", "status")
	if strings.Contains(a.out.String(), "could not be sent") {
		t.Fatal("old complaint kept")
	}

	// Good news that cannot be sent is not forgotten either.
	a.put(attemptFile, a.good)
	check(t, os.Chmod(a.c.Alert.Program, 0o722))
	a.expect(Problem, "can be changed by others", "alert")
	check(t, os.Chmod(a.c.Alert.Program, 0o700))
	a.says("ok", "OK again")
	check(t, os.Remove(a.c.Alert.Program))
	a.silent("nothing to say")
	a.failed(a.now)
	a.expect(Problem, "was not found", "alert")

	// Nobody checks anymore.
	var last alerted
	check(t, readJSON(a.c.State, alertFile, &last))
	last.Checked, last.Failed = a.now.Add(-4*time.Hour), false
	a.put(alertFile, last)
	a.expect(Problem, "alerts have not been checked since", "status")
	check(t, os.WriteFile(filepath.Join(a.c.State, alertFile), []byte("{"), 0o600))
	a.program(strings.TrimPrefix(string(send), "#!/bin/sh\n"))
	a.says("warning", "does not hold everything") // Rather twice than never.

	a.c.Alert = nil
	a.save()
	a.expect(Usage, "no alert section", "alert")
	a.c.Alert = &Alert{Program: "send"}
	a.save()
	a.expect(Usage, "full path", "alert")
}

func TestSchedule(t *testing.T) {
	a := newAlerts(t)
	units := filepath.Join(t.TempDir(), "units")
	run := func(code int, says string, arguments ...string) {
		t.Helper()
		a.out.Reset()
		a.err.Reset()
		got := (&App{Out: &a.out, Err: &a.err}).Run(t.Context(), append([]string{"schedule"}, arguments...))
		if said := a.out.String() + a.err.String(); got != code || !strings.Contains(said, says) {
			t.Fatalf("%v: exit %d, said %q", arguments, got, said)
		}
	}
	job := []string{"--config", a.file, "--folder", units}
	run(Problem, "could not be written", append(job, "--at", "03:30")...) // The folder is not made.
	check(t, os.Mkdir(units, 0o700))
	for _, at := range []string{"", "3:30", "24:00", "03:60", "03:30\nExecStart=/x"} {
		run(Usage, "--at must be", append(job, "--at", at)...)
	}
	for _, zone := range []string{"Local", "Nowhere/Town", "../UTC", "UTC\nX=1"} {
		run(Usage, "--time-zone", append(job, "--at", "03:30", "--time-zone", zone)...)
	}
	run(Usage, "not both", "--folder", units, "--at", "03:30")
	run(Usage, "not both", append(job, "--vouch-config", a.file)...)
	run(Usage, "full path", "--config", a.file, "--folder", "units", "--at", "03:30")
	if left, err := os.ReadDir(units); err != nil || len(left) != 0 {
		t.Fatalf("written although refused: %v %v", left, err)
	}
	run(OK, "enable --now gc-backup-synthetic-job.timer gc-backup-synthetic-job-check.timer\n", append(job, "--at", "03:30", "--time-zone", "America/Chicago")...)
	read := func(name string) string {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(units, name))
		check(t, err)
		return string(text)
	}
	timer := read("gc-backup-synthetic-job.timer")
	if !strings.Contains(timer, "\nOnCalendar=*-*-* 03:30:00 America/Chicago\nPersistent=true\n") {
		t.Fatalf("timer: %s", timer)
	}
	program, err := os.Executable()
	check(t, err)
	service := read("gc-backup-synthetic-job.service")
	if !strings.Contains(service, "\nExecStart=\""+program+"\" \"run\" \"--config\" \""+a.file+"\"\nExecStopPost=-\""+program+"\" \"alert\"") ||
		!strings.Contains(service, "\nTimeoutStartSec=1070\n") {
		t.Fatalf("service: %s", service)
	}
	run(OK, "", append(job, "--at", "04:15")...) // Its own files may be replaced.
	if !strings.Contains(read("gc-backup-synthetic-job.timer"), "*-*-* 04:15:00\n") {
		t.Fatal("not replaced")
	}

	// A file of the owner stays, and so do all others.
	mine := filepath.Join(units, "gc-backup-synthetic-job-check.timer")
	check(t, os.WriteFile(mine, []byte("mine"), 0o600))
	run(Declined, "nothing was changed", append(job, "--at", "05:00")...)
	if read("gc-backup-synthetic-job-check.timer") != "mine" || !strings.Contains(read("gc-backup-synthetic-job.timer"), "04:15") {
		t.Fatal("changed although refused")
	}
	check(t, os.Remove(mine))

	h, _ := newHolder(t, "/media/example/drive/repository")
	run(Usage, "has no --at", "--vouch-config", h.file, "--folder", units, "--at", "03:30")
	run(OK, "enable --now gc-backup-vouch-drive1.service\n", "--vouch-config", h.file, "--folder", units)
	h.c.Drive.DestinationID = "a/../b"
	h.save()
	run(Usage, "no valid name", "--vouch-config", h.file, "--folder", units)

	// Without alerts, there is nothing to check every hour.
	a.c.Alert = nil
	a.save()
	other := t.TempDir()
	run(OK, "enable --now gc-backup-synthetic-job.timer\n", "--config", a.file, "--folder", other, "--at", "03:30")
	if left, err := os.ReadDir(other); err != nil || len(left) != 2 {
		t.Fatalf("%v %v", left, err)
	}
	a.c.Alert = &Alert{Program: "/x"}

	// Odd paths must survive the quoting, or be refused.
	odd := filepath.Join(filepath.Dir(a.file), "50% off; #1 file.json")
	a.file = odd
	a.save()
	run(OK, "", "--config", odd, "--folder", units, "--at", "03:30")
	if !strings.Contains(read("gc-backup-synthetic-job.service"), "/50%% off; #1 file.json\"\n") {
		t.Fatal("systemd would read another file name")
	}
	for _, name := range []string{"a\"b", "a\\b", "a$b", "a\nb"} {
		a.file = filepath.Join(filepath.Dir(odd), name)
		a.save()
		run(Usage, "cannot be used in a schedule", "--config", a.file, "--folder", units, "--at", "03:30")
	}
	analyze, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Log("systemd-analyze is not here; the files were not checked by systemd itself")
		return
	}
	for _, name := range []string{"gc-backup-synthetic-job.service", "gc-backup-synthetic-job.timer", "gc-backup-synthetic-job-check.service", "gc-backup-synthetic-job-check.timer", "gc-backup-vouch-drive1.service"} {
		out, err := exec.Command(analyze, "--man=no", "verify", filepath.Join(units, name)).CombinedOutput()
		if err != nil || strings.Contains(string(out), units) || strings.Contains(string(out), "gc-backup-") {
			t.Fatalf("systemd does not accept %s: %v %s", name, err, out)
		}
	}
}
