package fidelity

import (
	"context"
	"os"
	"runtime"
	"syscall"
	"time"
)

// Known holds checksums of files that have not been touched since they were
// read. It lets a second capture skip their contents, which keeps the pause of
// an app short, without trusting a file just because its size and time match.
//
// It relies on the change time of a file. The kernel sets it whenever contents,
// attributes or permissions change, and programs cannot set it to a value of
// their choice, unlike the modification time. Two gaps need care:
//
//   - A program that writes through memory (mmap) changes the time only on its
//     first write after the kernel saved the page. So everything is saved first,
//     and only then read: any later write sets a new time.
//   - Times are only exact to a few milliseconds. So a file that changed shortly
//     before reading began, or later, is always read again.
//
// Only file systems known to work this way are used. On others, and on the
// folders of a second file system below the root, everything is read again.
type Known struct {
	began  time.Time
	device uint64
	usable bool
	files  map[string]seen
}

type seen struct {
	stamp
	sum string
}

// stamp changes whenever a file does.
type stamp struct {
	inode             uint64
	size              int64
	modified, changed syscall.Timespec
	links             uint64
}

func stampOf(s *syscall.Stat_t) stamp {
	return stamp{s.Ino, s.Size, s.Mtim, s.Ctim, uint64(s.Nlink)}
}

// settled is how old the last change of a file must be before reading began.
const settled = 2 * time.Second

func newKnown(ctx context.Context, root *os.Root) (*Known, error) {
	k := &Known{began: time.Now(), files: map[string]seen{}}
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var info syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &info); err != nil {
		return nil, err
	}
	k.device = uint64(info.Dev)
	k.usable = trusted(f) && save(f)
	return k, ctx.Err()
}

// trusted lists the file systems whose change times are known to be reliable.
func trusted(f *os.File) bool {
	const ext4, xfs, btrfs = 0xef53, 0x58465342, 0x9123683e
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &fs) != nil {
		return false
	}
	switch uint32(fs.Type) {
	case ext4, xfs, btrfs:
		return true
	}
	return false
}

// save writes everything in memory to the file system that holds f.
func save(f *os.File) bool {
	number, ok := map[string]uintptr{"amd64": 306, "arm64": 267}[runtime.GOARCH]
	if !ok {
		return false
	}
	_, _, failed := syscall.Syscall(number, f.Fd(), 0, 0) // syncfs
	return failed == 0
}

// add remembers a file that was just read. Before and after are its details from
// both sides of the reading.
func (k *Known) add(name, sum string, before, after *syscall.Stat_t) {
	if !k.usable || uint64(after.Dev) != k.device || stampOf(before) != stampOf(after) {
		return
	}
	if time.Unix(after.Ctim.Unix()).Before(k.began.Add(-settled)) {
		k.files[name] = seen{stampOf(after), sum}
	}
}

// sum returns the checksum of a file that has not been touched since.
func (k *Known) sum(name string, now *syscall.Stat_t) (string, bool) {
	if k == nil || uint64(now.Dev) != k.device {
		return "", false
	}
	s, ok := k.files[name]
	return s.sum, ok && s.stamp == stampOf(now)
}
