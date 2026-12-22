package vouch

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/recovery"
)

var _ job.Observer = Observer{}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type pair struct {
	voucher *Voucher
	ask     Observer
	desk    string
	mu      sync.Mutex
	see     func(folder string) (recovery.DestinationObservation, error)
}

var good = recovery.DestinationObservation{ExpectedID: "drive1", ObservedID: "drive1", Mounted: true, External: true, Writable: true}

func setUp(t *testing.T) *pair {
	t.Helper()
	parent := t.TempDir()
	repository := filepath.Join(parent, "repository")
	p := &pair{desk: filepath.Join(parent, ExchangeName)}
	check(t, errors.Join(os.Mkdir(repository, 0o700), os.Mkdir(p.desk, 0o700)))
	public, private, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	p.see = func(string) (recovery.DestinationObservation, error) { return good, nil }
	p.voucher = &Voucher{repository, "drive1", private, func(_ context.Context, folder string) (recovery.DestinationObservation, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.see(folder)
	}}
	p.ask = Observer{Repository: repository, DestinationID: "drive1", Key: public, Wait: 5 * time.Second}
	return p
}

// serve answers in the background, as the other computer would.
func (p *pair) serve(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.voucher.Serve(ctx, 5*time.Millisecond, func(error) {})
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func (p *pair) left(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(p.desk)
	check(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestVouchedDriveIsAccepted(t *testing.T) {
	p := setUp(t)
	p.serve(t)
	for range 3 { // A job asks three times.
		seen, err := p.ask.Observe(context.Background())
		if err != nil || !recovery.DestinationEligible(seen) || seen != good {
			t.Fatalf("%+v %v", seen, err)
		}
	}
	time.Sleep(20 * time.Millisecond)
	if names := p.left(t); len(names) != 0 {
		t.Fatalf("files left behind: %v", names)
	}
}

func TestWhatTheVoucherSeesDecides(t *testing.T) {
	edit := func(change func(*recovery.DestinationObservation)) func(*pair) func(string) (recovery.DestinationObservation, error) {
		return func(*pair) func(string) (recovery.DestinationObservation, error) {
			return func(string) (recovery.DestinationObservation, error) { o := good; change(&o); return o, nil }
		}
	}
	for name, make := range map[string]func(*pair) func(string) (recovery.DestinationObservation, error){
		"another drive": edit(func(o *recovery.DestinationObservation) { o.ObservedID = "" }),
		"internal disk": edit(func(o *recovery.DestinationObservation) { o.External = false }),
		"read-only":     edit(func(o *recovery.DestinationObservation) { o.Writable = false }),
		"not mounted":   edit(func(o *recovery.DestinationObservation) { o.Mounted = false }),
		"cannot be identified": func(*pair) func(string) (recovery.DestinationObservation, error) {
			return func(string) (recovery.DestinationObservation, error) { return good, errors.New("x") }
		},
		"only the exchange folder is on the drive": func(p *pair) func(string) (recovery.DestinationObservation, error) {
			return func(folder string) (recovery.DestinationObservation, error) {
				o := good
				if folder != p.desk {
					o.ObservedID = ""
				}
				return o, nil
			}
		},
		"only the repository is on the drive": func(p *pair) func(string) (recovery.DestinationObservation, error) {
			return func(folder string) (recovery.DestinationObservation, error) {
				o := good
				if folder == p.desk {
					o.ObservedID = ""
				}
				return o, nil
			}
		},
		"only the repository is writable": func(p *pair) func(string) (recovery.DestinationObservation, error) {
			return func(folder string) (recovery.DestinationObservation, error) {
				o := good
				o.Writable = folder != p.desk
				return o, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := setUp(t)
			p.see = make(p)
			p.serve(t)
			seen, err := p.ask.Observe(context.Background())
			if err != nil {
				t.Fatalf("a clear answer should arrive: %v", err)
			}
			if recovery.DestinationEligible(seen) {
				t.Fatalf("eligible: %+v", seen)
			}
		})
	}

	p := setUp(t) // The other computer vouches, but for a different drive.
	p.voucher.destinationID = "drive2"
	p.see = func(string) (recovery.DestinationObservation, error) {
		o := good
		o.ObservedID = "drive2"
		return o, nil
	}
	p.serve(t)
	if seen, err := p.ask.Observe(context.Background()); err != nil || recovery.DestinationEligible(seen) {
		t.Fatalf("another destination: %+v %v", seen, err)
	}
}

// answerAs waits for the next question and replies with a chosen file.
func (p *pair) answerAs(t *testing.T, reply func(number string) []byte) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() { close(stop); <-done })
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
			entries, _ := os.ReadDir(p.desk)
			for _, e := range entries {
				if number, ok := strings.CutSuffix(e.Name(), question); ok {
					b := reply(number)
					for i := range looks(p.ask.Wait) {
						temporary := filepath.Join(p.desk, "forged")
						os.WriteFile(temporary, b, 0o600)
						os.Rename(temporary, filepath.Join(p.desk, lookFolder(number, i), answer))
					}
					return
				}
			}
		}
	}()
}

