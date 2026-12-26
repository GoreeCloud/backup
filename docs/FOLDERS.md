# Several folders, and pausing apps

Internal document revision: rev.2. Last edited: 2026-12-23T21:55:10+00:00.

**Development version.** Tested only with made-up files and a made-up app.

## More than one folder

Use `folders` instead of `source`:

```json
"folders": [
  {"name": "documents", "source": "/home/example/Documents"},
  {"name": "cloud", "source": "/srv/example/cloud",
   "pause": {"program": "/home/example/.local/bin/pause-cloud", "max_seconds": 600}}
]
```

Each folder has its own backups, history and age. If one fails, the others are still backed up, and `status` names the one that failed. `max_seconds` of the settings file is for each folder. `recover` and `prune` need `--name`, unless `--record` says which backup to restore. A name may have small letters, digits and hyphens, and shows up in messages and in the repository, so do not put anything private in it.

Changing from `source` to `folders` starts a new history. The old backups stay, and `recover --record` can still restore them.

## Pausing an app

A backup of files that change while they are read is useless, so `gc-backup` gives up when it notices. `pause` names a program of yours that stops whatever writes to the folder. It gets one word:

- `pause`: stop the app, and exit with 0 only once it has stopped.
- `resume`: start it, and exit with 0 only once it is running.

Doing either twice must be harmless. The program must belong to you or the administrator, and nobody else may be able to change it. For example, with a service of systemd:

```sh
#!/bin/sh
case "$1" in
  pause) systemctl --user stop example.service ;;
  resume) systemctl --user start example.service && systemctl --user is-active --quiet example.service ;;
  *) exit 2 ;;
esac
```

For a database, stop it, or let `pause` write a dump into the folder. Copying the files of a database while it runs does not give a usable backup.

**The pause is short.** The app is only stopped while its files are read. Before that, while it is still running, the folder is copied once and all files are read once. So the pause only has to cover what changed since, however much changed since yesterday; see [jobs](JOBS.md#reading-a-source-while-its-app-is-paused). Writing the record and reading the backup back happen after the app is running again.

**The app always comes back:**

- `max_seconds` of `pause` is a limit. When it is reached, the backup is given up and the app is started.
- The backup starts the app again whatever goes wrong, and tries three times.
- If the backup itself is killed, `schedule` has set up a step that starts the app right after, one that does so when the computer starts, and, with alerts, one every hour. `gc-backup resume --config FILE` does the same by hand.
- Until the app is known to run, `status` and alerts say so, even if the backup is good.

## Limits

- Each folder is paused on its own. If an app keeps files in one folder and a database in another, the two backups are from slightly different moments. Put both below one folder, or let `pause` write a dump there.
- The copy made while the app was running stays in the repository as a leftover until `prune` removes it. It takes little space, because it shares its data with the backup.
- During the pause, the engine still reads every file, so a large folder needs a longer pause.
- The hourly start needs alerts, and none of the automatic ones exist without `schedule`.
