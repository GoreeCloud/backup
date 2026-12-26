# Isolated engine recovery qualification

Internal document revision: rev.17. Last edited: 2026-12-23T21:55:10+00:00.

Run reference and guard tests: `python3 -m unittest discover -s tests -v`.

Optional Linux drill: `python3 tools/kopia_recovery_drill.py /path/to/qualified/kopia`. Requires Python 3.11+, findmnt, the exact pinned Linux binary digest and /dev/shm tmpfs. No existing repository path is accepted; generated synthetic credentials are used in a sanitized subprocess environment, separate recovery config and cache, no persisted credentials, no keyring. All data is synthetic; temporary fixture auto-cleaned. Tmpfs can be swapped by the operating system; never use private data. No root, production mounts, live services, or existing repositories required.

Observed 2026-12-14: Kopia 0.23.1 pinned revision, one snapshot, 3 files/4121 bytes verified, incorrect password rejected, separate readonly reconnect succeeded and restored content matched exactly. This establishes local engine behavior on one synthetic fixture, not independent physical recovery storage, full metadata fidelity, corruption detection, production integration or upstream dependency qualification. Installed binary hash matches existing local qualification record; official archive provenance not established here. CI runs reference and guard unit tests; the opt-in engine exercise requires the locally qualified binary.

Native Go domain tests: `go test -race -cover ./...` (requires cgo and a compatible C compiler); `go vet ./...`; `gofmt -l internal/recovery` must be empty. The module pins minimum Go 1.26.10; CI uses that exact version. No external Go dependencies.

Native adapter: set GC_TEST_KOPIA_BINARY to the verified Linux x64 executable and run `go test -count=1 -v ./internal/engine`. Requires executable tmpfs and findmnt. CI fetches the exact release archive, checks archive and executable hashes, and runs the integration test with race detection. Without the explicit binary the local integration test skips. VPS Go 1.27.5 native integration passed: 3 files, 4125 bytes, wrong password rejected, separate read-only recovery. No existing repository is accessed. Later sections cover corruption and interruption.

Extended native fixture: four files (4145 bytes) and two symlinks, three folders including the root and an empty one, extended attributes on two files and one folder, varied permission modes, deterministic modification times, and exact tree membership. A separately configured read-only reconnect rejects the deliberately invalid format of the newly created disposable repository; no existing repository is modified. Pre-start cancellation must return no receipt and context.Canceled. This is format rejection, not arbitrary content corruption or in-flight cancellation qualification.

Recovery Passport domain tests cover valid detached signatures, tampering, incorrect and invalid keys, missing signature, wrong repository/snapshot, future and stale evidence, failed restores, oversized documents, malformed and noncanonical JSON, duplicate/unknown fields and unsupported versions. Tests generate ephemeral keys only. A verified signature authenticates an assertion, not the truth of a recovery result.

Secondary qualification: `python3 tools/secondary_engine_drill.py restic /path/to/pinned/restic` and equivalent rclone command. Linux executable tmpfs, pinned executable hashes, generated synthetic-only fixture and credentials, no existing storage or remotes accepted. Restic VPS and Rclone Home Server each restored/copied 3 files and 4122 bytes. CI exercises the pinned artifacts. Independent physical storage, real remote transfer, complete metadata and production operation are unqualified.

## What Kopia does not keep

Measured on December 22, 2026 with the pinned Kopia 0.23.1 binary, synthetic files and Linux tmpfs. Kopia reported success with zero errors in every case.

| In the source | After a Kopia restore |
| --- | --- |
| Extended attributes (`user.*`) | Gone |
| POSIX access lists | Gone. The file mode then grants the owning group whatever the access list's mask allowed, so access can become wider than before |
| File name that is not valid UTF-8 | Renamed: the invalid bytes become a replacement character. Two files whose names differ only in those bytes came back as one, so one was lost |
| Hard links | Separate copies |
| Named pipe | Not saved |

File content, permission bits, set-ID and sticky bits, modification times of files and folders, empty folders and symlink targets were kept. Symlink modification times were rounded to microseconds and are not compared.

`internal/fidelity` deals with this for any engine. It records a tree on its own before a backup, lists entries an engine may be unable to keep, puts attributes and access lists back after a restore, and then compares every entry. It cannot repair names, hard links or named pipes: `Hazards` reports those, and a future backup job must refuse them or handle them explicitly. File ownership is not recorded. The tree must not change while it is being recorded; a detected change is an error.

Run: `go test -race ./internal/fidelity`. No engine is needed. Linux only.

## Damage and interruption

The Kopia drill (`GC_TEST_KOPIA_BINARY`, see above) now also proves that:

- a backup killed after part of its data was written leaves no snapshot, the earlier snapshot still verifies in full, and a retry works;
- with data files removed, both verification and restore fail, and both work again once the files are back;
- with data files altered, both verification and restore fail;
- after the attribute repair, no difference from the independent record remains.

Each damage check uses a client with an empty cache, so a cached copy cannot hide the damage. The upload is slowed for the interruption test so that it cannot finish first.

Not covered: power loss, a full or disconnected drive, damage to index files, interruption during maintenance or deletion, large trees, and real storage.

## Job contract

`go test -race ./internal/job` uses an engine that injects faults: wrong, missing or swapped drives, a replaced repository, unaccepted losses, a changing source, failed writes and checks, cancellation, time limits, and altered or mismatched backups. It needs `/dev/shm` and no backup engine.