func sign(t *testing.T, key crypto.Signer, prefix string, s any) []byte {
	document, err := json.Marshal(s)
	if err != nil {
		t.Error(err)
	}
	signature, err := key.Sign(rand.Reader, append([]byte(prefix), document...), crypto.Hash(0))
	if err != nil {
		t.Error(err)
	}
	b, err := json.Marshal(envelope{document, signature})
	if err != nil {
		t.Error(err)
	}
	return b
}

func TestForgedAndReusedAnswersAreRejected(t *testing.T) {
	_, stranger, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	full := func(number string) statement {
		return statement{format, version, number, "drive1", true, true, true}
	}
	old := strings.Repeat("ab", 32)
	for name, reply := range map[string]func(*testing.T, *pair, string) []byte{
		"old answer reused":         func(t *testing.T, p *pair, _ string) []byte { return sign(t, p.voucher.signer, context1, full(old)) },
		"signed by a stranger":      func(t *testing.T, _ *pair, n string) []byte { return sign(t, stranger, context1, full(n)) },
		"signed for something else": func(t *testing.T, p *pair, n string) []byte { return sign(t, p.voucher.signer, "", full(n)) },
		"altered after signing": func(t *testing.T, p *pair, n string) []byte {
			s := full(n)
			s.External = false
			var e envelope
			if err := json.Unmarshal(sign(t, p.voucher.signer, context1, s), &e); err != nil {
				t.Error(err)
			}
			e.Statement = []byte(strings.Replace(string(e.Statement), `"external":false`, `"external":true`, 1))
			b, _ := json.Marshal(e)
			return b
		},
		"future version": func(t *testing.T, p *pair, n string) []byte {
			s := full(n)
			s.Version = 2
			return sign(t, p.voucher.signer, context1, s)
		},
		"unknown field": func(t *testing.T, p *pair, n string) []byte {
			return sign(t, p.voucher.signer, context1, struct {
				statement
				Extra int `json:"extra"`
			}{full(n), 1})
		},
		"empty":     func(*testing.T, *pair, string) []byte { return nil },
		"not JSON":  func(*testing.T, *pair, string) []byte { return []byte("yes") },
		"too large": func(*testing.T, *pair, string) []byte { return make([]byte, maxFile+1) },
	} {
		t.Run(name, func(t *testing.T) {
			p := setUp(t)
			p.answerAs(t, func(number string) []byte { return reply(t, p, number) })
			seen, err := p.ask.Observe(context.Background())
			if err == nil || errors.Is(err, ErrNoAnswer) || seen != (recovery.DestinationObservation{}) {
				t.Fatalf("%+v %v", seen, err)
			}
		})
	}
	p := setUp(t) // The helper above must be able to succeed, or it proves nothing.
	p.answerAs(t, func(number string) []byte { return sign(t, p.voucher.signer, context1, full(number)) })
	if seen, err := p.ask.Observe(context.Background()); err != nil || !recovery.DestinationEligible(seen) {
		t.Fatalf("control: %+v %v", seen, err)
	}
}

