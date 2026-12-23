# Schedule and alerts

Internal document revision: rev.2. Last edited: 2026-12-23T17:18:59+00:00.

**Development version.** Tested only with made-up files.

## Nightly backups

`gc-backup` does not run by itself. `schedule` writes files for systemd, which most Linux computers already use to run things on time:

```sh
gc-backup schedule --config FILE --at 03:30 --time-zone America/Chicago --folder ~/.config/systemd/user
```

It turns nothing on. It prints the two commands that do, so that you can read the files first. Without `--time-zone`, it uses the computer's own.

- A night missed because the computer was off is made up when it is back on.
- If a folder has a `pause` program, the files also start its app again after a killed backup and when the computer starts.
- `loginctl enable-linger` keeps it running when you are not logged in.
- Running `schedule` again replaces its own files, for example with another time. It never replaces a file that it did not make.
- Avoid a time that is skipped or repeated when the clocks change.
- The files name the `gc-backup` program where it is now. Run `schedule` again after moving it.

For a computer that confirms its drive to another one, use `schedule --vouch-config FILE --folder FOLDER`. It keeps `vouch` running.

## Alerts

Add this to the settings file **before** running `schedule`:

```json
"alert": {"program": "/home/example/.local/bin/send-alert"}
```

The program is yours, so any way of sending a message works. It gets `warning` or `ok` as its argument and the message on its standard input. It must exit with 0 only if the message was sent, within one minute. It must belong to you or the administrator, and nobody else may be able to change it. A message names the computer and the job, never files or folders.

A check runs every hour and right after each backup, even one that was killed:

- A new problem is sent at once: a backup that failed, was refused or was interrupted, or no good backup for 26 hours.
- A problem that is still there is repeated once a day.
- `ok` is sent once, when all is well again.
- A message that could not be sent is tried again every hour.

## When the alerts themselves fail

Silence does not prove that all is well. `gc-backup status` also warns if the last message could not be sent, or if nothing has checked for three hours. To see it at each login over SSH, add this to `~/.bashrc`:

```sh
if [ -n "$SSH_CONNECTION" ] && [ "$SHLVL" = 1 ]; then
    timeout 5 gc-backup status --config FILE || true
fi
```

## Limits

- A computer that is off, or a settings file that cannot be read, sends nothing.
- `gc-backup` sends no message by itself; it needs a program. None is included.
- A backup that fails is not tried again until the next night.
