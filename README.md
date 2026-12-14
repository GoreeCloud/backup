# GoreeCloud Backup

**Protect everything. Recover anywhere. Retain control.**

Independent, local-first backup, restoration, replication and disaster recovery platform. Development source only: no operational backup engine, storage writer, deployment, or release is provided yet.

The initial offline planning module evaluates recovery evidence and storage admission inputs. It does not discover or authenticate storage, execute jobs, read backup data, or certify recovery. Go remains the intended backend language; the dependency-free Python module is a reference implementation for domain contracts.

Run tests: `python3 -m unittest discover -s tests -v`.

See [features](docs/FEATURES.md), [roadmap](docs/ROADMAP.md), [objectives](docs/OBJECTIVES.md), [architecture](ARCHITECTURE.md), [imports](IMPORTS.md), and [security](SECURITY.md).
