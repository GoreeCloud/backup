# GoreeCloud Backup

Internal document revision: rev.4. Last edited: 2026-12-22T12:18:57+00:00.

**Protect what matters. Recover on your terms.**

Independent, local-first backup, restoration, replication and disaster recovery platform. Development source only: no integrated operational backup engine, storage writer, deployment, or release is provided yet.

The initial offline planning module evaluates recovery evidence and storage admission inputs. It does not discover or authenticate storage, execute jobs, read backup data, or certify recovery. The dependency-free native Go package implements the same domain rules; Python remains a reference implementation. Neither authenticates storage or recovery observations.

Run tests: `python3 -m unittest discover -s tests -v` and `go test ./...` (Go 1.26.10 or compatible).

See [features](docs/FEATURES.md), [roadmap](docs/ROADMAP.md), [objectives](docs/OBJECTIVES.md), [architecture](ARCHITECTURE.md), [imports](IMPORTS.md), and [security](SECURITY.md).

An opt-in isolated Kopia qualification drill is documented in [testing](docs/TESTING.md).

Native Go now includes an opt-in, synthetic-only Kopia qualification adapter. It does not accept operator repositories, production credentials or storage paths. See [testing](docs/TESTING.md).

A development version of the `gc-backup` command can make and restore encrypted backups on a USB drive. It has been tested only with made-up files. See [the command](docs/COMMAND.md).
