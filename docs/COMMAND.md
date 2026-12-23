# The gc-backup command

Internal document revision: rev.6. Last edited: 2026-12-23T21:55:10+00:00.

**Development version.** It has been tested only with made-up files. Do not rely on it for real data yet. Linux x64 only.

`gc-backup` makes encrypted backups to an enrolled USB drive, on the same computer or on another one that shares it over the network. It follows the rules in [jobs](JOBS.md), [drives](DRIVES.md) and [Kopia repositories](KOPIA.md).

Build: `CGO_ENABLED=0 go build -trimpath ./cmd/gc-backup`. It also needs the reviewed Kopia 0.23.1 program.

## Commands

| Command | What it does |
| --- | --- |
| `identify --folder FOLDER --name NAME` | Describes the external drive that holds a folder, for the settings file. Changes nothing |
| `make-key --key-file FILE` | Makes the signing key of a computer that shares its drive. Never replaces one |
| `vouch --config FILE` | Confirms this computer's drive to another computer, until stopped |
| `create --config FILE` | Makes the encrypted repository, once, and prints its identifier |
| `run --config FILE` | Makes one backup |
| `status --config FILE [--max-age 26h]` | Shows the last good backup, or a warning if one failed, was interrupted or is late |
| `alert --config FILE [--max-age 26h]` | Sends a message about a new problem. See [schedule and alerts](SCHEDULE.md) |
| `schedule --config FILE --at 03:30 --folder FOLDER` | Writes the files for a nightly backup and an hourly check. Turns nothing on |
| `list --config FILE [--limit 20]` | Lists finished backups, newest first |
| `recover --config FILE --target FOLDER [--name NAME] [--record ID]` | Restores into a new folder. Without `--record`, it uses this computer's last good backup |
| `resume --config FILE` | Starts an app again that a stopped backup left paused |
| `prune --config FILE [--name NAME] [--confirm CODE]` | Shows which old backups would be removed. Removes them only with the code it printed. See [removing old backups](RETENTION.md) |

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
- `alert` is optional and names a program that sends messages. See [schedule and alerts](SCHEDULE.md).
- `folders` can replace `source`, and `pause` can stop an app during its backup. See [folders and pausing](FOLDERS.md).
- `retention` is optional and allows old backups to be removed. See [removing old backups](RETENTION.md).
- `full_check_days` is optional. See [how much is read back](#how-much-is-read-back).
- `accept` lists losses you agree to, such as `hard-link`. See [jobs](JOBS.md).

## A drive on another computer

A folder that is reached over the network says nothing about the disk behind it. So the computer that holds the drive confirms it each time. [Drives](DRIVES.md) explains how.

**On the computer with the drive:**

1. In the folder that will hold the repository, make a folder named `gc-vouch`.
2. Run `gc-backup make-key --key-file FILE`. Keep that file there. Note the public key it prints.
3. Run `gc-backup identify`, and write a settings file for `vouch`:

   ```json
   {
     "version": 1,
     "repository": "/media/example/drive/other-computer/repository",
     "key_file": "/home/example/.config/gc-backup/vouch-key",
     "drive": {}
   }
   ```

4. Keep `gc-backup vouch --config FILE` running, for example with `gc-backup schedule --vouch-config FILE --folder FOLDER`. It speaks up only when it stops or starts being able to answer.

**On the computer to back up**, use the settings above, but without `drive` and `cache`. Add this instead:

```json
"remote": {"destination_id": "NAME", "key": "PUBLIC KEY", "wait_seconds": 60}
```

`destination_id` is the name given to `identify`. `repository` is the path as this computer sees it.

Without a confirmation, nothing is written or removed. `list`, `recover` and the preview of `prune` do not ask, so a restore works even if the other computer's `vouch` is not running. They still check that it is the right repository.

The cache stays in memory. On the drive it would make each step several times slower.

## How much is read back

By default, every backup reads back all of its data. That proves the most, but takes long for a large backup over a network. With

```json
"full_check_days": 7
```

a backup reads back only what is new, and all of its data every seven days. `run` and `status` then say when everything was last read back. Old data that gets damaged in between is noticed at the next full check, so choose a number of days that you can accept. The highest is 31.

A full check also happens for the first backup, after a check that failed, and whenever it is unclear what is new.

## If the computer is lost

You need the drive, the passphrase and the identifier that `create` printed. Keep the last two away from the computer.

1. Connect the drive to a new Linux computer. It may be mounted read-only.
2. Write a new settings file. `identify` works on any computer, but needs the drive to be connected by USB in the same enclosure.
3. Run `list --repository-id ID`, then `recover --repository-id ID --record RECORD --target FOLDER`.

The repository folder must belong to the account that runs the command. On a new computer, the account number may differ from the old one, so the owner of the folder may have to be changed first.

## What it keeps on the computer

The state folder holds the repository identifier, the last attempt, the last good backup and, after a problem, `last-problem.txt` and `last-kopia-error.txt`. Only these two may name private files. Normal output never does, so it is safe in a log. Temporary records stay in memory. If a command is killed, the next one removes what it left there.

## Limits

- Nothing runs or sends alerts until you set that up. See [schedule and alerts](SCHEDULE.md).
- Old backups are removed only by hand, with `prune`.
- Databases are only safe if they are stopped or dumped first. See [folders and pausing](FOLDERS.md).
- Over a network, each backup has a fixed cost of a few minutes, however small it is.
- `vouch` serves one repository.
- Unless `full_check_days` is set, every run reads back its whole backup.
