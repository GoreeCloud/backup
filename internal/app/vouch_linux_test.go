package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/fidelity"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/retention"
	"github.com/GoreeCloud/backup/internal/vouch"
)

// said is output that may be read while the command still runs.
type said struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (s *said) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(b)
}

func (s *said) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// holder is the made-up computer that holds the drive.
type holder struct {
	t        *testing.T
	c        vouchConfig
	file     string
	out, err said
	mu       sync.Mutex
	external bool
}

func (h *holder) app() *App {
	return &App{Out: &h.out, Err: &h.err, every: 20 * time.Millisecond, observer: func(folder string, e drive.Enrollment) job.Observer {
		return observer{folder, e, func(_ string, o *recovery.DestinationObservation) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			o.External = h.external
			return nil
		}}
	}}
}

func (h *holder) see(external bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.external = external
}

func (h *holder) save() {
	h.t.Helper()
	text, err := json.Marshal(h.c)
	check(h.t, err)
	check(h.t, os.WriteFile(h.file, text, 0o600))
}

// start runs the vouch command until the returned function is called.
func (h *holder) start() (stop func()) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() { code <- h.app().Run(ctx, []string{"vouch", "--config", h.file}) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if got := <-code; got != OK {
			h.t.Errorf("vouch: exit %d: %s", got, h.err.String())
		}
	})
	h.t.Cleanup(stop)
	return stop
}

// newHolder makes a key and returns it with its public part.
func newHolder(t *testing.T, repository string) (*holder, []byte) {
	t.Helper()
	root := t.TempDir()
	h := &holder{t: t, file: filepath.Join(root, "vouch.json"), external: true}
	h.c = vouchConfig{Version: 1, Repository: repository, KeyFile: filepath.Join(root, "key"),
		Drive: drive.Enrollment{Version: 1, DestinationID: "drive1", FilesystemUUID: "11111111-2222-3333-4444-555555555555", FilesystemType: "ext4", HardwareID: strings.Repeat("0", 64)}}
	h.save()
	if code := h.app().Run(t.Context(), []string{"make-key", "--key-file", h.c.KeyFile}); code != OK {
		t.Fatalf("make-key: exit %d: %s", code, h.err.String())
	}
	key, err := base64.StdEncoding.DecodeString(strings.Fields(h.out.String())[2])
	check(t, err)
	return h, key
}

func remote(b *bench, key []byte) {
	b.c.Cache = ""
	b.c.Drive, b.c.Remote = drive.Enrollment{}, &Remote{DestinationID: "drive1", Key: key, WaitSeconds: 5}
	b.save()
}

func TestDriveOnAnotherComputer(t *testing.T) {
	b := needsKopia(t)
	h, key := newHolder(t, b.c.Repository)
	remote(b, key)
	desk := filepath.Join(filepath.Dir(b.c.Repository), vouch.ExchangeName)
	nothing := func() {
		t.Helper()
		if _, err := os.Lstat(b.c.Repository); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("something was written without confirmation")
		}
	}
	b.expect(Declined, "not on the enrolled drive", "create") // No exchange folder.
	nothing()
	check(t, os.Mkdir(desk, 0o700))
	b.expect(Declined, "no computer vouched", "create") // Nobody answers.
	nothing()
	if left, err := os.ReadDir(filepath.Dir(b.c.Repository)); err != nil || len(left) != 1 {
		t.Fatalf("left on the drive: %v %v", left, err)
	}
	stop := h.start()
	h.see(false)
	b.expect(Declined, "not on the enrolled drive", "create") // It says no.
	nothing()
	h.see(true)
	b.expect(OK, "Repository created", "create")
	b.expect(OK, "Backup complete: 2 files", "run")
	b.expect(OK, "Backup complete: 2 files", "run")
	b.expect(OK, "Backup complete: 2 files", "run")
	b.expect(OK, "OK", "status")

	h.see(false)
	b.expect(Declined, "was not confirmed", "run")
	b.expect(Problem, "was not confirmed", "status")
	h.see(true)
	_, other := newHolder(t, b.c.Repository)
	b.c.Remote.Key = other
	b.save()
	b.expect(Declined, "was not confirmed", "run")
	if text, err := os.ReadFile(filepath.Join(b.c.State, causeFile)); err != nil || !strings.Contains(string(text), "not signed by the enrolled computer") {
		t.Fatalf("no detail for the owner: %q %v", text, err)
	}
	b.c.Remote.Key = key
	b.c.Retention = &retention.Policy{Latest: 2}
	b.save()
	stop()

	// Nothing may be written or removed now, but a restore must work.
	b.expect(Declined, "was not confirmed", "run")
	b.expect(OK, "Would remove 1:", "prune")
	fields := strings.Fields(b.out.String())
	b.expect(Declined, "no computer vouched", "prune", "--confirm", fields[len(fields)-1])
	b.expect(OK, "2 files", "list")
	target := filepath.Join(t.TempDir(), "restored")
	b.expect(OK, "Restored and checked: 2 files", "recover", "--target", target)
	same(t, b.c.Source, target)

	h.start()
	b.expect(OK, "Kept 2", "prune", "--confirm", fields[len(fields)-1])
	b.expect(OK, "", "run")
	b.expect(OK, "OK", "status")
	if left, err := os.ReadDir(desk); err != nil || len(left) != 0 {
		t.Fatalf("left in the exchange folder: %v %v", left, err)
	}
	if said := h.out.String() + h.err.String(); strings.Contains(said, "cannot answer") {
		t.Fatalf("complained without a reason: %s", said)
	}
}

