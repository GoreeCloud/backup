package drive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

const (
	usbUUID    = "11111111-2222-3333-4444-555555555555"
	systemUUID = "99999999-8888-7777-6666-555555555555"
	usb        = 8<<8 | 1   // 8:1
	system     = 259<<8 | 2 // 259:2
	crypt      = 253<<8 | 0 // 253:0
)

// machine describes hardware with small files laid out like the kernel's own.
type machine struct {
	t      *testing.T
	root   string
	folder string
	dev    uint64 // Device that holds the backup folder.
	rootOn uint64 // Device that holds the running system.
	direct string // Answer of the mounted file system.
	mount  string
}

func (m *machine) path(name string) string { return filepath.Join(m.root, name) }

func (m *machine) device(f *os.File) (uint64, error) {
	if f.Name() == "/" {
		return m.rootOn, nil
	}
	return m.dev, nil
}

func (m *machine) mountID(*os.File) (string, error)        { return m.mount, nil }
func (m *machine) filesystemUUID(*os.File) (string, error) { return m.direct, nil }

func (m *machine) blockDevice(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var d uint64
	_, err = fmt.Sscan(string(b), &d)
	return d, err
}

func (m *machine) write(name, text string) {
	m.t.Helper()
	check(m.t, os.MkdirAll(filepath.Dir(m.path(name)), 0o700))
	check(m.t, os.WriteFile(m.path(name), []byte(text), 0o600))
}

func (m *machine) link(name, to string) {
	m.t.Helper()
	check(m.t, os.MkdirAll(filepath.Dir(m.path(name)), 0o700))
	check(m.t, os.Symlink(m.path(to), m.path(name)))
}

const (
	usbPort    = "/sys/devices/pci0/usb2/2-1"
	usbDisk    = usbPort + "/2-1:1.0/host1/block/sda"
	systemDisk = "/sys/devices/pci0/nvme/nvme0/nvme0n1"
)

func newMachine(t *testing.T) *machine {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	m := &machine{t: t, root: root, folder: t.TempDir(), dev: usb, rootOn: system, direct: usbUUID, mount: "129"}
	m.write("/sys/devices/pci0/usb2/idVendor", "1d6b\n") // The computer's own hub.
	m.write("/sys/devices/pci0/usb2/idProduct", "0003\n")
	m.write("/sys/devices/pci0/usb2/serial", "hub\n")
	m.write(usbPort+"/idVendor", "1111\n")
	m.write(usbPort+"/idProduct", "2222\n")
	m.write(usbPort+"/serial", "SYNTHETIC1\n")
	m.write(usbDisk+"/sda1/partition", "1\n")
	m.write(systemDisk+"/nvme0n1p2/partition", "2\n")
	m.link("/sys/dev/block/8:1", usbDisk+"/sda1")
	m.link("/sys/dev/block/259:2", systemDisk+"/nvme0n1p2")
	m.write("/dev/disk/by-uuid/"+usbUUID, fmt.Sprint(usb))
	m.write("/dev/disk/by-uuid/"+systemUUID, fmt.Sprint(system))
	m.mounts("8:1", "rw,nosuid", "ext4", "rw")
	return m
}

func (m *machine) mounts(device, options, kind, superOptions string) {
	m.write("/proc/self/mountinfo", "28 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw\n"+
		"129 28 "+device+" / /media/backup\\040drive "+options+" shared:330 master:2 - "+kind+" /dev/sda1 "+superOptions+"\n")
}

func (m *machine) enroll() Observer {
	m.t.Helper()
	i, err := identify(m.folder, m)
	check(m.t, err)
	e, err := i.Enroll("drive1")
	check(m.t, err)
	return Observer{m.folder, e}
}

func TestEnrolledDriveIsRecognized(t *testing.T) {
	m := newMachine(t)
	i, err := identify(m.folder, m)
	check(t, err)
	if !i.External || !i.Writable || !i.HasSerial || i.FilesystemUUID != usbUUID || i.FilesystemType != "ext4" {
		t.Fatalf("identity: %+v", i)
	}
	o := m.enroll()
	b, err := json.Marshal(o.Enrollment)
	check(t, err)
	if o.Enrollment, err = DecodeEnrollment(b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SYNTHETIC1") {
		t.Fatal("enrollment holds the serial number")
	}
	seen, err := o.observe(context.Background(), m)
	check(t, err)
	if seen.ExpectedID != "drive1" || !recovery.DestinationEligible(seen) {
		t.Fatalf("not eligible: %+v", seen)
	}
	m.direct = "" // An older kernel cannot answer directly.
	if seen, err := o.observe(context.Background(), m); err != nil || !recovery.DestinationEligible(seen) {
		t.Fatalf("older kernel: %+v %v", seen, err)
	}
}