With `GC_TEST_KOPIA_BINARY` set, `./internal/kopia` also runs the contract with the real pinned Kopia binary. It proves that an unaccepted loss is refused before anything is written, that a separate read-only client can recover using only the repository and the record snapshot, and that the verification call used by jobs notices altered data. The drive in that test is simulated.

## Drive identification

`go test -race ./internal/drive` describes hardware with small files, so it needs no drive: unplugged, swapped, copied, reformatted, read-only and internal disks, encrypted and combined volumes, network folders, and answers that disagree. Checking real hardware is optional and read-only; see [drives](DRIVES.md).

Observed December 22, 2026 on two Linux computers: a USB drive was recognized; a second USB drive was not accepted in its place, in either direction; folders on internal disks could not be enrolled; and network and in-memory folders were refused.

## Vouching for a drive on another computer

`go test -race ./internal/vouch` needs no network. It covers old, forged, altered and misdirected answers, silence, files planted by the asking computer, and a network folder that keeps showing old contents.

Observed December 22, 2026 between two Linux computers, through an SFTP network folder served by rclone 1.76.0 with its default folder memory: three checks in a row were confirmed in about 15 seconds each, on a link that was busy with other work, and an answer checked against a different key was rejected. The first version of this check failed there, because the answer stayed invisible. That is why each question now comes with several folders.

## Kopia repositories

With `GC_TEST_KOPIA_BINARY` set, `go test ./internal/kopia` runs the adapter with the real pinned Kopia binary and synthetic files. It takes one to two minutes. It covers a full job and a recovery by another client, files that Kopia leaves out by default, 13 backups in a row with none removed, a change that keeps the same size and time, unsafe settings of 12 kinds, damaged data, the lock, crash leftovers, passphrase privacy, and a replaced program.

It replaces the earlier in-memory adapter that `./internal/engine` used to run the job contract. The engine qualification drill is unchanged.

## The gc-backup command

With `GC_TEST_KOPIA_BINARY` set, `go test ./internal/app` runs the whole command with made-up files: create, run, status, list, recover, recovery on another computer from a read-only drive, and every refusal. The USB drive is simulated. A drive on another computer is tested with the real `vouch` command, a new key for each run, and no answer, a refusal and a wrong key.

Observed December 22, 2026 on one Linux computer with a real USB drive, a scratch folder and made-up files: the drive was identified and an internal folder refused; a backup was made and restored with identical content; it was found and restored again with a new state folder; a run with the drive missing was refused and wrote nothing; and a run stopped part way was reported, after which the next one succeeded.

## Removing old backups

`go test -race ./internal/retention` uses a made-up repository. It covers a year of nightly backups, gaps, time zones, weeks across the new year, other jobs, leftovers, every reason to refuse, a changed plan, an interruption, and a loss during removal.

With `GC_TEST_KOPIA_BINARY` set, the tests of `./internal/kopia` and `./internal/app` also remove real snapshots of made-up files, restore both remaining backups afterwards, and check that nothing is removed when the newest backup is damaged.

Observed December 22, 2026 between two Linux computers, with a real USB drive reached through an SFTP network folder, made-up files, a scratch folder and a throwaway key: a repository was created; three backups succeeded; one was removed with `prune`; the last one was restored with identical content; and with `vouch` stopped, a backup was refused and a restore still worked. A backup of 3 MB took about two minutes. With the cache on the drive it had taken six to seven, which is why it now stays in memory.

Not covered: the freeing of space by Kopia's maintenance after a removal.

## Lighter checks and shorter pauses

`go test ./internal/fidelity` changes files in ways that keep their size and modification time, replaces them, and writes to one through memory mapping. It then checks that none of them is taken for unchanged. These tests skip themselves if the temporary folder is not on ext4, XFS or Btrfs, for example when `/tmp` is in memory; set `TMPDIR` to a folder on a disk.

With `GC_TEST_KOPIA_BINARY` set, `go test ./internal/kopia` damages new files, old files, the record and the folder listings of a repository, one after another. A lighter check must notice all but altered old files, a full check must notice those too, and both must notice old files that are gone.

Fault found with these tests on December 23, 2026: until then, a check could read from Kopia's cache and miss damage in the repository. The earlier damage tests always used an empty cache.

Measured on December 23, 2026 by reading 52,000 real files (10 GB) on one Linux computer, without making a backup: one pass over them took 68 seconds in full and 10 seconds when only touched files were read again. There are two such passes during a pause.

## Schedule and alerts

`go test ./internal/app` covers when a message is sent, repeated, held back or tried again, and has systemd itself check the written files if `systemd-analyze` is present.

Observed December 22, 2026 on one Linux computer with its real user scheduler and a real USB drive, a scratch folder, made-up files and units kept only in memory: the timer started a backup on time; a missing drive and a killed backup each sent one warning; an hourly check in between sent nothing; and the next good backup sent one all-clear.

Not covered: a missed night after the computer was off, weeks of unattended use, and a real message service.

## Several folders, and pausing apps

`go test -race ./internal/job` uses a made-up app that writes whenever it is not paused. It covers when the app is paused and resumed, every way a backup can end, the time limit, and the copy made before the pause. `./internal/app` covers a crash while paused, an app that does not start again, and several folders of which one fails.

Observed December 23, 2026 on one Linux computer with its real user scheduler and a real USB drive, a scratch folder and a made-up service that wrote to its folder 20 times a second: two backups succeeded with a pause of about two seconds each; after the backup was killed while the service was stopped, the service was running again within seconds; after a simulated power cut, the start-up step started it; and a restore gave an exact earlier state of the file it writes to.

Not covered: a real app, a real database, a real restart of the computer, and a long pause.