func TestSilenceAndMissingFolders(t *testing.T) {
	p := setUp(t)
	p.ask.Wait = 300 * time.Millisecond
	if _, err := p.ask.Observe(context.Background()); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("silence: %v", err)
	}
	if names := p.left(t); len(names) != 0 {
		t.Fatalf("question left behind: %v", names)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := p.ask.Observe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}

	// After a network folder is lost, the empty mount point has neither folder.
	for name, change := range map[string]func(*pair){
		"no exchange folder": func(p *pair) { check(t, os.Remove(p.desk)) },
		"no repository":      func(p *pair) { check(t, os.Remove(p.ask.Repository)) },
		"exchange is a link": func(p *pair) {
			check(t, errors.Join(os.Rename(p.desk, p.desk+"-real"), os.Symlink(p.desk+"-real", p.desk)))
		},
		"no key":  func(p *pair) { p.ask.Key = nil },
		"no wait": func(p *pair) { p.ask.Wait = 0 },
	} {
		p := setUp(t)
		change(p)
		if seen, err := p.ask.Observe(context.Background()); err == nil || errors.Is(err, ErrNoAnswer) {
			t.Errorf("%s: %+v %v", name, seen, err)
		}
	}
}

// TestRememberedFoldersDoNotHideTheAnswer imitates a network folder that keeps
// showing what a folder contained when it was first looked into.
func TestRememberedFoldersDoNotHideTheAnswer(t *testing.T) {
	p := setUp(t)
	remembered := map[string]bool{}
	tries := 0
	p.ask.read = func(root *os.Root, name string) ([]byte, error) {
		tries++
		folder := filepath.Dir(name)
		if remembered[folder] {
			t.Errorf("looked into %q twice", filepath.Base(folder))
			return nil, os.ErrNotExist
		}
		remembered[folder] = true
		return readSmall(root, name)
	}
	time.AfterFunc(700*time.Millisecond, func() { p.voucher.Answer(context.Background()) }) // Misses the first look.
	seen, err := p.ask.Observe(context.Background())
	if err != nil || !recovery.DestinationEligible(seen) || tries < 2 {
		t.Fatalf("after %d looks: %+v %v", tries, seen, err)
	}
}

func TestLookTimes(t *testing.T) {
	for wait, want := range map[time.Duration]int{time.Millisecond: 1, 500 * time.Millisecond: 1, 30 * time.Second: 7, time.Hour: maxLooks} {
		got := looks(wait)
		if len(got) != want || got[len(got)-1] != wait {
			t.Errorf("%v: %v", wait, got)
		}
		for i := 1; i < len(got); i++ {
			if got[i] <= got[i-1] {
				t.Errorf("%v: not increasing: %v", wait, got)
			}
		}
	}
}

func TestBothFoldersMustShareAFileSystem(t *testing.T) {
	folder := t.TempDir()
	if err := sameFileSystem(folder, filepath.Dir(folder)); err != nil {
		t.Fatal(err)
	}
	if err := sameFileSystem("/proc", "/dev"); err == nil {
		t.Fatal("different file systems accepted")
	}
}