func TestWrongOrUnprovenDrivesAreNotEligible(t *testing.T) {
	other := "aaaaaaaa-2222-3333-4444-555555555555"
	for name, change := range map[string]func(*machine){
		// The path still exists on the internal disk after the drive is unplugged.
		"unplugged": func(m *machine) { m.dev, m.direct, m.mount = system, systemUUID, "28" },
		"another drive": func(m *machine) {
			check(m.t, os.Remove(m.path("/dev/disk/by-uuid/"+usbUUID)))
			m.write("/dev/disk/by-uuid/"+other, fmt.Sprint(usb))
			m.write(usbPort+"/serial", "SYNTHETIC2\n")
			m.direct = other
		},
		"copied file system on another drive": func(m *machine) { m.write(usbPort+"/serial", "SYNTHETIC2\n") },
		"reformatted": func(m *machine) {
			check(m.t, os.Remove(m.path("/dev/disk/by-uuid/"+usbUUID)))
			m.write("/dev/disk/by-uuid/"+other, fmt.Sprint(usb))
			m.direct = other
		},
		"system runs from the same drive": func(m *machine) { m.rootOn = usb },
		"mounted read-only":               func(m *machine) { m.mounts("8:1", "ro,nosuid", "ext4", "rw") },
		"file system turned read-only":    func(m *machine) { m.mounts("8:1", "rw,nosuid", "ext4", "ro,errors=remount-ro") },
		"folder not writable": func(m *machine) {
			if os.Geteuid() == 0 {
				m.t.Skip("root ignores permissions")
			}
			check(m.t, os.Chmod(m.folder, 0o500))
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			o := m.enroll()
			m.t = t
			change(m)
			seen, err := o.observe(context.Background(), m)
			if err != nil {
				t.Fatalf("expected an ineligible observation, got %v", err)
			}
			if recovery.DestinationEligible(seen) {
				t.Fatalf("eligible: %+v", seen)
			}
		})
	}
}

func TestDrivesThatCannotBeIdentifiedAreErrors(t *testing.T) {
	for name, change := range map[string]func(*machine, *Observer){
		"network folder":                func(m *machine, _ *Observer) { m.dev = 60; m.mounts("0:60", "rw", "fuse.sshfs", "rw") },
		"memory":                        func(m *machine, _ *Observer) { m.dev = 61; m.mounts("0:61", "rw", "tmpfs", "rw") },
		"no permissions on file system": func(m *machine, _ *Observer) { m.mounts("8:1", "rw", "exfat", "rw") },
		"mount and folder disagree":     func(m *machine, _ *Observer) { m.mounts("8:17", "rw", "ext4", "rw") },
		"mount unknown":                 func(m *machine, _ *Observer) { m.mount = "999" },
		"two answers for one drive":     func(m *machine, _ *Observer) { m.direct = systemUUID },
		"two names for one device": func(m *machine, _ *Observer) {
			m.write("/dev/disk/by-uuid/aaaaaaaa-2222-3333-4444-555555555555", fmt.Sprint(usb))
		},
		"no name for the device": func(m *machine, _ *Observer) { check(m.t, os.Remove(m.path("/dev/disk/by-uuid/"+usbUUID))) },
		"device gone":            func(m *machine, _ *Observer) { check(m.t, os.Remove(m.path("/sys/dev/block/8:1"))) },
		"system disk unknown":    func(m *machine, _ *Observer) { m.rootOn = 62 },
		"folder missing":         func(_ *machine, o *Observer) { o.Folder += "-missing" },
		"folder is relative":     func(_ *machine, o *Observer) { o.Folder = "." },
		"folder is a link": func(m *machine, o *Observer) {
			link := filepath.Join(m.root, "link")
			check(m.t, os.Symlink(m.folder, link))
			o.Folder = link
		},
		"enrollment is empty": func(_ *machine, o *Observer) { o.Enrollment = Enrollment{} },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			o := m.enroll()
			m.t = t
			change(m, &o)
			if seen, err := o.observe(context.Background(), m); err == nil || seen != (recovery.DestinationObservation{}) {
				t.Fatalf("got %+v %v", seen, err)
			}
		})
	}
}

