package drive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/GoreeCloud/backup/internal/recovery"
)

// Observer reports whether Folder is on the enrolled drive. Folder must be the
// repository folder itself, not its parent, because another file system could
// be mounted in between.
type Observer struct {
	Folder     string
	Enrollment Enrollment
}

// Observe looks at the hardware again on every call. A drive that does not match
// is reported with an empty ObservedID, which no job accepts.
func (o Observer) Observe(ctx context.Context) (recovery.DestinationObservation, error) {
	return o.observe(ctx, kernel{})
}

func (o Observer) observe(ctx context.Context, k source) (recovery.DestinationObservation, error) {
	var none recovery.DestinationObservation
	if err := errors.Join(ctx.Err(), o.Enrollment.Validate()); err != nil {
		return none, err
	}
	seen, err := identify(o.Folder, k)
	if err != nil {
		return none, err
	}
	out := recovery.DestinationObservation{ExpectedID: o.Enrollment.DestinationID, Mounted: true, External: seen.External, Writable: seen.Writable}
	if o.Enrollment.matches(seen) {
		out.ObservedID = o.Enrollment.DestinationID
	}
	return out, nil
}

// Identify describes the drive that holds an existing folder. It only reads.
func Identify(folder string) (Identity, error) { return identify(folder, kernel{}) }

// source is everything read from the system, so that tests can describe
// hardware that is not present.
type source interface {
	path(name string) string // Locates a file under /proc, /sys or /dev.
	device(f *os.File) (uint64, error)
	mountID(f *os.File) (string, error)
	blockDevice(path string) (uint64, error)
	// filesystemUUID asks the mounted file system. It returns "" if the kernel
	// is too old to answer.
	filesystemUUID(f *os.File) (string, error)
}

func identify(folder string, k source) (Identity, error) {
	var none Identity
	if !filepath.IsAbs(folder) {
		return none, errors.New("folder must be an absolute path")
	}
	// Everything below describes this open folder, even if the path changes.
	f, err := os.OpenFile(folder, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return none, err
	}
	defer f.Close()
	device, err := k.device(f)
	if err != nil {
		return none, err
	}
	kind, writable, err := mount(f, device, k)
	if err != nil {
		return none, err
	}
	if !supported(kind) {
		return none, errors.New("not a supported file system on a local drive")
	}
	id, err := filesystemUUID(f, device, k)
	if err != nil {
		return none, err
	}
	disks, err := physical(device, k)
	if err != nil {
		return none, err
	}
	system, err := systemDisks(k)
	if err != nil {
		return none, err
	}
	out := Identity{FilesystemUUID: id, FilesystemType: kind, External: true, HasSerial: true}
	var parts []string
	for _, disk := range disks {
		description, serial, usb := usbDevice(disk, k.path("/sys"))
		out.External = out.External && usb && !slices.Contains(system, disk)
		out.HasSerial = out.HasSerial && serial
		parts = append(parts, description)
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte("goreecloud-drive-1\x00" + strings.Join(parts, "\x00")))
	out.HardwareID = hex.EncodeToString(sum[:])
	out.Writable = writable && syscall.Access(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), 2) == nil
	return out, nil
}

// mount finds the mount that holds the open folder and whether it is writable.
func mount(f *os.File, device uint64, k source) (kind string, writable bool, _ error) {
	id, err := k.mountID(f)
	if err != nil {
		return "", false, err
	}
	b, err := os.ReadFile(k.path("/proc/self/mountinfo"))
	if err != nil {
		return "", false, err
	}
	for line := range strings.Lines(string(b)) {
		left, right, ok := strings.Cut(strings.TrimSpace(line), " - ")
		a, z := strings.Fields(left), strings.Fields(right)
		if !ok || len(a) < 6 || len(z) < 3 || a[0] != id {
			continue
		}
		if a[2] != number(device) {
			return "", false, errors.New("folder and mount are on different devices")
		}
		on := func(options string) bool { return slices.Contains(strings.Split(options, ","), "rw") }
		return z[0], on(a[5]) && on(z[2]), nil
	}
	return "", false, errors.New("mount not found")
}

