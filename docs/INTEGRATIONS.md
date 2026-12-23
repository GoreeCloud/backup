# Integrations

Internal document revision: rev.1. Last edited: 2026-12-23T17:18:59+00:00.

## GoreeCloud platform systems

None is connected yet. `gc-backup` works without all of them, and a restore always must.

| System | Planned use | Status |
| --- | --- | --- |
| GoreeCloud UI | Look and accessibility of future apps | Not started; there is only a command |
| Mesh | Showing backup health and starting a backup from other apps | Not started. `status` has fixed exit codes that a connector could use |
| Identity | Who may back up, restore or delete | Not started; today, the account on the computer decides |
| Open Sync | Settings only, never backups or secrets | Not started |
| Wardveil | Reports of failed or missing backups, and of unusual deletions | Not started |
| GoreeShield | Rules for what may be backed up and where it may go | Not started |

GoreeCloud Notify is a separate product. It can receive alerts once it runs, through the `alert` program. See [schedule and alerts](SCHEDULE.md).

## Third-party software

| Software | Used for | License |
| --- | --- | --- |
| Kopia 0.23.1, a separate program | Encryption, storage and deduplication | Apache-2.0 |
| systemd | Running on time | LGPL-2.1-or-later; part of the system, not included |
| Go standard library | Everything else | BSD-3-Clause |

Restic and Rclone are only used by a check with made-up files. [Imports](../IMPORTS.md) lists exact versions and what was verified.

The owner's own programs for `alert` and `pause` get one word and, for alerts, a short text that names no files. Kopia gets the passphrase through its environment, and its own error text stays in a private file. Nothing here opens a network connection. A drive on another computer is reached through a network folder that the owner sets up.
