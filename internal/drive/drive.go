// Package drive identifies the physical drive behind a backup folder, so that a
// job can prove it writes to the enrolled external drive and nothing else.
//
// It asks the kernel about the open folder itself. Paths, labels and saved
// settings are never taken as proof, because an unplugged drive leaves an
// ordinary folder on the internal disk at the same path.
//
// Only drives attached to this computer can be identified. A network folder is
// refused: the computer that holds the drive has to vouch for it.
package drive

import (
	"errors"
	"regexp"

	"github.com/GoreeCloud/backup/internal/strictjson"
)

const Version = 1

// Identity is what the kernel reports about one folder right now. The two
// identifiers point to a specific device: keep them out of logs and reports.
type Identity struct {
	FilesystemUUID string
	FilesystemType string
	// HardwareID is a hash of the USB maker, model and serial number.
	HardwareID string
	// HasSerial is false when the drive reports no serial number. Another drive
	// of the same model would then have the same HardwareID.
	HasSerial bool
	// External means every disk behind the folder is attached by USB and none
	// of them also holds the running system.
	External bool
	Writable bool
}

// Enrollment is the owner's record of one drive. DestinationID is the opaque
// name that jobs use for it.
type Enrollment struct {
	Version        int    `json:"version"`
	DestinationID  string `json:"destination_id"`
	FilesystemUUID string `json:"filesystem_uuid"`
	FilesystemType string `json:"filesystem_type"`
	HardwareID     string `json:"hardware_id"`
}

var (
	opaque   = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
	uuid     = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	hardware = regexp.MustCompile("^[0-9a-f]{64}$")
)

// supported file systems keep Linux permissions and report one stable device.
func supported(filesystem string) bool { return filesystem == "ext4" || filesystem == "xfs" }

func (e Enrollment) Validate() error {
	switch {
	case e.Version != Version:
		return errors.New("unsupported enrollment version")
	case !opaque.MatchString(e.DestinationID):
		return errors.New("destination needs an opaque identifier")
	case !uuid.MatchString(e.FilesystemUUID) || !supported(e.FilesystemType) || !hardware.MatchString(e.HardwareID):
		return errors.New("incomplete drive identity")
	}
	return nil
}

// DecodeEnrollment reads exactly one enrollment and rejects unknown fields.
func DecodeEnrollment(b []byte) (Enrollment, error) {
	var e Enrollment
	if err := strictjson.Unmarshal(b, &e); err != nil {
		return Enrollment{}, errors.New("invalid enrollment document")
	}
	return e, e.Validate()
}

// Enroll records this drive under an opaque name. The owner must confirm that
// it is the intended drive; this package cannot know that.
func (i Identity) Enroll(destinationID string) (Enrollment, error) {
	if !i.External {
		return Enrollment{}, errors.New("only an external drive can be enrolled")
	}
	e := Enrollment{Version, destinationID, i.FilesystemUUID, i.FilesystemType, i.HardwareID}
	return e, e.Validate()
}

func (e Enrollment) matches(i Identity) bool {
	return e.FilesystemUUID == i.FilesystemUUID && e.FilesystemType == i.FilesystemType && e.HardwareID == i.HardwareID
}
