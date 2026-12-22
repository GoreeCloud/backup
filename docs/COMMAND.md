# The gc-backup command

Internal document revision: rev.2. Last edited: 2026-12-22T12:40:22+00:00.

**Development version.** It has been tested only with made-up files. Do not rely on it for real data yet. Linux x64 only.

`gc-backup` makes encrypted backups to an enrolled USB drive on the same computer. It follows the rules in [jobs](JOBS.md), [drives](DRIVES.md) and [Kopia repositories](KOPIA.md).

Build: `CGO_ENABLED=0 go build -trimpath ./cmd/gc-backup`. It also needs the reviewed Kopia 0.23.1 program.

## Commands

| Command | What it does |
| --- | --- |
| `identify --folder FOLDER --name NAME` | Describes the external drive that holds a folder, for the settings file. Changes nothing |
| `create --config FILE` | Makes the encrypted repository, once, and prints its identifier |
| `run --config FILE` | Makes one backup |
| `status --config FILE [--max-age 26h]` | Shows the last good backup, or a warning if one failed, was interrupted or is late |
| `list --config FILE [--limit 20]` | Lists finished backups, newest first |
| `recover --config FILE --target FOLDER [--record ID]` | Restores into a new folder. Without `--record`, it uses this computer's last good backup |
| `prune --config FILE [--confirm CODE]` | Shows which old backups would be removed. Removes them only with the code it printed. See [removing old backups](RETENTION.md) |

Exit codes: 0 for success, 1 for a failure or warning, 2 for wrong arguments or settings, 3 when a rule stopped the command before it wrote or removed a backup.

## Settings file

It must not be writable by other accounts. Unknown settings are an error.

```json
{
  "version": 1,
  "job_id": "example-job",
  "computer": "example-computer",
  "source": "/home/example/Documents",
  "repository": "/media/example/drive/gc-backup/repository",
  "cache": "/media/example/drive/gc-backup/cache",
  "state": "/home/example/.local/state/gc-backup",
  "kopia": "/home/example/.local/lib/gc-backup/kopia",
  "passphrase_file": "/home/example/.config/gc-backup/passphrase",
  "max_seconds": 14400,
  "attempts": 2,
  "accept": [],
  "drive": {}
}
```

- Put the output of `identify` in `drive`.
- The folder that will hold `repository` and `cache` must already exist on the drive. If it is missing, `create` assumes that the drive is not connected.
- `cache` holds encrypted parts of the backup, so it must also be on the drive.
- `passphrase_file` holds one line of at least 20 characters, and only its owner may read it.
- `retention` is optional and allows old backups to be removed. See [removing old backups](RETENTION.md).
- `accept` lists losses you agree to, such as `hard-link`. See [jobs](JOBS.md).

## If the computer is lost

You need the drive, the passphrase and the identifier that `create` printed. Keep the last two away from the computer.

1. Connect the drive to a new Linux computer. It may be mounted read-only.
2. Write a new settings file. `identify` works on any computer, but needs the drive to be connected by USB in the same enclosure.
3. Run `list --repository-id ID`, then `recover --repository-id ID --record RECORD --target FOLDER`.

The repository folder must belong to the account that runs the command. On a new computer, the account number may differ from the old one, so the owner of the folder may have to be changed first.

## What it keeps on the computer

The state folder holds the repository identifier, the last attempt, the last good backup and, after a problem, `last-problem.txt` and `last-kopia-error.txt`. Only these two may name private files. Normal output never does, so it is safe in a log. Temporary records stay in memory.

## Limits

- No schedule and no alerts. Old backups are removed only by hand, with `prune`.
- One source folder for each settings file. It does not pause applications or databases.
- Only a USB drive on the same computer. A drive on another computer needs the signed confirmation in [drives](DRIVES.md), which this command does not offer yet.
- Every run reads back its whole backup.