func TestVouchSaysOnlyWhatChanges(t *testing.T) {
	root := t.TempDir()
	check(t, os.Mkdir(filepath.Join(root, "repository"), 0o700))
	h, _ := newHolder(t, filepath.Join(root, "repository"))
	stop := h.start()
	wait := func(text string) {
		t.Helper()
		for range 500 {
			if strings.Contains(h.err.String(), text) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("never said %q: %q", text, h.err.String())
	}
	wait("cannot answer now")
	time.Sleep(200 * time.Millisecond) // Several more passes.
	check(t, os.Mkdir(filepath.Join(root, vouch.ExchangeName), 0o700))
	wait("answering again")
	stop()
	if n := strings.Count(h.err.String(), "\n"); n != 2 {
		t.Fatalf("%d messages: %q", n, h.err.String())
	}
	if said := h.out.String() + h.err.String(); strings.Contains(said, root) || strings.Contains(said, "PRIVATE") {
		t.Fatalf("said too much: %q", said)
	}
}

func TestKeys(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0)) // Privacy must not depend on it.
	h, _ := newHolder(t, "/x")
	key, err := os.ReadFile(h.c.KeyFile)
	check(t, err)
	if info, err := os.Stat(h.c.KeyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("the key is not private")
	}
	run := func(code int, says string, arguments ...string) {
		t.Helper()
		before := h.err.String()
		got := h.app().Run(t.Context(), arguments)
		if new := h.err.String()[len(before):]; got != code || !strings.Contains(new, says) || strings.Contains(new, "private-text") {
			t.Fatalf("%v: exit %d, said %q", arguments, got, new)
		}
	}
	run(Declined, "already exists", "make-key", "--key-file", h.c.KeyFile)
	if now, err := os.ReadFile(h.c.KeyFile); err != nil || !bytes.Equal(now, key) {
		t.Fatal("the key was replaced")
	}
	run(Usage, "full path", "make-key", "--key-file", "key")
	run(Problem, "cannot be written", "make-key", "--key-file", filepath.Join(t.TempDir(), "missing/key"))

	for name, edit := range map[string]func(c *vouchConfig){
		"version":       func(c *vouchConfig) { c.Version = 2 },
		"relative path": func(c *vouchConfig) { c.Repository = "x" },
		"no drive":      func(c *vouchConfig) { c.Drive = drive.Enrollment{} },
		"no key":        func(c *vouchConfig) { c.KeyFile += "-missing" },
	} {
		good := h.c
		edit(&h.c)
		h.save()
		t.Log(name)
		run(Usage, "gc-backup:", "vouch", "--config", h.file)
		h.c = good
	}
	full := h.c.KeyFile
	h.c.KeyFile = "key"
	h.save()
	run(Usage, "key_file must be a full path", "vouch", "--config", h.file)
	h.c.KeyFile = full
	h.save()
	check(t, os.Chmod(h.c.KeyFile, 0o640))
	run(Usage, "not private", "vouch", "--config", h.file)
	check(t, os.WriteFile(h.c.KeyFile, []byte("private-text"), 0o600))
	check(t, os.Chmod(h.c.KeyFile, 0o600))
	run(Usage, "not made by make-key", "vouch", "--config", h.file)
	check(t, os.WriteFile(h.c.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("private-text")}), 0o600))
	run(Usage, "not made by make-key", "vouch", "--config", h.file)
}

func TestRemoteSettings(t *testing.T) {
	b := newBench(t)
	remote(b, make([]byte, 32))
	b.expect(Declined, "use create first", "run") // These settings are fine.
	good := b.c
	for name, edit := range map[string]func(*Config){
		"both":                 func(c *Config) { c.Drive = newBench(t).c.Drive },
		"no name":              func(c *Config) { c.Remote.DestinationID = "" },
		"no key":               func(c *Config) { c.Remote.Key = nil },
		"short key":            func(c *Config) { c.Remote.Key = make([]byte, 31) },
		"no wait":              func(c *Config) { c.Remote.WaitSeconds = 0 },
		"endless wait":         func(c *Config) { c.Remote.WaitSeconds = 601 },
		"cache on the drive":   func(c *Config) { c.Cache = filepath.Join(filepath.Dir(c.Repository), "cache") },
		"source in repository": func(c *Config) { c.Source = c.Repository + "/x" },
		"unclean path":         func(c *Config) { c.Repository += "/." },
		"accepts collision":    func(c *Config) { c.Accept = []fidelity.HazardKind{fidelity.NameEncoding} },
	} {
		b.c = good
		r := *good.Remote
		b.c.Remote = &r
		edit(&b.c)
		b.save()
		if code := b.runContext(t.Context(), "run"); code != Usage {
			t.Errorf("%s: exit %d %s", name, code, b.err.String())
		}
	}
}
