# Drive identification

Internal document revision: rev.1. Last edited: 2026-12-22T09:37:07+00:00.

`internal/drive` (Linux) lets a [backup job](JOBS.md) prove that a folder is on the enrolled external drive. It is a library. There is no enrollment command yet.

## Why a path is not enough

When a drive is unplugged, the folder it was mounted on can still exist on the internal disk. A backup that trusts the path would then fill the internal disk and report success. Labels can be copied, and device names such as `sda` change.

## What is checked

The folder is opened once, and the kernel is asked about that open folder:

1. **Mount:** which file system holds it, and whether both the mount and the file system are writable. Only ext4 and XFS are supported.
2. **File system identity:** the UUID from the system's device list. From Linux 6.9, the mounted file system is also asked, and both answers must agree.
3. **Hardware:** the USB maker, model and serial number, stored only as a hash. A copy of the file system on another drive does not match.
4. **External:** every disk underneath, including below encryption or volume layers, must be attached by USB, and none may also hold the running system.
5. **Write access:** the current account can write to the folder.

Any mismatch gives an observation that no job accepts. Anything that cannot be determined is an error. Jobs observe again before the record is written and at the end.

## Limits

- **Network folders are refused.** A computer cannot identify a disk that another computer holds. That computer has to vouch for it, and this is not built yet. A server that reaches its backup drive over the network cannot use this check.
- A drive without a serial number can be enrolled, but `HasSerial` is false: another drive of the same model could only be told apart by its file system UUID. Some USB enclosures report the same serial number for every unit.
- Moving a disk to another enclosure changes its hardware identity. Enroll it again.
- A built-in card reader or other internal USB storage also counts as external.
- Serial numbers and UUIDs can be forged by someone with administrator access or a modified device. This check prevents mistakes, not such an attack.
- Free space is not checked.
- Enrollment documents identify a specific device. Keep them private.

## Checking a real computer

This reads hardware details and changes nothing:

```sh
GC_TEST_DRIVE_FOLDER=/path/on/the/drive GC_TEST_DRIVE_EXPECT=external \
  go test -count=1 -v -run TestThisComputer ./internal/drive
```

Use `not-external` for a folder on an internal disk and `refused` for a network or in-memory folder. `GC_TEST_DRIVE_OTHER` may name a folder on a second drive, which must not be accepted in place of the first.
