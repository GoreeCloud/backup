package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/kopia"
)

// Alert says how to tell the owner about a problem.
type Alert struct {
	// Program gets the message on its standard input and "warning" or "ok" as
	// its only argument. It must exit with 0 only once the message is sent.
	Program string `json:"program"`
}

const (
	alertFile = "last-alert.json"
	// alertRepeat is how often to repeat a problem that is still there.
	alertRepeat = 24 * time.Hour
	// alertStale is when status says that nothing checks for problems anymore.
	// The check runs every hour.
	alertStale   = 3 * time.Hour
	alertTimeout = time.Minute
)

// alerted is what the owner was told last.
type alerted struct {
	Version  int       `json:"version"`
	Checked  time.Time `json:"checked"`
	Sent     time.Time `json:"sent"`
	Warnings []string  `json:"warnings"` // As sent. Empty after good news.
	Failed   bool      `json:"failed"`   // The last message could not be sent.
}

// warnings lists what is wrong with the backups. running is set during a backup.
func warnings(c Config, maxAge time.Duration) (found []string, last job.Result, running time.Time) {
	if err := readJSON(c.State, successFile, &last); err != nil {
		found = append(found, "no good backup is known")
	} else if age := time.Since(last.Finished); age > maxAge || age < -time.Hour {
		found = append(found, "the last good backup is from "+when(last.Finished))
	}
	var attempt job.Result
	switch err := readJSON(c.State, attemptFile, &attempt); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		found = append(found, "the backup history cannot be read")
	case attempt.State == inProgress && !kopia.Busy(c.State):
		found = append(found, "the backup started "+when(attempt.Started)+" was interrupted")
	case attempt.State == inProgress:
		running = attempt.Started
	case attempt.State != job.Succeeded:
		found = append(found, "the backup of "+when(attempt.Started)+" did not succeed: "+explain(attempt.Reason))
	}
	return found, last, running
}

// alertProblems lists what is wrong with the alerts themselves.
func alertProblems(c Config) []string {
	if c.Alert == nil {
		return nil
	}
	var last alerted
	if err := readJSON(c.State, alertFile, &last); err != nil {
		return []string{"alerts have never been checked; is the schedule on?"}
	}
	var found []string
	if age := time.Since(last.Checked); age > alertStale || age < -time.Hour {
		found = append(found, "alerts have not been checked since "+when(last.Checked))
	}
	if last.Failed {
		found = append(found, "the last alert could not be sent")
	}
	return found
}

// alert tells the owner about a new problem, repeats an old one every day, and
// says once when all is well again. It exits with 0 if nothing is left to say.
func (a *App) alert(ctx context.Context, c Config, maxAge time.Duration) int {
	if c.Alert == nil {
		return a.fail(Usage, errors.New("the settings file has no alert section"))
	}
	if err := os.MkdirAll(c.State, 0o700); err != nil {
		return a.fail(Problem, err)
	}
	// The hourly check and the end of a backup may coincide.
	lock, err := os.OpenFile(filepath.Join(c.State, "alert.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return a.fail(Problem, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return a.fail(Problem, err)
	}
	var last alerted
	if err := readJSON(c.State, alertFile, &last); err != nil {
		last = alerted{Version: 1} // Rather say something twice than not at all.
	}
	now := time.Now().UTC()
	last.Checked = now
	found, good, running := warnings(c, maxAge)
	// One of several problems going away is not worth a message.
	news := slices.ContainsFunc(found, func(w string) bool { return !slices.Contains(last.Warnings, w) })
	var state, text string
	switch age := now.Sub(last.Sent); {
	case len(found) > 0 && (news || age >= alertRepeat || age < 0):
		state, text = "warning", "WARNING\n  - "+strings.Join(found, "\n  - ")+"\n"
	case len(found) == 0 && len(last.Warnings) > 0 && running.IsZero():
		// A backup in progress is not good news yet.
		state, text = "ok", "OK again\n  Last good backup: "+when(good.Finished)+"\n"
	}
	last.Failed = false
	if state != "" {
		text = fmt.Sprintf("GoreeCloud Backup on %s, job %s: %s", c.Computer, c.JobID, text)
		if err = c.Alert.send(ctx, state, text); err == nil {
			last.Sent, last.Warnings = now, found
		} else {
			last.Failed = true // Not noted as sent, so the next check tries again.
		}
	}
	if saved := writeJSON(c.State, alertFile, last); saved != nil {
		return a.fail(Problem, errors.New("the alert could not be noted"))
	}
	if err != nil {
		return a.fail(Problem, err)
	}
	if state != "" {
		fmt.Fprintf(a.Out, "Alert sent: %s\n", state)
	}
	return OK
}

func (l Alert) validate() error {
	if !filepath.IsAbs(l.Program) || filepath.Clean(l.Program) != l.Program {
		return errors.New("program must be a full path")
	}
	return nil
}

func (l Alert) send(ctx context.Context, state, text string) error {
	info, err := os.Stat(l.Program)
	if err != nil {
		return errors.New("the alert program was not found")
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(raw.Uid) != os.Geteuid() && raw.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return errors.New("the alert program can be changed by others")
	}
	ctx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, l.Program, state)
	c.Stdin = strings.NewReader(text)
	c.Dir = "/"
	c.WaitDelay = 5 * time.Second
	if err := c.Run(); err != nil {
		return errors.New("the alert program did not send the message")
	}
	return nil
}