func TestEncryptedDriveIsTracedToTheDisk(t *testing.T) {
	build := func(below ...string) *machine {
		m := newMachine(t)
		m.write("/sys/devices/virtual/block/dm-0/dm/name", "backup\n")
		check(t, os.MkdirAll(m.path("/sys/devices/virtual/block/dm-0/slaves"), 0o700))
		for i, target := range below {
			m.link(fmt.Sprintf("/sys/devices/virtual/block/dm-0/slaves/part%d", i), target)
		}
		m.link("/sys/dev/block/253:0", "/sys/devices/virtual/block/dm-0")
		m.write("/dev/disk/by-uuid/"+usbUUID, fmt.Sprint(crypt))
		m.mounts("253:0", "rw", "ext4", "rw")
		m.dev = crypt
		return m
	}
	m := build(usbDisk + "/sda1")
	if i, err := identify(m.folder, m); err != nil || !i.External || !i.HasSerial {
		t.Fatalf("encrypted USB drive: %+v %v", i, err)
	}
	for _, parts := range [][]string{{usbDisk + "/sda1", systemDisk + "/nvme0n1p2"}, {systemDisk + "/nvme0n1p2", usbDisk + "/sda1"}} {
		m = build(parts...)
		m.rootOn = usb + 1<<8 // The system is elsewhere, so only the bus decides.
		m.link("/sys/dev/block/9:1", "/sys/devices/virtual/block/other")
		check(t, os.MkdirAll(m.path("/sys/devices/virtual/block/other"), 0o700))
		if i, err := identify(m.folder, m); err != nil || i.External {
			t.Fatalf("volume that reaches the internal disk: %+v %v", i, err)
		}
	}
	m = build()
	if i, err := identify(m.folder, m); err != nil || i.External {
		t.Fatalf("virtual disk, such as a file used as a disk: %+v %v", i, err)
	}
	m = build("/sys/devices/virtual/block/dm-0")
	if _, err := identify(m.folder, m); err == nil {
		t.Fatal("endless layers accepted")
	}
}

func TestEnrollmentRules(t *testing.T) {
	m := newMachine(t)
	m.dev, m.direct, m.mount = system, systemUUID, "28"
	i, err := identify(m.folder, m)
	check(t, err)
	if _, err := i.Enroll("drive1"); err == nil {
		t.Fatal("internal disk enrolled")
	}
	m = newMachine(t)
	check(t, os.Remove(m.path(usbPort+"/serial")))
	if i, err = identify(m.folder, m); err != nil || i.HasSerial || !i.External {
		t.Fatalf("drive without a serial number: %+v %v", i, err)
	}
	if _, err := i.Enroll("/media/backup"); err == nil {
		t.Fatal("path accepted as identifier")
	}
	good, err := json.Marshal(newMachine(t).enroll().Enrollment)
	check(t, err)
	for name, edit := range map[string][2]string{
		"unknown field":  {`"version"`, `"label":"x","version"`},
		"future version": {`"version":1`, `"version":2`},
		"no hardware":    {`"hardware_id":"`, `"hardware_id":"x`},
		"path as uuid":   {usbUUID, "../../sda1"},
		"file system":    {"ext4", "vfat"},
	} {
		if _, err := DecodeEnrollment([]byte(strings.Replace(string(good), edit[0], edit[1], 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.enroll().observe(ctx, m); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestDeviceNumbers(t *testing.T) {
	for device, want := range map[uint64]string{0x801: "8:1", 259<<8 | 2: "259:2", 0x3c: "0:60", 0x12300108: "1:74504"} {
		if got := number(device); got != want {
			t.Errorf("%#x: got %s, want %s", device, got, want)
		}
	}
}

// TestThisComputer reads real hardware and changes nothing. Set the folder to
// check, and what it should be: external, or not-external.
func TestThisComputer(t *testing.T) {
	folder, want := os.Getenv("GC_TEST_DRIVE_FOLDER"), os.Getenv("GC_TEST_DRIVE_EXPECT")
	if folder == "" {
		t.Skip("set GC_TEST_DRIVE_FOLDER to check real hardware")
	}
	i, err := Identify(folder)
	if want == "refused" {
		if err == nil {
			t.Fatal("identified a folder that should be refused")
		}
		t.Logf("refused: %v", err)
		return
	}
	check(t, err)
	t.Logf("external %v, writable %v, serial number %v, %s", i.External, i.Writable, i.HasSerial, i.FilesystemType)
	e, err := i.Enroll("test-drive")
	if (err == nil) != (want == "external") {
		t.Fatalf("enrollment: %v", err)
	}
	if err != nil {
		return
	}
	seen, err := Observer{folder, e}.Observe(context.Background())
	check(t, err)
	// A drive that this account cannot write to is recognized but not eligible.
	if seen.ObservedID != "test-drive" || recovery.DestinationEligible(seen) != i.Writable {
		t.Fatalf("unexpected observation: %+v", seen)
	}
	if other := os.Getenv("GC_TEST_DRIVE_OTHER"); other != "" {
		if seen, err := (Observer{other, e}).Observe(context.Background()); err != nil || seen.ObservedID != "" {
			t.Fatalf("another drive accepted in its place, or not examined: %+v %v", seen, err)
		}
		t.Log("the other drive was not accepted in its place")
	}
}
