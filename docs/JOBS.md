# Backup job contract

Internal document revision: rev.7. Last edited: 2026-12-23T17:18:59+00:00.

`internal/job` (Linux) defines what a backup must prove before it reports success, and what a recovery must prove before its files may be used. [gc-backup](COMMAND.md) uses it. The engine adapter is described in [Kopia repositories](KOPIA.md).

## A backup succeeds only if

1. The job document is valid. Unknown settings are an error, not a warning.
2. The staging folder is private and in memory, because records name files.
3. The attached drive is the one the job names. It is mounted, external and writable.
4. The repository on it is the one the job names.
5. Everything the engine might lose is on the job's `accept` list. Hard links, special files and unsupported attributes can be accepted. File names that are not valid UTF-8 cannot, because Kopia can merge two such files into one.
6. The source is identical before and after the engine reads it. If it changed, the job tries again up to `attempts` times. Nothing else is retried.
7. The snapshot holds as many files, bytes, folders and links as the source. An engine may skip files because of an ignore rule and still report success.
8. The engine reads back and checks all data of both snapshots.
9. The drive and repository are still the right ones, checked again before the record is written and at the end.

Steps 1 to 5 happen before anything is written.

Each run makes two snapshots: the files, then a record that describes them. The record is made last, so a run without one never finished. Recovery starts from the record snapshot.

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

The source is read three times: once by the engine and twice for the record. That is the price of proving it did not change, and it has not been measured on large trees.

## Job document

```json
{"version": 1, "job_id": "example-job", "destination_id": "example-drive", "repository_id": "example-repository", "max_seconds": 14400, "attempts": 2, "accept": ["hard-link"]}
```
