// Package vouch lets the computer that holds a backup drive confirm it to
// another computer that only reaches the drive through a network folder.
//
// The other computer writes a random one-time number into the exchange folder
// beside its repository. The computer with the drive reads that number from the
// drive itself, checks the hardware, and leaves a signed answer that contains it.
// One answer therefore proves three things at once: both computers see the same
// folder, it is on the enrolled drive, and the check is new. No clock and no
// network service is needed, and an old, copied or altered answer is useless.
//
// Network folders often remember what a folder contained, for minutes, so an
// answer can exist without being visible. Each question therefore comes with
// several empty folders. The answer goes into all of them, and the computer that
// asks looks into each one only once, when nothing about it is remembered yet.
//
// The signing key belongs to the computer with the drive. This package never
// creates, stores or looks up keys.
package vouch

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/strictjson"
)

// ExchangeName is the folder beside the repository where questions and answers
// are placed. The owner creates it once. It is never created automatically,
// because a missing one is an early sign that the drive is not there.
const ExchangeName = "gc-vouch"

const (
	version     = 1
	format      = "goreecloud-drive-statement"
	context1    = "goreecloud-drive-statement-v1\n" // Keeps signatures from meaning anything elsewhere.
	question    = ".question"
	answer      = "answer"
	maxFile     = 4096
	maxPerPass  = 32
	keepAnswers = time.Hour
	maxLooks    = 10
	firstLook   = 500 * time.Millisecond // Each later look waits twice as long.
)

var (
	oneTime = regexp.MustCompile("^[0-9a-f]{64}$")
	opaque  = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
)

var (
	// ErrNoAnswer means nothing vouched for the drive in time.
	ErrNoAnswer = errors.New("no computer vouched for the backup drive")
	// ErrWrongKey means that another key signed the answer.
	ErrWrongKey = errors.New("the answer is not signed by the enrolled computer")
)

type statement struct {
	Format        string `json:"format"`
	Version       int    `json:"version"`
	Number        string `json:"number"`
	DestinationID string `json:"destination_id"`
	Matched       bool   `json:"matched"` // The enrolled drive holds this folder.
	External      bool   `json:"external"`
	Writable      bool   `json:"writable"`
}

type envelope struct {
	Statement []byte `json:"statement"`
	Signature []byte `json:"signature"`
}

func exchange(repository string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(repository)), ExchangeName)
}

// Voucher answers questions on the computer that holds the drive.
//
// The computer that asks is not trusted: it can only choose the one-time number,
// and the answer always states what this computer saw.
type Voucher struct {
	repository    string
	destinationID string
	signer        crypto.Signer
	observe       func(ctx context.Context, folder string) (recovery.DestinationObservation, error)
}

// NewVoucher prepares to answer for one repository on an enrolled drive. observe
// looks at the hardware below a folder; see drive.Observer.
func NewVoucher(repository string, enrollment drive.Enrollment, signer crypto.Signer, observe func(ctx context.Context, folder string) (recovery.DestinationObservation, error)) (*Voucher, error) {
	if err := enrollment.Validate(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(repository) {
		return nil, errors.New("repository must be an absolute path")
	}
	if signer == nil || observe == nil {
		return nil, errors.New("signing key and drive check required")
	}
	if key, ok := signer.Public().(ed25519.PublicKey); !ok || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("an Ed25519 signing key is required")
	}
	return &Voucher{repository, enrollment.DestinationID, signer, observe}, nil
}

// Serve answers questions until ctx ends. The outcome of every pass is reported,
// and a failed one is tried again, so an unplugged drive does not stop it.
func (v *Voucher) Serve(ctx context.Context, every time.Duration, report func(error)) error {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if _, err := v.Answer(ctx); ctx.Err() == nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// Answer makes one pass over the waiting questions and returns how many it
// answered. Files with any other name are left alone.
func (v *Voucher) Answer(ctx context.Context) (int, error) {
	folder := exchange(v.repository)
	root, err := openFolder(folder)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	names, err := list(root)
	if err != nil {
		return 0, err
	}
	answered := 0
	var failed error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return answered, err
		}
		if oneTime.MatchString(name) {
			// The other computer may be unable to remove what it cannot see.
			if info, err := root.Lstat(name); err == nil && time.Since(info.ModTime()).Abs() > keepAnswers {
				root.RemoveAll(name)
			}
			continue
		}
		number, ok := strings.CutSuffix(name, question)
		if !ok || !oneTime.MatchString(number) || answered == maxPerPass {
			continue
		}
		b, err := readSmall(root, name)
		if err != nil || string(b) != number {
			continue // Incomplete or not a question.
		}
		// Look at the hardware only after reading the number, so that the
		// answer cannot describe an earlier moment.
		err = v.reply(ctx, root, folder, number)
		if ctx.Err() != nil {
			return answered, ctx.Err()
		}
		// Drop the question either way, so that one bad question cannot keep
		// others from being answered.
		if err = errors.Join(err, root.Remove(name)); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		answered++
	}
	return answered, failed
}

