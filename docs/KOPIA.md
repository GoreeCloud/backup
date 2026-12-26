# Kopia repositories

Internal document revision: rev.5. Last edited: 2026-12-23T21:55:10+00:00.

`internal/kopia` (Linux x64) lets a [backup job](JOBS.md) use a lasting Kopia repository. It is a library, tested with synthetic data only. [gc-backup](COMMAND.md) is a development command that uses it. There is no service or schedule, and no real repository uses it yet.

## Why Kopia's defaults are not enough

Measured with the pinned Kopia 0.23.1. It reported success every time while it:

- left out files listed in a `.kopiaignore` file inside the source;
- left out everything in a folder marked with a standard `CACHEDIR.TAG` file;
- deleted 4 of 14 backups, because its default is to keep only some of them.

Clearing the ignore setting does not help: Kopia then falls back to its built-in default and obeys `.kopiaignore` again. The adapter therefore names a different file that nobody uses.

## What the adapter does

- **Safe settings.** `Create` states every setting that matters. `Open` and every backup check them again. A repository that could leave files out, delete backups, hide errors or run commands is refused, and so is one with an unknown file rule or a special rule for one path or computer.
- **Honest counts.** Each backup reports the files, bytes, folders and links recorded in the snapshot. The job compares them with what was in the source and fails with `incomplete-backup` if they differ.
- **Checks read the repository.** Kopia keeps parts of a backup in a cache, and its own check reads from there. In a test it reported success although the repository was damaged. The adapter empties the cache before every check.
- **Every file is read.** A change that kept the same size and time is still backed up.
- **Only the reviewed program.** The program file is checked by SHA-256 and that same open file is run. Replacing or changing it during a run stops the run.
- **Private passphrase.** It is never in the command line, the repository settings, the cache or an error. Kopia receives it through its environment, which other accounts cannot read. `PassphraseFile` accepts only a file that nobody else can access.
- **Its own cache folder.** Kopia deletes its whole cache folder after a wrong passphrase. It gets a subfolder of its own, so other files are safe and the next run still works.
- **One at a time.** A lock in the state folder stops a second run on the same computer. It is released even after a crash.
- **No deletion by backups.** The connection that a job gets has no way to remove a snapshot, and reports an error if an earlier one disappears during a backup.

## Folders

All three must already exist and be private to one account.

| Folder | Contents |
| --- | --- |
| Repository | The encrypted backups. Must be on the backup drive |
| Cache | Encrypted parts of the backups. Must also be somewhere backups are allowed, or in memory with a small limit |
| State | The lock, temporary settings and the last Kopia error, which may name files. No backed-up content |

## Limits

- **Repositories grow until old backups are removed by hand.** That uses a separate connection. See [removing old backups](RETENTION.md).
- **Checking is slow over a network.** Reading back a large backup over a slow link may take hours. With a [lighter check](JOBS.md#lighter-check), a job reads only what is new.
- Kopia's maintenance may rewrite old data into new files. A lighter check does not read those; the next full check does.
- Kopia may still run its own maintenance during a backup, which removes only data that no backup uses.
- The lock covers one state folder. Two computers must not share a repository.
- An administrator, or another program under the same account, can read the passphrase from the running process.
- Repositories made in another way, including the interim backups, are refused because of their settings.
- There is no recovery without the passphrase.
