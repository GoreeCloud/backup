package app

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/GoreeCloud/backup/internal/job"
	"github.com/GoreeCloud/backup/internal/strictjson"
)

// Files in the state folder. Only causeFile may name private files.
const (
	pinFile     = "repository.json"
	attemptFile = "last-attempt.json"
	successFile = "last-success.json"
	causeFile   = "last-problem.txt"
)

// inProgress marks an attempt that has not ended. It is never a job's own result.
const inProgress job.State = "running"

// pin remembers which repository this computer uses, so that another one in the
// same place is noticed.
type pin struct {
	Version      int    `json:"version"`
	RepositoryID string `json:"repository_id"`
}

func writeJSON(folder, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(folder, name, append(b, '\n'))
}

// writePrivate replaces a file completely or not at all, also after a crash.
func writePrivate(folder, name string, b []byte) error {
	f, err := os.CreateTemp(folder, name+".") // Created with mode 0600.
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(folder, name))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func readJSON(folder, name string, v any) error {
	f, err := os.OpenFile(filepath.Join(folder, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return err
	}
	return strictjson.Unmarshal(b, v)
}
