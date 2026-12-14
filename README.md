# GoreeCloud Backup

Internal document revision: rev.1. Last edited: 2026-12-14T17:32:53Z.

**Protect what matters. Recover on your terms.**

Independent, local-first backup, restoration, replication and disaster recovery platform. Development source only: no integrated operational backup engine, storage writer, deployment, or release is provided yet.

The initial offline planning module evaluates recovery evidence and storage admission inputs. It does not discover or authenticate storage, execute jobs, read backup data, or certify recovery. Go remains the intended backend language; the dependency-free Python module is a reference implementation for domain contracts.

Run tests: `python3 -m unittest discover -s tests -v`.

See [features](docs/FEATURES.md), [roadmap](docs/ROADMAP.md), [objectives](docs/OBJECTIVES.md), [architecture](ARCHITECTURE.md), [imports](IMPORTS.md), and [security](SECURITY.md).

An opt-in isolated Kopia qualification drill is documented in [testing](docs/TESTING.md).