func TestVoucherIgnoresWhatIsNotAQuestion(t *testing.T) {
	p := setUp(t)
	outside := filepath.Join(t.TempDir(), "private")
	number := func(c string) string { return strings.Repeat(c, 64) }
	check(t, os.WriteFile(outside, []byte(number("a")), 0o600))
	check(t, os.Symlink(outside, filepath.Join(p.desk, number("a")+question)))
	check(t, syscall.Mkfifo(filepath.Join(p.desk, number("b")+question), 0o600))
	check(t, os.WriteFile(filepath.Join(p.desk, number("c")+question), []byte(number("d")), 0o600))
	check(t, os.WriteFile(filepath.Join(p.desk, number("e")+question), []byte(number("e")[:10]), 0o600))
	check(t, os.WriteFile(filepath.Join(p.desk, "short"+question), []byte("short"), 0o600))
	check(t, os.WriteFile(filepath.Join(p.desk, "notes.txt"), []byte("keep"), 0o600))
	before := p.left(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if n, err := p.voucher.Answer(context.Background()); n != 0 || err != nil {
			t.Errorf("answered %d: %v", n, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("voucher is stuck on a planted file")
	}
	if after := p.left(t); len(after) != len(before) {
		t.Fatalf("changed files: %v, was %v", after, before)
	}

	// An answer planted as a link must be replaced, not written through.
	p = setUp(t)
	check(t, os.WriteFile(filepath.Join(p.desk, number("f")+question), []byte(number("f")), 0o600))
	check(t, os.MkdirAll(filepath.Join(p.desk, lookFolder(number("f"), 0)), 0o700))
	check(t, os.Symlink(outside, filepath.Join(p.desk, lookFolder(number("f"), 0), answer)))
	check(t, os.Symlink(filepath.Dir(outside), filepath.Join(p.desk, lookFolder(number("f"), 1))))
	if n, err := p.voucher.Answer(context.Background()); n != 1 || err != nil {
		t.Fatalf("answered %d: %v", n, err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(outside), answer)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("answer left the exchange folder")
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != number("a") {
		t.Fatal("wrote through a planted link")
	}

	stale := filepath.Join(p.desk, number("f"))
	_, err := p.voucher.Answer(context.Background())
	check(t, err)
	if _, err := os.Lstat(stale); err != nil {
		t.Fatal("recent answer removed before it could be collected")
	}
	check(t, os.Chtimes(stale, time.Now(), time.Now().Add(-2*keepAnswers)))
	_, err = p.voucher.Answer(context.Background())
	check(t, err)
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("uncollected answer kept")
	}
}

func TestOneBadQuestionDoesNotBlockOthers(t *testing.T) {
	p := setUp(t)
	bad, fine := strings.Repeat("0", 64), strings.Repeat("1", 64)
	for _, number := range []string{bad, fine} {
		check(t, os.WriteFile(filepath.Join(p.desk, number+question), []byte(number), 0o600))
	}
	check(t, os.MkdirAll(filepath.Join(p.desk, lookFolder(fine, 0)), 0o700))
	if n, err := p.voucher.Answer(context.Background()); n != 1 || err == nil {
		t.Fatalf("answered %d: %v", n, err)
	}
	if n, err := p.voucher.Answer(context.Background()); n != 0 || err != nil {
		t.Fatalf("bad question kept: %d %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(p.desk, lookFolder(fine, 0), answer)); err != nil {
		t.Fatal(err)
	}
}

func TestVoucherLooksAfterReadingAndLimitsWork(t *testing.T) {
	p := setUp(t)
	for i := range maxPerPass + 5 {
		number := strings.Repeat("0", 60) + string([]byte{'a' + byte(i/16), "0123456789abcdef"[i%16], '0', '0'})
		check(t, os.MkdirAll(filepath.Join(p.desk, lookFolder(number, 0)), 0o700))
		check(t, os.WriteFile(filepath.Join(p.desk, number+question), []byte(number), 0o600))
	}
	checks := 0
	p.see = func(string) (recovery.DestinationObservation, error) { checks++; return good, nil }
	if n, err := p.voucher.Answer(context.Background()); n != maxPerPass || err != nil || checks != 2*maxPerPass {
		t.Fatalf("answered %d after %d checks: %v", n, checks, err)
	}
	if n, err := p.voucher.Answer(context.Background()); n != 5 || err != nil {
		t.Fatalf("second pass answered %d: %v", n, err)
	}
}

func TestNewVoucherNeedsAnEnrolledDriveAndTheRightKey(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	check(t, err)
	e := drive.Enrollment{Version: drive.Version, DestinationID: "drive1", FilesystemUUID: "11111111-2222-3333-4444-555555555555", FilesystemType: "ext4", HardwareID: strings.Repeat("0", 64)}
	look := func(context.Context, string) (recovery.DestinationObservation, error) { return good, nil }
	if _, err := NewVoucher("/x", e, key, look); err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	check(t, err)
	if _, err := NewVoucher("/x", e, other, look); err == nil {
		t.Error("wrong kind of key accepted")
	}
	if _, err := NewVoucher("/x", e, nil, look); err == nil {
		t.Error("missing key accepted")
	}
	if _, err := NewVoucher("x", e, key, look); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := NewVoucher("/x", drive.Enrollment{}, key, look); err == nil {
		t.Error("missing enrollment accepted")
	}
	if _, err := NewVoucher("/x", e, key, nil); err == nil {
		t.Error("missing drive check accepted")
	}
}
