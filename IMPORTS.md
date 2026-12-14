# Candidate provenance — no upstream source admitted

Internal document revision: rev.3. Last edited: 2026-12-14T17:53:39+00:00.
- Restic v0.20.0: https://github.com/restic/restic/tree/9c88ff768f10c192dc6a87619a65a16374080e33 — BSD-2-Clause candidate; repository compatibility and recovery.
- Kopia v0.23.1: https://github.com/kopia/kopia/tree/72ec08fd8edb86c67ed27099bf1b955e1f308ffa — Apache-2.0 candidate; snapshots, deduplication, encryption, compression and maintenance.
- Rclone v1.76.1: https://github.com/rclone/rclone/tree/90b51bb9bccc1df9ab0edb9524b30345315ab00b — MIT candidate; storage backends and transfers.
Before source admission: exact license and notices, dependencies and advisories, selected/excluded paths, source hashes, isolated build/tests, recovery/authorization preservation and update strategy. Exclude upstream UIs, redundant services and unneeded assets; retain essential correctness/security tests, screen fixtures and generated artifacts for secrets. Do not publish unknown rights or confidential material. No upstream code in this baseline.

Exact pinned root license metadata and go.mod headers inspected: Restic BSD-2-Clause, Go 1.26.10; Kopia Apache-2.0, Go 1.25.8/toolchain 1.25.11; Rclone MIT (COPYING), Go 1.26.0. License metadata is not a full source/notice audit. Compatible toolchain qualification is required.

Installed Kopia binary v0.23.1, revision 72ec08fd8edb86c67ed27099bf1b955e1f308ffa, SHA-256 e306c3d48b47756912928738241baffe68d1a8a16ab804ab3fbabd725a61df7f: isolated synthetic backup and read-only reconnect/restore exercised. This is binary qualification evidence, not source admission or proof of upstream release artifact provenance.

Kopia official GitHub v0.23.1 Linux x64 archive SHA-256: 416d0f84a3dbb321a8b2d8f0997b1a0a6e915babe79ee76fa6e4d2bd1e1c5178. Release checksums.txt SHA-256: ec1089c8309867fb729b981ee77f6ebf57adb154a8094f841c2848ec8e41fb01. Both match release asset metadata and the checksum entry matches the archive. Archive executable matches the enrolled binary exactly. This establishes release-asset consistency, not independent signature trust or source-build reproducibility. License member observed; complete dependency rights and advisory audit outstanding.

Secondary release-asset consistency: Restic v0.20.0 Linux amd64 archive 0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7, checksum file 57850f4ec5257e288388f708c9866eea83f9d8a91f103f48408be63af1a709f3, executable c109579d3a1a4d26094bef5400ac5645fceb1043414c05f51b8fb48272001c72. Rclone v1.76.1 Linux amd64 archive 76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31, checksum file b696a9be533b6e60112674b04b6e913c82dcd92842bc46e7e215c0cf7b1cb791, executable 61cf690cecc327eb3d9cfa0fcb2555f1a068c580ab59ae2bbd87f15ddd9c2192. Archive and checksum file hashes match GitHub metadata, and checksum entries match archives. Publisher-signature trust, source admission, dependency rights and advisory closure remain outstanding.
