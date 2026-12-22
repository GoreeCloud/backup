package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/GoreeCloud/backup/internal/drive"
	"github.com/GoreeCloud/backup/internal/recovery"
	"github.com/GoreeCloud/backup/internal/vouch"
)

// Remote is the drive section of a computer that reaches its drive through a
// network folder. Another computer holds the drive and runs the vouch command.
type Remote struct {
	DestinationID string `json:"destination_id"` // The name given to the drive there.
	Key           []byte `json:"key"`            // Public. Printed by make-key.
	WaitSeconds   int    `json:"wait_seconds"`   // For one answer. A backup needs four.
}

func (r Remote) validate(c Config) error {
	switch {
	case len(r.Key) != ed25519.PublicKeySize:
		return errors.New("key is not a public key made by make-key")
	case r.WaitSeconds < 5 || r.WaitSeconds > 600:
		return errors.New("wait_seconds must be between 5 and 600")
	case c.Cache != "":
		// Through a network, a cache on the drive makes every step slower.
		return errors.New("leave cache out; it is kept in memory")
	}
	return nil
}

func (r Remote) observer(repository string) vouch.Observer {
	return vouch.Observer{Repository: repository, DestinationID: r.DestinationID, Key: r.Key, Wait: time.Duration(r.WaitSeconds) * time.Second}
}

// vouchConfig is the settings file of the computer that holds the drive.
type vouchConfig struct {
	Version    int              `json:"version"`
	Repository string           `json:"repository"` // As this computer sees it.
	KeyFile    string           `json:"key_file"`
	Drive      drive.Enrollment `json:"drive"`
}

func loadVouchConfig(path string) (vouchConfig, error) {
	var c vouchConfig
	if err := readSettings(path, &c); err != nil {
		return c, err
	}
	if c.Version != 1 {
		return c, errors.New("unsupported settings version")
	}
	for name, path := range map[string]string{"repository": c.Repository, "key_file": c.KeyFile} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return c, fmt.Errorf("%s must be a full path", name)
		}
	}
	return c, nil // NewVoucher checks the drive.
}

// vouchEvery is how often to look for questions.
const vouchEvery = 2 * time.Second

// vouch confirms the drive to another computer until it is stopped.
func (a *App) vouch(ctx context.Context, path string) int {
	c, err := loadVouchConfig(path)
	if err != nil {
		return a.fail(Usage, err)
	}
	key, err := readKey(c.KeyFile)
	if err != nil {
		return a.fail(Usage, err)
	}
	v, err := vouch.NewVoucher(c.Repository, c.Drive, key, func(ctx context.Context, folder string) (recovery.DestinationObservation, error) {
		return a.observer(folder, c.Drive).Observe(ctx)
	})
	if err != nil {
		return a.fail(Usage, err)
	}
	fmt.Fprintf(a.Out, "Confirming drive %s. Public key: %s\n", c.Drive.DestinationID, public(key))
	every := a.every
	if every == 0 {
		every = vouchEvery
	}
	// Say something only when it changes: this runs for months, and an unplugged
	// drive fails every pass.
	failing := false
	v.Serve(ctx, every, func(err error) {
		switch {
		case err != nil && !failing:
			fmt.Fprintf(a.Err, "gc-backup: cannot answer now. Is the drive connected, and is there a %s folder beside the repository?\n", vouch.ExchangeName)
		case err == nil && failing:
			fmt.Fprintln(a.Err, "gc-backup: answering again.")
		}
		failing = err != nil
	})
	return OK // Stopping it is the normal end.
}

// makeKey makes a signing key for this computer. The file is never replaced,
// because the other computer would stop accepting the drive.
func (a *App) makeKey(path string) int {
	if !filepath.IsAbs(path) {
		return a.fail(Usage, errors.New("--key-file must be a full path"))
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return a.fail(Problem, err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return a.fail(Problem, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return a.fail(Declined, errors.New("the key file already exists; nothing was changed"))
	}
	if err != nil {
		return a.fail(Problem, errors.New("the key file cannot be written"))
	}
	err = pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(path)
		return a.fail(Problem, errors.New("the key file cannot be written"))
	}
	fmt.Fprintf(a.Out, "Public key: %s\n", public(key))
	fmt.Fprintln(a.Out, "Put it in the settings of the other computer. The key file itself must never leave this one.")
	return OK
}

func public(key ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
}

// readKey never repeats anything from the file in an error.
func readKey(path string) (ed25519.PrivateKey, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("the key file cannot be opened")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, errors.New("the key file cannot be opened")
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(raw.Uid) != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the key file is not private")
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, errors.New("the key file cannot be read")
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("the key file was not made by make-key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("the key file was not made by make-key")
	}
	return key, nil
}
