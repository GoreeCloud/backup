# GoreeCloud Backup

Internal document revision: rev.3. Last edited: 2026-12-14T17:42:10+00:00.

**Protect what matters. Recover on your terms.**

Independent, local-first backup, restoration, replication and disaster recovery platform. Development source only: no integrated operational backup engine, storage writer, deployment, or release is provided yet.

The initial offline planning module evaluates recovery evidence and storage admission inputs. It does not discover or authenticate storage, execute jobs, read backup data, or certify recovery. The dependency-free native Go package implements the same domain rules; Python remains a reference implementation. Neither authenticates storage or recovery observations.

Run tests: `python3 -m unittest discover -s tests -v` and `go test ./...` (Go 1.26.10 or compatible).

See [features](docs/FEATURES.md), [roadmap](docs/ROADMAP.md), [objectives](docs/OBJECTIVES.md), [architecture](ARCHITECTURE.md), [imports](IMPORTS.md), and [security](SECURITY.md).

An opt-in isolated Kopia qualification drill is documented in [testing](docs/TESTING.md).

Native Go now includes an opt-in, synthetic-only Kopia qualification adapter. It does not accept operator repositories, production credentials or storage paths. See [testing](docs/TESTING.md).