// filesystemUUID uses the system's device list and, where the kernel supports
// it, the answer of the mounted file system. The two must agree.
func filesystemUUID(f *os.File, device uint64, k source) (string, error) {
	entries, err := os.ReadDir(k.path("/dev/disk/by-uuid"))
	if err != nil {
		return "", err
	}
	var found []string
	for _, e := range entries {
		if d, err := k.blockDevice(filepath.Join(k.path("/dev/disk/by-uuid"), e.Name())); err == nil && d == device {
			found = append(found, e.Name())
		}
	}
	if len(found) != 1 || !uuid.MatchString(found[0]) {
		return "", errors.New("file system identity unavailable")
	}
	direct, err := k.filesystemUUID(f)
	if err != nil {
		return "", err
	}
	if direct != "" && direct != found[0] {
		return "", errors.New("file system identity is inconsistent")
	}
	return found[0], nil
}

// physical resolves a block device to the whole disks underneath it, through
// partitions and through encryption or volume layers.
func physical(device uint64, k source) ([]string, error) {
	start, err := filepath.EvalSymlinks(filepath.Join(k.path("/sys/dev/block"), number(device)))
	if err != nil {
		return nil, errors.New("not a local block device")
	}
	var disks []string
	var follow func(node string, depth int) error
	follow = func(node string, depth int) error {
		if depth > 8 {
			return errors.New("storage layers too deep")
		}
		below, err := os.ReadDir(filepath.Join(node, "slaves"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, e := range below {
			next, err := filepath.EvalSymlinks(filepath.Join(node, "slaves", e.Name()))
			if err != nil {
				return err
			}
			if err := follow(next, depth+1); err != nil {
				return err
			}
		}
		if len(below) > 0 {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(node, "partition")); err == nil {
			return follow(filepath.Dir(node), depth+1)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !slices.Contains(disks, node) {
			disks = append(disks, node)
		}
		return nil
	}
	return disks, follow(start, 0)
}

func systemDisks(k source) ([]string, error) {
	root, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	device, err := k.device(root)
	if err != nil {
		return nil, err
	}
	disks, err := physical(device, k)
	if err != nil {
		return nil, fmt.Errorf("system disk not identified: %w", err)
	}
	return disks, nil
}

// usbDevice walks up from a disk to the USB device that contains it. The first
// one found is the drive itself; those above it are hubs.
func usbDevice(disk, top string) (description string, serial, usb bool) {
	read := func(folder, name string) string {
		b, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	for folder := disk; len(folder) > len(top); folder = filepath.Dir(folder) {
		maker, model := read(folder, "idVendor"), read(folder, "idProduct")
		if maker != "" && model != "" {
			number := read(folder, "serial")
			return "usb\x00" + maker + "\x00" + model + "\x00" + number, number != "", true
		}
	}
	return "other", false, false
}

func number(device uint64) string {
	major := device>>8&0xfff | device>>32&^0xfff
	minor := device&0xff | device>>12&^0xff
	return fmt.Sprintf("%d:%d", uint32(major), uint32(minor))
}

type kernel struct{}

func (kernel) path(name string) string { return name }

func (kernel) device(f *os.File) (uint64, error) {
	var s syscall.Stat_t
	err := syscall.Fstat(int(f.Fd()), &s)
	return uint64(s.Dev), err
}

func (kernel) mountID(f *os.File) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strings.TrimSpace(id), nil
		}
	}
	return "", errors.New("mount identity unavailable")
}

func (kernel) blockDevice(path string) (uint64, error) {
	var s syscall.Stat_t
	if err := syscall.Stat(path, &s); err != nil {
		return 0, err
	}
	if s.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return 0, errors.New("not a block device")
	}
	return uint64(s.Rdev), nil
}

func (kernel) filesystemUUID(f *os.File) (string, error) {
	const getUUID = 0x80111500 // FS_IOC_GETFSUUID, Linux 6.9 and later.
	var answer struct {
		length uint8
		uuid   [16]byte
	}
	_, _, code := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), getUUID, uintptr(unsafe.Pointer(&answer)))
	if code == syscall.ENOTTY || code == syscall.EINVAL {
		return "", nil
	}
	if code != 0 {
		return "", code
	}
	if answer.length != 16 {
		return "", errors.New("unexpected file system identity")
	}
	h := hex.EncodeToString(answer.uuid[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}
