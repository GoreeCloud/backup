# Security

Internal document revision: rev.7. Last edited: 2026-12-23T17:18:59+00:00.
This is a development version and not ready for real data. `gc-backup` writes encrypted backups to an enrolled drive and reads a passphrase from a private file. It has no network service, no user accounts and no connection to GoreeCloud Identity: whoever controls the account can back up, restore and remove. If something is missing or unclear, it stops, and never writes somewhere else instead. Public files hold no private addresses or defaults. Report a suspected exposure privately to the maintainer, and never put secrets in an issue.

Recovery Passport uses Go standard-library Ed25519 verification over exact document bytes; external approved signer and independently trusted public key are prerequisites. This is not a new cryptographic protocol or a credential. No automatic key trust, production signing or identity/revocation integration. Do not put private identifiers, paths or secrets in documents; no authorization is derived from them.

A fidelity record lists file names and attribute values. Treat it as private data: keep it inside the encrypted backup and never log or publish it. Its checksum finds damage, not tampering. Repair works only through a handle on the restored folder, so a record or symlink cannot direct changes outside it.

Drive statements use Go's standard Ed25519 with a fixed prefix, so a signature made for a drive statement means nothing elsewhere. The signing key belongs only on the computer that holds the drive, and is supplied by the caller. A statement is evidence about a drive. It never authorizes access, deletion or restore.

The Kopia adapter runs only the program with the reviewed SHA-256, passes the passphrase through the environment, and keeps Kopia's own error text in a private file because it may name files. Losing the passphrase loses the backups. Keep a copy away from the computers that are backed up.

Removing backups uses a separate connection type that backup jobs never receive. This separation is within one program: it prevents mistakes, not a compromised account that holds the passphrase. Independent copies remain necessary.

The `vouch` signing key is an unencrypted private file on the computer with the drive, readable only by its owner. It proves where a drive is and gives no access to backups. `gc-backup` refuses a key file that others can read and never overwrites one.

The programs for `alert` and `pause` run with the rights of the account. `gc-backup` runs one only if it belongs to that account or the administrator and nobody else can change it, without a shell, and drops its output.
