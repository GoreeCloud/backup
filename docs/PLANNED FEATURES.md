# Planned features

Internal document revision: rev.3. Last edited: 2026-12-26T11:57:45+00:00.

None of this exists yet. [Implemented features](IMPLEMENTED%20FEATURES.md) lists what does. The order is in the [roadmap](ROADMAP.md).

| Priority | Feature | Done when |
| --- | --- | --- |
| High | Trial with real data | The founder approves it; a full restore of each kind of data matches; the interim backups keep running until then |
| High | Second copy somewhere else | Losing the drive and the computer together loses nothing; a restore from the second copy matches |
| High | Restore drills | A restore runs by itself and reports its result |
| High | Recovery Passport from the command | A signed document proves a restore without naming files |
| Normal | Retry after a failure | A drive that is missing at the start, or while data is written, does not cost a night. The check at the end is already tried again |
| Normal | Messages through GoreeCloud Notify | Notify runs, and an alert arrives on a phone |
| Normal | Databases without stopping them | A dump of each supported database restores and passes its own check |
| Normal | More kinds of storage | Each passes the same tests as a USB drive |
| Normal | Apps for web, desktop and phone | They meet GoreeCloud UI and accessibility rules |
| Low | Optional local AI help | It explains problems, never sees private data unasked, never deletes, and nothing depends on it |

**Signature:** Recovery Assurance (real restore drills), Recovery Passport, Protection Mesh (which things have no backup), Recovery Timeline, Resilience Vault (copies that cannot be deleted early).
**Advanced:** consistent backups of apps and databases, several copies, moving to another storage.
**Intelligent:** warnings about growing size, missing coverage and unusual change.
**AI:** the optional help above.
