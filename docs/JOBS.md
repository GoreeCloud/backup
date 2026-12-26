# Backup job contract

Internal document revision: rev.10. Last edited: 2026-12-26T11:57:45+00:00.

`internal/job` (Linux) defines what a backup must prove before it reports success, and what a recovery must prove before its files may be used. [gc-backup](COMMAND.md) uses it. The engine adapter is described in [Kopia repositories](KOPIA.md).

## A backup succeeds only if

1. The job document is valid. Unknown settings are an error, not a warning.
2. The staging folder is private and in memory, because records name files.
3. The attached drive is the one the job names. It is mounted, external and writable.
4. The repository on it is the one the job names.
5. Everything the engine might lose is on the job's `accept` list. Hard links, special files (named pipes and devices) and unsupported attributes can be accepted. Sockets need no consent: they hold no data, and programs make new ones when they start. They are left out, and the result says how many. File names that are not valid UTF-8 cannot, because Kopia can merge two such files into one.
6. The source is identical before and after the engine reads it. If it changed, the job tries again up to `attempts` times.
7. The snapshot holds as many files, bytes, folders and links as the source. An engine may skip files because of an ignore rule and still report success.
8. The engine reads back and checks all data of both snapshots, from the repository and not from a cache. With a lighter check, it reads only what is new; see below.
9. The drive and repository are still the right ones, checked again before the record is written and at the end.

Steps 1 to 5 happen before anything is written.

Each run makes two snapshots: the files, then a record that describes them. The record is made last, so a run without one never finished. Recovery starts from the record snapshot.

## Lighter check

Reading back everything takes hours for a large backup over a network. A job may therefore name an earlier good backup of the same source. Then it reads back:

- every file whose contents that backup does not have;
- every folder listing, and the record.

For all other files, it only confirms that their data is still present. **Data that was altered or damaged after it was first read back is not noticed this way.** Only a full check finds that, so the result says when the last one was. If new files cannot be told apart, the job does a full check instead.

## If a check fails

A drive behind a network can be gone for a moment. `gc-backup` therefore checks up to three times, one and then five minutes apart. Every check starts from the beginning, so one that passes proves as much as if it had been the first. `run` and `status` say how many failed before, because a drive or connection that fails often needs attention. If the last one fails too, the backup has failed.

Nothing else is tried again: a connection that is lost while data is written still ends the backup.

## Reading a source while its app is paused

A pause should be short, so the source is read once before it. During the pause, a file is only read again if it was touched since. This is decided by its change time, which the kernel sets and programs cannot choose, and not by its size and modification time, which can stay the same. Files that changed within two seconds before the reading, or that belong to a file system other than ext4, XFS or Btrfs, are always read again. Changes made through memory mapping are written out first, because the kernel would otherwise not record their time.

The engine still reads every file during the pause. Without a pause, nothing is skipped: the source is read in full before and after.

## Outcomes

| State | Meaning |
| --- | --- |
| `succeeded` | Every check passed |
| `refused` | A rule stopped the job; nothing was written |
| `failed` | Something was attempted; do not rely on it |
| `canceled` | Stopped on request |

A result gives a fixed reason code, counts and opaque identifiers, never paths or file names. Snapshots that a run cannot vouch for are listed as `unfinished`. The job never deletes them. That is done separately; see [removing old backups](RETENTION.md).

## Recovery

Files are restored to `<target>.unproven`, repaired, and compared with the record. Only a complete match is renamed to the target. An existing target is refused. After a failure the unproven copy stays, because it may be the only one; it holds private files, so remove it when it is no longer needed. Accepted losses are reported again, and such a recovery cannot become a Recovery Passport, because passport version 1 has no field to state them.

## The caller must still

- hold a lock, so two runs never use one repository at once;
- supply a way to pause what writes to the source, or pause it first; a detected change is an error, not a consistent copy. With a `Pauser`, the job pauses only while it reads, ends the attempt after `MaxPause`, and always resumes;
- supply an observer that identifies the real device. [Drive identification](DRIVES.md) does this for USB drives on the same computer, and for a network folder when the computer with the drive vouches for it;
- leave room in memory for the record of a large tree;
- treat file ownership as not covered.

Without a pause, the source is read three times: once by the engine and twice for the record. That is the price of proving that it did not change.

## Job document

```json
{"version": 1, "job_id": "example-job", "destination_id": "example-drive", "repository_id": "example-repository", "max_seconds": 14400, "attempts": 2, "accept": ["hard-link"]}
```
