# Changelogs

Internal document revision: rev.19. Last edited: 2026-12-26T11:57:45+00:00.
Unreleased: clean-slate original documentation and offline recovery-evidence and storage eligibility reference rules. No engine import, release or deployment.

Unreleased: opt-in RAM-backed synthetic Kopia backup, 100% content verification, wrong-password rejection and byte-identical restore; no operational integration.

Unreleased: native Go recovery assurance and destination eligibility rules, table-driven boundary/negative tests and CI checks.

Unreleased: official Kopia release-asset hash comparison, native Go synthetic engine adapter, exact tree restoration and pinned artifact-backed CI integration.

Unreleased: extended native Kopia fixture metadata and empty-directory verification, isolated invalid-format rejection, and pre-start cancellation regression test.

Unreleased: initial portable recovery evidence document encoding and detached standard Ed25519 verification with resource/freshness validation and negative tests.

Unreleased: secondary engine release hash comparison, reusable Restic and Rclone synthetic qualification, negative unqualified-binary guard, mandatory hosted integration checks.

Unreleased: engine-independent fidelity records that report what an engine may lose, repair extended attributes and access lists, and prove a restore; Kopia drill extended with missing data, damaged data, a killed backup and Recovery Passport creation.

Unreleased: versioned backup job contract with engine interface, explicit acceptance of losses, source-change detection, repeated drive and repository checks, and recovery that releases files only after they match; exercised with a fault-injecting engine and the pinned Kopia binary.

Unreleased: identification of enrolled USB backup drives from kernel and hardware facts, usable as the destination check of a backup job; one shared strict JSON reader.

Unreleased: signed, one-time confirmation of a backup drive by the computer that holds it, for computers that reach it through a network folder, including folders that show old contents.

Unreleased: Kopia repository adapter for backup jobs, with safe settings enforced, reviewed program only, private passphrase handling and no deletion. Backup jobs now fail if a snapshot holds less than the source; before this, files left out by an engine's ignore rules were noticed only during recovery.

Unreleased: development version of the `gc-backup` command, including recovery after the computer is lost. A wrong passphrase no longer breaks later runs or endangers other files beside Kopia's cache.

Unreleased: `gc-backup prune`, which shows which old backups are no longer needed and removes them only after confirmation of that exact plan. Backup runs still cannot delete anything. Records are now recognized before they are loaded, so files are never read into memory by mistake.

Unreleased: `gc-backup` can use a USB drive on another computer, which confirms it with the new `make-key` and `vouch` commands. Nothing is written or removed without that confirmation; restores do not depend on it. For such a drive, Kopia's cache stays in memory.

Unreleased: `gc-backup schedule` writes systemd files for nightly backups, an hourly check and `vouch`, without turning them on. `gc-backup alert` sends each problem once a day through a program of the owner's choice, and `status` warns if that stops working.

Unreleased: several folders in one settings file, each with its own history, and `pause` programs that stop an app only while its files are read. An app is started again after an error, a time limit, a killed backup or a restart. The documents in `docs/` now have the names that every GoreeCloud repository uses.

Unreleased: `full_check_days` lets a backup read back only what is new, with a full check every few days. The pause of an app is shorter, because its files are read once before it. **Fixed:** a check could read from Kopia's cache instead of the repository and so miss damage to older data; the cache is now emptied before every check.

Unreleased: a socket in a folder no longer stops its backup. Sockets hold no data; they are left out and counted. Named pipes and devices still need `accept`.

Unreleased: a check that fails is tried again, after one and after five minutes, so that a connection lost for a moment does not cost a finished backup. `run` and `status` say when that was needed.
