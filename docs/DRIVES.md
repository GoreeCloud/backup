# Drive identification

Internal document revision: rev.3. Last edited: 2026-12-22T18:01:02+00:00.

`internal/drive` (Linux) lets a [backup job](JOBS.md) prove that a folder is on the enrolled external drive. `gc-backup identify` makes the enrollment; see [the command](COMMAND.md).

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

- **Network folders are refused here.** A computer cannot identify a disk that another computer holds. That computer has to vouch for it, as described below.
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

## A drive on another computer

`internal/vouch` (Linux) covers a computer that reaches its backup drive through a network folder. The computer with the drive confirms it:

1. The computer that wants to back up creates a random one-time number and places it in `gc-vouch`, a folder beside its repository.
2. The computer with the drive reads that number from the drive itself, checks the hardware as described above, and signs an answer that contains the number.
3. The first computer accepts only an answer to its own question, signed with the key its owner enrolled.

One answer proves that both computers see the same folder, that it is on the enrolled drive, and that the check is new. No clock and no extra network service is involved. Jobs ask before writing, before the record, and at the end.

**Remembered folders.** Some network folders keep showing old contents. `rclone serve sftp`, for example, remembers a folder for five minutes by default, so an answer written on the other side stays invisible. Each question therefore comes with several empty folders. The answer goes into all of them, and each is looked into only once.

**Setup.** The owner creates `gc-vouch` once and enrolls the public key. If the folder is missing, the check fails without writing anything. A missing folder usually means that the network folder is not connected. The signing key stays on the computer with the drive. This package accepts any Ed25519 signer and never creates, stores or looks up keys; `gc-backup make-key` and `vouch` do that.

**Trust.** The computer with the drive does not trust the one that asks: it signs only its own findings plus a number of fixed form, ignores links, pipes and unknown files, and limits the work per pass. A compromised computer with the drive could lie, so this protects against mistakes and altered answers, not against that.

**Not built:** an installed service, and replacing a key. The key is a private file; anyone who can read it can confirm a drive that is not there.

To check two real computers, use a scratch folder that contains `repository` and `gc-vouch`, never a real backup. On the computer with the drive, run `TestAcrossComputers` with `GC_TEST_VOUCH_ROLE=vouch`, `GC_TEST_VOUCH_FOR=120s` and `GC_TEST_VOUCH_REPOSITORY`. It prints a public key that is valid only for that run. On the other computer, use `GC_TEST_VOUCH_ROLE=ask` with that key in `GC_TEST_VOUCH_KEY`.
