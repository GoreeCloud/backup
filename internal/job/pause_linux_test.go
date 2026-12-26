package job

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeApp writes to the source whenever it is not paused, as a real one would.
type fakeApp struct {
	t         *testing.T
	file      string
	paused    bool
	log       []string
	writes    int
	pauseErr  error
	resumeErr error
}

func (a *fakeApp) Pause(ctx context.Context) error {
	a.log = append(a.log, "pause")
	if a.pauseErr != nil {
		return a.pauseErr
	}
	a.paused = true
	return ctx.Err()
}

func (a *fakeApp) Resume() error {
	a.log = append(a.log, "resume")
	if a.resumeErr != nil {
		return a.resumeErr
	}
	a.paused = false
	return nil
}

func (a *fakeApp) work() {
	if !a.paused {
		a.writes++
		check(a.t, os.WriteFile(a.file, []byte(strings.Repeat("x", a.writes)), 0o600))
	}
}

func setUpApp(t *testing.T) (*fixture, *fakeApp) {
	t.Helper()
	f := setUp(t)
	app := &fakeApp{t: t, file: filepath.Join(f.source, "live")}
	app.work()
	f.Pauser, f.MaxPause = app, time.Minute
	f.engine.onBackUp = func(int, string) (bool, error) {
		app.log = append(app.log, "copy")
		app.work()
		return false, nil
	}
	f.engine.onVerify = func() error {
		app.log = append(app.log, "verify")
		app.work()
		return nil
	}
	return f, app
}

func (a *fakeApp) did(want string) {
	a.t.Helper()
	if got := strings.Join(a.log, " "); got != want {
		a.t.Fatalf("did %q, want %q", got, want)
	}
	if a.paused {
		a.t.Fatal("left paused")
	}
}

func TestPausedOnlyWhileRead(t *testing.T) {
	f, app := setUpApp(t)
	result := f.expect(t, context.Background(), Succeeded, "")
	app.did("pause copy resume copy verify") // The files, then their record.
	if app.writes < 3 || result.StillPaused || len(result.Unfinished) != 0 {
		t.Fatalf("%d writes, %+v", app.writes, result)
	}
	f.Pauser = nil
	f.expect(t, context.Background(), Failed, SourceChanged) // What the pause prevents.
}

func TestAlwaysResumed(t *testing.T) {
	broken := errors.New("broken")
	for name, x := range map[string]struct {
		change func(f *fixture, app *fakeApp) context.Context
		state  State
		reason Reason
		did    string
	}{
		"engine fails": {func(f *fixture, app *fakeApp) context.Context {
			f.engine.onBackUp = func(int, string) (bool, error) { return false, broken }
			return context.Background()
		}, Failed, EngineFailed, "pause resume"},
		"source unreadable": {func(f *fixture, _ *fakeApp) context.Context {
			f.source += "-missing"
			return context.Background()
		}, Refused, SourceUnreadable, "pause resume"},
		"cannot pause": {func(_ *fixture, app *fakeApp) context.Context {
			app.pauseErr = broken
			return context.Background()
		}, Refused, NotPaused, "pause resume"}, // It may be half paused.
		"stopped": {func(f *fixture, app *fakeApp) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			f.engine.onBackUp = func(int, string) (bool, error) { cancel(); return false, nil }
			return ctx
		}, Canceled, Stopped, "pause resume"},
		"too long": {func(f *fixture, _ *fakeApp) context.Context {
			f.MaxPause = 20 * time.Millisecond
			f.engine.onBackUp = func(int, string) (bool, error) { time.Sleep(40 * time.Millisecond); return false, nil }
			return context.Background()
		}, Failed, PauseTooLong, "pause resume"},
		"something else writes": {func(f *fixture, app *fakeApp) context.Context {
			f.spec.Attempts = 2
			f.engine.onBackUp = func(n int, _ string) (bool, error) {
				return false, os.WriteFile(filepath.Join(f.source, "other"), []byte(strings.Repeat("y", n)), 0o600)
			}
			return context.Background()
		}, Failed, SourceChanged, "pause resume pause resume"},
	} {
		t.Run(name, func(t *testing.T) {
			f, app := setUpApp(t)
			ctx := x.change(f, app)
			f.expect(t, ctx, x.state, x.reason)
			app.did(x.did)
		})
	}
}

