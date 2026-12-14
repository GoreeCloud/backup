"""Pure, offline reference rules; no I/O, job execution, or storage authority."""
from dataclasses import dataclass
from datetime import datetime, timedelta
from enum import Enum

class Assurance(str, Enum):
    UNVERIFIED = "unverified"
    FAILED = "failed"
    STALE = "stale"
    VERIFIED = "verified"

@dataclass(frozen=True)
class Evidence:
    snapshot_id: str
    restored_snapshot_id: str
    integrity_passed: bool
    restore_passed: bool
    verified_at: datetime

def assess(snapshot_id: str, evidence: Evidence | None, now: datetime,
           max_age: timedelta) -> Assurance:
    if not snapshot_id or now.utcoffset() is None or max_age <= timedelta(0):
        raise ValueError("snapshot, aware timestamp and positive maximum age required")
    if evidence is None or evidence.snapshot_id != snapshot_id:
        return Assurance.UNVERIFIED
    if evidence.verified_at.utcoffset() is None or evidence.verified_at > now:
        return Assurance.UNVERIFIED
    if (evidence.integrity_passed is not True or evidence.restore_passed is not True
            or evidence.restored_snapshot_id != snapshot_id):
        return Assurance.FAILED
    if now - evidence.verified_at > max_age:
        return Assurance.STALE
    return Assurance.VERIFIED

@dataclass(frozen=True)
class DestinationObservation:
    expected_id: str
    observed_id: str | None
    mounted: bool
    external: bool
    writable: bool

def destination_eligible(observation: DestinationObservation) -> bool:
    """Evaluate supplied observations only. Never authorizes actual storage writes."""
    return (bool(observation.expected_id)
            and observation.expected_id == observation.observed_id
            and observation.mounted is True
            and observation.external is True
            and observation.writable is True)
