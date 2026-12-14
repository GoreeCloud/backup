# Roadmap
1. High: qualify minimal Kopia snapshot, Restic compatibility and Rclone storage/transfer source with immutable pins, rights, dependency closure, advisories, retained upstream tests, isolated reproducible build and synthetic restore.
2. High: Go core, versioned API, replaceable adapters, job state and authorization, independent storage identity attestation, safe cancellation and retention. No unqualified writes.
3. High: encrypted snapshot/restore, integrity and scheduled jobs; prove byte equality, reject missing/wrong storage, no silent fallback, recover without central server.
4. Normal: original accessible web/native clients and CLI, monitoring, device enrollment, repository explorer and recovery wizard.
5. High: independent replicas, protected retention, actual restore drills, Recovery Passport, application-aware consistency and recovery dependency order.
6. Normal: Protection Mesh, Recovery Timeline, capacity/coverage diagnostics, redacted local-first AI; compare Borg, rsync, Zstandard, Btrfs/ZFS, Velero, pgBackRest, disk imaging and SQLite against actual needs; avoid redundant imports.
7. High: qualify six MIPS contracts, privacy/security, dependency/advisory review, CI, platform tests, reproducibility, independent install, rollback and lifecycle gates. No release/deployment until qualified.
