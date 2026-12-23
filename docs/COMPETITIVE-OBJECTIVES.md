# Competitive objectives

Internal document revision: rev.1. Last edited: 2026-12-23T17:18:59+00:00.

Protect personal and family data with independent, self-hosted software and a recovery that anyone in the family can carry out.

**Nothing here is a measured comparison.** Restic and Kopia were only checked for basic behavior, see [testing](TESTING.md). BorgBackup, Duplicati and Time Machine have not been tested.

| Goal | Where it stands |
| --- | --- |
| A backup never reports success unless all data was read back | Done for USB drives |
| Nothing is left out in silence | Done. By default, Kopia obeys ignore files, skips cache folders and drops extended attributes, each without an error |
| Never write to the wrong disk when the drive is missing | Done, also for a drive on another computer |
| Nothing is deleted without a plan that was shown | Done |
| Recovery without the lost computer or any server | Done for the command; no graphical app |
| Anyone in the family can restore a file | Not started; needs an app |
| Copies in several places, one of them offline | Not started |
| Speed and size | Not measured against others |

Acceptance for every engine and storage: an identical restore of made-up data; rejection of a missing or wrong destination; no silent fallback; recovery without a central service; visible partial failure; no deletion without authority; separate recovery secrets. No claim about speed or coverage without a measurement.