func TestGoodBackupWithAnAppThatStaysDown(t *testing.T) {
	f, app := setUpApp(t)
	app.resumeErr = errors.New("broken")
	result, err := f.Run(context.Background(), f.spec, f.source)
	if err != nil || result.State != Succeeded || !result.StillPaused {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestWarmUp(t *testing.T) {
	f, app := setUpApp(t)
	f.WarmUp = true
	result := f.expect(t, context.Background(), Succeeded, "")
	app.did("copy pause copy resume copy verify")
	if !slices.Equal(result.Unfinished, []string{"snap1"}) || result.RecordSnapshot != "snap3" {
		t.Fatalf("%+v", result)
	}

	// Files that come and go in an app that is running are no reason to stop.
	f, app = setUpApp(t)
	f.WarmUp = true
	real := f.engine.onBackUp
	f.engine.onBackUp = func(n int, folder string) (bool, error) {
		if n == 1 {
			app.log = append(app.log, "copy")
			return true, errors.New("a file disappeared")
		}
		return real(n, folder)
	}
	f.expect(t, context.Background(), Succeeded, "")
	app.did("copy pause copy resume copy verify")

	// Neither are files that change while they are read.
	f, app = setUpApp(t)
	f.WarmUp = true
	busy := filepath.Join(f.source, "busy")
	check(t, os.WriteFile(busy, make([]byte, 20<<20), 0o600))
	growing, err := os.OpenFile(busy, os.O_WRONLY|os.O_APPEND, 0)
	check(t, err)
	defer growing.Close()
	started, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		growing.Write([]byte("x"))
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				growing.Write([]byte("x"))
			}
		}
	}()
	<-started
	real = f.engine.onBackUp
	f.engine.onBackUp = func(n int, folder string) (bool, error) {
		if n == 1 {
			close(stop)
			<-stopped
		}
		return real(n, folder)
	}
	f.expect(t, context.Background(), Succeeded, "")
	app.did("copy pause copy resume copy verify")

	// Once is enough, even if the job has to try again.
	f, app = setUpApp(t)
	f.WarmUp, f.spec.Attempts = true, 2
	real = f.engine.onBackUp
	f.engine.onBackUp = func(n int, folder string) (bool, error) {
		if n == 2 {
			check(t, os.WriteFile(filepath.Join(f.source, "other"), []byte("changed by something else"), 0o600))
		}
		return real(n, folder)
	}
	f.expect(t, context.Background(), Succeeded, "")
	app.did("copy pause copy resume pause copy resume copy verify")

	// The rules about losses come before anything is written.
	f, app = setUpApp(t)
	f.WarmUp = true
	check(t, syscall.Mkfifo(filepath.Join(f.source, "pipe"), 0o600))
	f.expect(t, context.Background(), Refused, LossNotAccepted)
	app.did("")
	if f.engine.backUps != 0 {
		t.Fatal("written although refused")
	}
}

// quietly changes a file so that its size and modification time stay the same.
func quietly(t *testing.T, path, text string) {
	t.Helper()
	info, err := os.Stat(path)
	check(t, err)
	check(t, os.WriteFile(path, []byte(text), 0o600))
	check(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
}

func TestChangesAroundThePauseAreNotMissed(t *testing.T) {
	f, app := setUpApp(t)
	other := filepath.Join(f.source, "other") // Holds "synthetic two".
	time.Sleep(2200 * time.Millisecond)       // Old enough not to be read twice.
	f.Pauser = pauseHook{app, func() { quietly(t, other, "SYNTHETIC TWO") }}
	result := f.expect(t, context.Background(), Succeeded, "")
	target := filepath.Join(t.TempDir(), "back")
	_, err := f.Recover(t.Context(), "repo1", result.RecordSnapshot, target)
	check(t, err) // Fails if the record describes the file as it was before.
	b, err := os.ReadFile(filepath.Join(target, "other"))
	check(t, err)
	if string(b) != "SYNTHETIC TWO" {
		t.Fatalf("restored %q", b)
	}

	// Something writes although the app is paused.
	time.Sleep(2200 * time.Millisecond)
	f.Pauser = app
	f.engine.onBackUp = func(n int, _ string) (bool, error) {
		quietly(t, other, "synthetic TWO")
		return false, nil
	}
	f.expect(t, context.Background(), Failed, SourceChanged)
}

type pauseHook struct {
	*fakeApp
	before func()
}

func (p pauseHook) Pause(ctx context.Context) error {
	p.before()
	return p.fakeApp.Pause(ctx)
}

func TestAllIsReadAgainWithoutAPause(t *testing.T) {
	f, _ := setUpApp(t)
	if _, seen, failure := f.captureSource(t.Context(), f.source, nil); failure != nil || seen == nil {
		t.Fatalf("%v %v", seen, failure)
	}
	f.Pauser = nil
	if _, seen, failure := f.captureSource(t.Context(), f.source, nil); failure != nil || seen != nil {
		t.Fatalf("a source in use would not be read again: %v", failure)
	}
}

func TestLighterCheck(t *testing.T) {
	f := setUp(t)
	first := f.expect(t, context.Background(), Succeeded, "")
	if !first.FullCheck || first.LastFullCheck.IsZero() || first.TreeSnapshot != "snap1" || first.RecordSnapshot != "snap2" || f.engine.checkedNew != nil {
		t.Fatalf("%+v", first)
	}
	f.Checked = &Checked{first.TreeSnapshot, first.LastFullCheck}
	second := f.expect(t, context.Background(), Succeeded, "")
	if second.FullCheck || !second.LastFullCheck.Equal(first.LastFullCheck) || !slices.Equal(f.engine.checkedNew, []string{"snap1", "snap3", "snap4"}) {
		t.Fatalf("%+v %v", second, f.engine.checkedNew)
	}
	f.engine.allAnyway = true
	third := f.expect(t, context.Background(), Succeeded, "")
	if !third.FullCheck || !third.LastFullCheck.After(first.LastFullCheck) {
		t.Fatalf("%+v", third)
	}
	f.engine.onVerify = func() error { return errors.New("damaged") }
	bad := f.expect(t, context.Background(), Failed, VerificationFailed)
	if bad.FullCheck || !bad.LastFullCheck.IsZero() || bad.TreeSnapshot != "" {
		t.Fatalf("a failed check left a trace: %+v", bad)
	}
}
