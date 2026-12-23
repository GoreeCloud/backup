# Implemented features

Internal document revision: rev.18. Last edited: 2026-12-23T21:55:10+00:00.

**Development version, not released.** Everything here was tested with made-up files. On the founder's own computers, a first trial with a few real folders began on December 23, 2026. [Testing](TESTING.md) says how, and what was not tested.

## The command

`gc-backup` (Linux x64) makes encrypted backups to a USB drive. See [the command](COMMAND.md).

| Feature | Notes |
| --- | --- |
| Encrypted backups | Made with a reviewed copy of Kopia 0.23.1. Every backup is read back in full, or only what is new with a full check every few days |
| Restore | Files are released only after they match the record made at the time of the backup, including attributes that Kopia drops |
| Restore after losing the computer | Needs the drive, the passphrase and the repository identifier |
| The right drive | Recognized by hardware and file system. Without it, nothing is written. See [drives](DRIVES.md) |
| A drive on another computer | That computer confirms it with a signed, one-time answer |
| Several folders | Each with its own history. See [folders](FOLDERS.md) |
| Pausing apps | For as long as their files are read, with several ways to start them again |
| Removing old backups | Only from a plan that was shown and confirmed. See [removing old backups](RETENTION.md) |
| Schedule and alerts | Files for systemd, and messages through a program of your choice. See [schedule and alerts](SCHEDULE.md) |

## The parts

| Package | What it does |
| --- | --- |
| `internal/job` | What a backup must prove before it reports success. See [jobs](JOBS.md) |
| `internal/kopia` | Uses Kopia with safe settings only. See [Kopia repositories](KOPIA.md) |
| `internal/fidelity` | Describes a file tree, repairs attributes and compares exactly |
| `internal/drive`, `internal/vouch` | Recognize a drive here, or have another computer confirm it |
| `internal/retention` | Plans and removes old backups |
| `internal/recovery` | Rules for recovery evidence, and the Recovery Passport document with Ed25519 signatures. The command does not make passports yet |
| `internal/engine` | A drill that checks a copy of Kopia before it is trusted |

`core` and `tools` hold a Python reference for the evidence rules, and a check of Restic and Rclone with made-up files. The command uses neither engine.

## Known limits

- Linux x64 only. No graphical app, no network service.
- Ownership of files is not kept.
- One copy on one drive is not enough. There is no second copy elsewhere yet.
- No message service is included.