func (v *Voucher) reply(ctx context.Context, root *os.Root, folder, number string) error {
	s := statement{Format: format, Version: version, Number: number, DestinationID: v.destinationID}
	// Both folders must be on the drive: the question proves the exchange
	// folder, but backups go to the repository.
	data, dataErr := v.observe(ctx, v.repository)
	desk, deskErr := v.observe(ctx, folder)
	if err := ctx.Err(); err != nil {
		return err
	}
	if dataErr == nil && deskErr == nil && same(root, folder) {
		s.Matched = data.ObservedID == v.destinationID && desk.ObservedID == v.destinationID && data.Mounted && desk.Mounted
		s.External = data.External && desk.External
		s.Writable = data.Writable && desk.Writable
	}
	document, err := json.Marshal(s)
	if err != nil {
		return err
	}
	signature, err := v.signer.Sign(rand.Reader, append([]byte(context1), document...), crypto.Hash(0))
	if err != nil {
		return errors.New("signing failed")
	}
	b, err := json.Marshal(envelope{document, signature})
	if err != nil {
		return err
	}
	placed := false
	for i := range maxLooks {
		look := lookFolder(number, i)
		if info, err := root.Lstat(look); err != nil || !info.IsDir() {
			continue // The other computer planned fewer looks.
		}
		if err := place(root, look+"/"+answer, b); err != nil {
			return err
		}
		placed = true
	}
	if !placed {
		return errors.New("question has no folder for the answer")
	}
	return nil
}

func lookFolder(number string, i int) string { return number + "/" + strconv.Itoa(i) }

// Observer is the destination check for a computer that reaches the drive
// through a network folder. It works as the Destination of a job.Runner.
type Observer struct {
	Repository    string // The repository as this computer sees it.
	DestinationID string
	Key           ed25519.PublicKey // Of the computer with the drive, enrolled by the owner.
	Wait          time.Duration     // How long to wait for an answer.

	read func(root *os.Root, name string) ([]byte, error) // Replaced in tests.
}

// looks returns when to look, measured from the question. The last look is at
// the end of the wait.
func looks(wait time.Duration) []time.Duration {
	var times []time.Duration
	for at := firstLook; at < wait && len(times) < maxLooks-1; at *= 2 {
		times = append(times, at)
	}
	return append(times, wait)
}

// Observe asks a new question every time and accepts only its own answer.
func (o Observer) Observe(ctx context.Context) (recovery.DestinationObservation, error) {
	var none recovery.DestinationObservation
	if !filepath.IsAbs(o.Repository) || !opaque.MatchString(o.DestinationID) || len(o.Key) != ed25519.PublicKeySize || o.Wait <= 0 {
		return none, errors.New("incomplete remote drive settings")
	}
	folder := exchange(o.Repository)
	if err := sameFileSystem(o.Repository, folder); err != nil {
		return none, err
	}
	root, err := openFolder(folder)
	if err != nil {
		return none, err
	}
	defer root.Close()
	b := make([]byte, 32)
	rand.Read(b) // Documented never to fail.
	number := hex.EncodeToString(b)
	defer root.RemoveAll(number) // The other computer removes what remains.
	defer root.Remove(number + question)
	plan := looks(o.Wait)
	err = root.Mkdir(number, 0o700)
	for i := range plan {
		if err == nil {
			err = root.Mkdir(lookFolder(number, i), 0o700)
		}
	}
	if err == nil {
		err = place(root, number+question, []byte(number)) // Last, when all is ready.
	}
	if err != nil {
		return none, fmt.Errorf("question not placed: %w", err)
	}
	read := o.read
	if read == nil {
		read = readSmall
	}
	asked := time.Now()
	for i, at := range plan {
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case <-time.After(time.Until(asked.Add(at))):
		}
		b, err := read(root, lookFolder(number, i)+"/"+answer)
		if err == nil {
			return o.accept(b, number)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return none, err
		}
	}
	return none, ErrNoAnswer
}

func (o Observer) accept(b []byte, number string) (recovery.DestinationObservation, error) {
	var none recovery.DestinationObservation
	var e envelope
	if err := strictjson.Unmarshal(b, &e); err != nil {
		return none, errors.New("unreadable answer")
	}
	if !ed25519.Verify(o.Key, append([]byte(context1), e.Statement...), e.Signature) {
		return none, ErrWrongKey
	}
	var s statement
	if err := strictjson.Unmarshal(e.Statement, &s); err != nil || s.Format != format || s.Version != version {
		return none, errors.New("unsupported answer")
	}
	if s.Number != number {
		return none, errors.New("answer belongs to another question")
	}
	out := recovery.DestinationObservation{ExpectedID: o.DestinationID, Mounted: s.Matched, External: s.External, Writable: s.Writable}
	if s.Matched {
		out.ObservedID = s.DestinationID // A job rejects any other drive.
	}
	return out, nil
}

// openFolder opens an existing folder that is not a link.
func openFolder(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("exchange folder is not a folder")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("exchange folder changed while it was opened")
	}
	return root, nil
}

func same(root *os.Root, path string) bool {
	a, errA := root.Stat(".")
	b, errB := os.Lstat(path)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// sameFileSystem makes sure that the folder being vouched for and the folder
// being written to cannot be on different mounts.
func sameFileSystem(repository, folder string) error {
	var device [2]uint64
	for i, path := range []string{repository, folder} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		raw, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() {
			return errors.New("repository and exchange must be folders")
		}
		device[i] = uint64(raw.Dev)
	}
	if device[0] != device[1] {
		return errors.New("repository and exchange are on different file systems")
	}
	return nil
}

func list(root *os.Root) ([]string, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// readSmall reads a small regular file. It never follows a link or waits on a
// pipe that the other computer may have left there.
func readSmall(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFile {
		return nil, errors.New("unexpected file in the exchange folder")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("exchange file changed while it was opened")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(b) > maxFile {
		err = errors.New("exchange file too large")
	}
	return b, err
}

// place makes a file appear complete or not at all.
func place(root *os.Root, name string, b []byte) error {
	r := make([]byte, 8)
	rand.Read(r)
	temporary := name + "." + hex.EncodeToString(r) + ".part"
	f, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(temporary, name)
	}
	if err != nil {
		root.Remove(temporary)
	}
	return err
}
