# Isolated engine recovery qualification

Internal document revision: rev.6. Last edited: 2026-12-14T17:53:39+00:00.

Run reference and guard tests: `python3 -m unittest discover -s tests -v`.

Optional Linux drill: `python3 tools/kopia_recovery_drill.py /path/to/qualified/kopia`. Requires Python 3.11+, findmnt, the exact pinned Linux binary digest and /dev/shm tmpfs. No existing repository path is accepted; generated synthetic credentials are used in a sanitized subprocess environment, separate recovery config and cache, no persisted credentials, no keyring. All data is synthetic; temporary fixture auto-cleaned. Tmpfs can be swapped by the operating system; never use private data. No root, production mounts, live services, or existing repositories required.

Observed 2026-12-14: Kopia 0.23.1 pinned revision, one snapshot, 3 files/4121 bytes verified, incorrect password rejected, separate readonly reconnect succeeded and restored content matched exactly. This establishes local engine behavior on one synthetic fixture, not independent physical recovery storage, full metadata fidelity, corruption detection, production integration or upstream dependency qualification. Installed binary hash matches existing local qualification record; official archive provenance not established here. CI runs reference and guard unit tests; the opt-in engine exercise requires the locally qualified binary.

Native Go domain tests: `go test -race -cover ./...` (requires cgo and a compatible C compiler); `go vet ./...`; `gofmt -l internal/recovery` must be empty. The module pins minimum Go 1.26.10; CI uses that exact version. No external Go dependencies.

Native adapter: set GC_TEST_KOPIA_BINARY to the verified Linux x64 executable and run `go test -count=1 -v ./internal/engine`. Requires executable tmpfs and findmnt. CI fetches the exact release archive, checks archive and executable hashes, and runs the integration test with race detection. Without the explicit binary the local integration test skips. VPS Go 1.27.5 native integration passed: 3 files, 4125 bytes, wrong password rejected, separate read-only recovery. No existing repository is accessed. Full metadata, corruption and interruption qualification remain outstanding.

Extended native fixture: three files (4125 bytes), three directories including an empty directory, varied permission modes, deterministic modification times, and exact tree membership. A separately configured read-only reconnect rejects the deliberately invalid format of the newly created disposable repository; no existing repository is modified. Pre-start cancellation must return no receipt and context.Canceled. This is format rejection, not arbitrary content corruption or in-flight cancellation qualification.

Recovery Passport domain tests cover valid detached signatures, tampering, incorrect and invalid keys, missing signature, wrong repository/snapshot, future and stale evidence, failed restores, oversized documents, malformed and noncanonical JSON, duplicate/unknown fields and unsupported versions. Tests generate ephemeral keys only. A verified signature authenticates an assertion, not the truth of a recovery result.

Secondary qualification: `python3 tools/secondary_engine_drill.py restic /path/to/pinned/restic` and equivalent rclone command. Linux executable tmpfs, pinned executable hashes, generated synthetic-only fixture and credentials, no existing storage or remotes accepted. Restic VPS and Rclone Home Server each restored/copied 3 files and 4122 bytes. CI exercises the pinned artifacts. Independent physical storage, real remote transfer, complete metadata and production operation are unqualified.
