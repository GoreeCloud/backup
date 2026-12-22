# Security

Internal document revision: rev.6. Last edited: 2026-12-22T18:01:02+00:00.
No storage writer, credentials, network service or runtime authority is included. Reference observations and recovery evidence are not authenticated. Production requires trusted observation, identity/authorization, protected keys, bound resource identities, race-safe mount verification, separate retention roles, safe restore paths, isolation, revocation, audit and independent recovery. Fail closed. Never silently redirect payloads to local storage. No private service endpoints/defaults in public distributions. Never publish secrets, sensitive fixtures or logs. Report suspected exposure privately to the maintainer; do not post credentials in issues.

Recovery Passport uses Go standard-library Ed25519 verification over exact document bytes; external approved signer and independently trusted public key are prerequisites. This is not a new cryptographic protocol or a credential. No automatic key trust, production signing or identity/revocation integration. Do not put private identifiers, paths or secrets in documents; no authorization is derived from them.

A fidelity record lists file names and attribute values. Treat it as private data: keep it inside the encrypted backup and never log or publish it. Its checksum finds damage, not tampering. Repair works only through a handle on the restored folder, so a record or symlink cannot direct changes outside it.

Drive statements use Go's standard Ed25519 with a fixed prefix, so a signature made for a drive statement means nothing elsewhere. The signing key belongs only on the computer that holds the drive, and is supplied by the caller. A statement is evidence about a drive. It never authorizes access, deletion or restore.

The Kopia adapter runs only the program with the reviewed SHA-256, passes the passphrase through the environment, and keeps Kopia's own error text in a private file because it may name files. Losing the passphrase loses the backups. Keep a copy away from the computers that are backed up.

Removing backups uses a separate connection type that backup jobs never receive. This separation is within one program: it prevents mistakes, not a compromised account that holds the passphrase. Independent copies remain necessary.

The `vouch` signing key is an unencrypted private file on the computer with the drive, readable only by its owner. It proves where a drive is and gives no access to backups. `gc-backup` refuses a key file that others can read and never overwrites one.
