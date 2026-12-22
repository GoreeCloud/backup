# Security

Internal document revision: rev.2. Last edited: 2026-12-22T08:45:23+00:00.
No storage writer, credentials, network service or runtime authority is included. Reference observations and recovery evidence are not authenticated. Production requires trusted observation, identity/authorization, protected keys, bound resource identities, race-safe mount verification, separate retention roles, safe restore paths, isolation, revocation, audit and independent recovery. Fail closed. Never silently redirect payloads to local storage. No private service endpoints/defaults in public distributions. Never publish secrets, sensitive fixtures or logs. Report suspected exposure privately to the maintainer; do not post credentials in issues.

Recovery Passport uses Go standard-library Ed25519 verification over exact document bytes; external approved signer and independently trusted public key are prerequisites. This is not a new cryptographic protocol or a credential. No automatic key trust, production signing or identity/revocation integration. Do not put private identifiers, paths or secrets in documents; no authorization is derived from them.

A fidelity record lists file names and attribute values. Treat it as private data: keep it inside the encrypted backup and never log or publish it. Its checksum finds damage, not tampering. Repair works only through a handle on the restored folder, so a record or symlink cannot direct changes outside it.
