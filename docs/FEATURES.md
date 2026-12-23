# Features

Internal document revision: rev.15. Last edited: 2026-12-22T19:25:18+00:00.
Implemented, locally testable reference logic: recovery-evidence classification (missing, failed, stale, verified), snapshot binding and supplied destination-observation eligibility. No actual recovery or mount attestation.
Planned: encrypted incremental/full snapshots, policy schedules, compression/deduplication, repository catalog and browsing, file/folder restoration, integrity checks, retention, local/NAS/S3/B2/WebDAV/other qualified storage, remote replication, bandwidth controls, import/export/migration, device agents, centralized jobs, audit, application-consistent database/container backup and system recovery.
Signature roadmap: Recovery Assurance (actual restore drills), Protection Mesh (workload coverage), Recovery Timeline, Resilience Vault (protected retention, independent copies), Application-Aware Recovery, Recovery Passport (portable authenticated manifest without plaintext credentials), Intelligent Protection (capacity and coverage alerts), local-first AI Recovery Assistant (redacted diagnostics, no autonomous destructive actions).
Original web/desktop/mobile clients and CLI/API: dashboard, policy editor, repository and storage explorers, recovery wizard, monitor, security and integrations; accessible honest states. The isolated test harness exercises an installed pinned Kopia binary; production orchestration and integration are not implemented.

Native Go implementation of recovery assurance and destination-observation eligibility, without external dependencies or storage I/O. CI includes formatting, vet, race-enabled tests and coverage; actual results are recorded in workflow runs.

Native Go synthetic-only Kopia qualification adapter: private staged digest-checked binary, encrypted snapshot, full content verification, negative password test, separate read-only reconnect and exact restored tree comparison. No production backup API or storage writer.

Native synthetic recovery now verifies Linux file and directory permission bits, modification timestamps, and empty directories; rejects invalid repository format and pre-canceled work. These checks do not qualify every metadata type, data-blob corruption, in-flight interruption or live storage.

Recovery Passport initial document codec and detached Ed25519 verification implemented. Resource binding, signature, schema and freshness checked against a caller-supplied trusted public key. No production key custody, signer enrollment, actual engine receipt integration or authorization is implemented.

Secondary engine synthetic qualification harness: Restic encrypted snapshot, full data check, wrong-password rejection, fresh-cache restore; Rclone non-destructive local copy, download check, exact content and modified-destination rejection. Neither is a native production adapter or qualified remote backend.

Fidelity record (`internal/fidelity`, Linux): an engine-independent description of a file tree, with hazard reporting, attribute and access-list repair, and exact comparison after a restore. See [testing](TESTING.md) for what Kopia loses without it. Not yet connected to a production backup job.

A complete, successful Kopia qualification receipt can now be turned into a Recovery Passport. An incomplete receipt is refused. Signing still needs an approved external signer.

Backup job contract (`internal/job`, Linux): versioned job documents, an engine interface, refusal before writing, change detection, verified completion and proven recovery. See [jobs](JOBS.md).

Drive identification (`internal/drive`, Linux): recognizes an enrolled USB drive by file system and hardware identity, and rejects unplugged, swapped, copied, internal and read-only destinations. See [drives](DRIVES.md).

Vouching for a drive on another computer (`internal/vouch`, Linux): a one-time question placed in the network folder and a signed answer from the computer that holds the drive. See [drives](DRIVES.md). `gc-backup make-key` and `gc-backup vouch` provide the computer with the drive.

Kopia repository adapter (`internal/kopia`, Linux x64): creates and uses lasting encrypted repositories for backup jobs, refuses settings that could lose data, and gives backup jobs no way to delete a backup. See [Kopia repositories](KOPIA.md). Tested with synthetic data only.

`gc-backup` command (Linux x64, development version): create, run, status, list and recover for a USB drive on the same computer, or on another one that confirms it. See [the command](COMMAND.md). Tested with made-up files only.

Removing old backups (`internal/retention` and `gc-backup prune`, development version): a plan is shown first, and only that exact plan can be carried out, after the newest backup is read back in full. See [removing old backups](RETENTION.md). Tested with made-up files only.

Schedule and alerts (`gc-backup schedule` and `gc-backup alert`, development version): files for a nightly backup by systemd, and messages about problems through a program of the owner's choice. See [schedule and alerts](SCHEDULE.md). Tested with made-up files only.
