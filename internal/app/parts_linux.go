package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/GoreeCloud/backup/internal/kopia"
)

// Folder is one of several folders to back up. Each has its own backups, history
// and age, so a problem with one never hides behind the others.
type Folder struct {
	Name   string `json:"name"` // Shown in messages and in the repository.
	Source string `json:"source"`
	Pause  *Pause `json:"pause,omitempty"`
}

// Pause says how to stop whatever writes to a folder while it is read.
type Pause struct {
	// Program gets "pause" or "resume" as its only argument. It must exit with 0
	// only when done, and doing either twice must be harmless.
	Program    string `json:"program"`
	MaxSeconds int    `json:"max_seconds"`
}

// part is one folder with everything that belongs to it.
type part struct {
	name, jobID, source, state string
	pause                      *Pause
}

func (p part) label() string {
	if p.name == "" {
		return ""
	}
	return p.name + ": "
}

var folderName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,31}$")

func (c Config) parts() []part {
	if len(c.Folders) == 0 {
		return []part{{jobID: c.JobID, source: c.Source, state: c.State, pause: c.Pause}}
	}
	var out []part
	for _, f := range c.Folders {
		// A name has no underscore, so two jobs cannot end up with the same one.
		out = append(out, part{f.Name, c.JobID + "_" + f.Name, f.Source, filepath.Join(c.State, "folder-"+f.Name), f.Pause})
	}
	return out
}

// part finds a folder by name. With only one, no name is needed.
func (c Config) part(name string) (part, error) {
	all := c.parts()
	if name == "" && len(all) == 1 {
		return all[0], nil
	}
	var names []string
	for _, p := range all {
		if p.name == name && name != "" {
			return p, nil
		}
		names = append(names, p.name)
	}
	if len(c.Folders) == 0 {
		return part{}, errors.New("this settings file has one folder without a name; leave --name out")
	}
	return part{}, errors.New("choose a folder with --name: " + strings.Join(names, ", "))
}

func (c Config) validateParts() error {
	if (c.Source == "") == (len(c.Folders) == 0) {
		return errors.New("either source or folders is needed, not both")
	}
	if len(c.Folders) > 0 && c.Pause != nil {
		return errors.New("with folders, pause belongs to a folder")
	}
	seen := map[string]bool{}
	for _, p := range c.parts() {
		if len(c.Folders) > 0 && !folderName.MatchString(p.name) {
			return errors.New("the name of a folder may only have small letters, digits and hyphens")
		}
		if !filepath.IsAbs(p.source) || filepath.Clean(p.source) != p.source {
			return errors.New(p.label() + "source must be a full path")
		}
		if seen["name "+p.name] || seen["source "+p.source] {
			return errors.New("the same folder is listed twice")
		}
		seen["name "+p.name], seen["source "+p.source] = true, true
		for _, other := range append(c.onDrive(), c.State) {
			if inside(other, p.source) || inside(p.source, other) {
				return errors.New("the source and the backup folders must be separate")
			}
		}
		if p.pause != nil {
			if !filepath.IsAbs(p.pause.Program) || filepath.Clean(p.pause.Program) != p.pause.Program {
				return errors.New("pause: program must be a full path")
			}
			if p.pause.MaxSeconds < 1 || p.pause.MaxSeconds > 24*3600 {
				return errors.New("pause: max_seconds must be between 1 and 86400")
			}
		}
	}
	return nil
}

const (
	// pausedFile exists from before an app is paused until it is known to run
	// again, so that nothing is forgotten after a crash or a restart.
	pausedFile    = "paused.json"
	resumeTimeout = 3 * time.Minute
	resumeTries   = 3
)

type pausedMark struct {
	Version int       `json:"version"`
	Since   time.Time `json:"since"`
}

// pausedSince reports whether something may still be paused.
func pausedSince(of part) (time.Time, bool) {
	var m pausedMark
	err := readJSON(of.state, pausedFile, &m)
	return m.Since, !errors.Is(err, os.ErrNotExist)
}

// pauser is the job.Pauser of one folder.
type pauser struct {
	of   part
	wait time.Duration // Between tries.
}

func (a *App) pauser(of part) pauser {
	wait := a.every
	if wait == 0 {
		wait = 10 * time.Second
	}
	return pauser{of, wait}
}

func (p pauser) Pause(ctx context.Context) error {
	if err := writeJSON(p.of.state, pausedFile, pausedMark{1, time.Now().UTC()}); err != nil {
		return err
	}
	if err := helper(ctx, p.of.pause.Program, "pause", ""); err != nil {
		return fmt.Errorf("the pause program %w", err)
	}
	return nil
}

func (p pauser) Resume() error {
	var err error
	for try := range resumeTries {
		if try > 0 {
			time.Sleep(p.wait)
		}
		ctx, cancel := context.WithTimeout(context.Background(), resumeTimeout)
		err = helper(ctx, p.of.pause.Program, "resume", "")
		cancel()
		if err == nil {
			err = os.Remove(filepath.Join(p.of.state, pausedFile))
			if errors.Is(err, os.ErrNotExist) {
				return nil // Another command was faster.
			}
			return err
		}
	}
	return fmt.Errorf("the pause program %w", err)
}

// resumeLeft starts whatever an earlier backup left paused. Call it only while no
// backup is running. It returns false if something could not be started.
func (a *App) resumeLeft(c Config) bool {
	ok := true
	for _, of := range c.parts() {
		if _, paused := pausedSince(of); !paused {
			continue
		}
		if of.pause == nil || a.pauser(of).Resume() != nil {
			ok = false
			continue
		}
		fmt.Fprintf(a.Out, "%sStarted again an app that a backup had left paused.\n", of.label())
	}
	return ok
}

func (a *App) resume(c Config) int {
	if kopia.Busy(c.State) {
		fmt.Fprintln(a.Out, "A backup is running. It will resume what it paused.")
		return OK
	}
	if !a.resumeLeft(c) {
		return a.fail(Problem, errors.New("an app is still paused and could not be started again"))
	}
	return OK
}
