# GoreeCloud Backup

Internal document revision: rev.5. Last edited: 2026-12-23T17:18:59+00:00.

**Protect what matters. Recover on your terms.**

Independent, local-first backup and recovery for a family's own computers. **Development version:** the `gc-backup` command makes, checks, restores and removes encrypted backups on a USB drive, but has been tested only with made-up files. There is no release.

Start with [the command](docs/COMMAND.md), then [several folders and pausing apps](docs/FOLDERS.md) and [schedule and alerts](docs/SCHEDULE.md).

Run tests: `python3 -m unittest discover -s tests -v` and `go test ./...` (Go 1.26.10 or compatible).

See [what works](docs/IMPLEMENTED%20FEATURES.md), [what is planned](docs/PLANNED%20FEATURES.md), [roadmap](docs/ROADMAP.md), [integrations](docs/INTEGRATIONS.md), [objectives](docs/COMPETITIVE-OBJECTIVES.md), [changes](docs/CHANGELOGS.md), [architecture](ARCHITECTURE.md), [imports](IMPORTS.md), and [security](SECURITY.md).

An opt-in isolated Kopia qualification drill is documented in [testing](docs/TESTING.md).
