# Removing old backups

Internal document revision: rev.2. Last edited: 2026-12-23T21:55:10+00:00.

**Development version.** Tested only with made-up files. Removing a backup cannot be undone.

`gc-backup prune` removes backups that are no longer needed. It is separate from making backups: a backup run has no way to delete one, and nothing removes backups by itself.

## How to use it

1. Add a `retention` section to the settings file. Without one, nothing can be removed.

   ```json
   "retention": {"latest": 2, "daily": 7, "weekly": 4, "monthly": 6}
   ```

2. Run `gc-backup prune --config FILE`. It lists what it would keep and why, and what it would remove. It changes nothing, and prints a code.
3. To remove exactly those backups, add `--confirm CODE`.

The code belongs to that one plan. If a backup was added or lost, or a setting changed, the code no longer works and you have to look again.

## What is kept

- `latest`: this many of the newest backups, whatever their dates. At least 2.
- `daily`, `weekly`, `monthly`: the newest backup of each of the last days, weeks or months **that have a backup**. A gap never uses up history. Days follow the computer's time zone, and weeks start on Monday.

A backup stays if any rule keeps it.

## When it refuses

Nothing is removed if:

- the newest backup is not the last good one noted on this computer, is more than seven days old, or is dated in the future;
- the newest backup cannot be read back in full, which is checked right before removing anything;
- a backup's record is damaged or comes from a newer version, a finished backup has lost its files, or two backups share a snapshot;
- the drive is not the enrolled one or cannot be written to, or the repository is a different one;
- the repository changed after the plan was made.

## What it never touches

Backups of other jobs, and anything in the repository that a backup job did not make. Leftovers of failed runs are listed separately, and removed only if they came from the same folder of the same computer and are more than seven days old.

## If it is interrupted

Backups go one at a time, oldest first, and the record goes before its files. What remains of a half-removed backup counts as a leftover, never as a backup with files missing. Making a new plan continues the work. At the end, the repository must hold exactly what the plan kept.

## Limits

- Only the newest backup is read back, always in full. Older ones that are kept are not checked again.
- The space is freed later, by Kopia's own maintenance during later backups.
- The code guards against surprises. It is not a password: anyone who can run the command with the passphrase can also remove backups. Protection against that needs a second copy elsewhere.
- Planning opens the record of every backup, so it takes longer the more there are.
