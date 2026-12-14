import unittest
from dataclasses import replace
from datetime import datetime, timedelta, timezone
from core.recovery import Assurance, Evidence, DestinationObservation, assess, destination_eligible

class RecoveryTests(unittest.TestCase):
    def setUp(self):
        self.now = datetime(2026, 1, 1, tzinfo=timezone.utc)
        self.age = timedelta(days=1)
        self.e = Evidence("s1", "s1", True, True, self.now)
    def test_verified(self):
        self.assertEqual(assess("s1", self.e, self.now, self.age), Assurance.VERIFIED)
    def test_missing(self):
        self.assertEqual(assess("s1", None, self.now, self.age), Assurance.UNVERIFIED)
    def test_other_snapshot(self):
        self.assertEqual(assess("s2", self.e, self.now, self.age), Assurance.UNVERIFIED)
    def test_restore_failure(self):
        self.assertEqual(assess("s1", replace(self.e, restore_passed=False), self.now, self.age), Assurance.FAILED)
    def test_wrong_restored_snapshot(self):
        self.assertEqual(assess("s1", replace(self.e, restored_snapshot_id="s2"), self.now, self.age), Assurance.FAILED)
    def test_integrity_failure(self):
        self.assertEqual(assess("s1", replace(self.e, integrity_passed=False), self.now, self.age), Assurance.FAILED)
    def test_stale(self):
        self.assertEqual(assess("s1", self.e, self.now + timedelta(days=2), self.age), Assurance.STALE)
    def test_future(self):
        self.assertEqual(assess("s1", replace(self.e, verified_at=self.now+self.age), self.now, self.age), Assurance.UNVERIFIED)
    def test_naive(self):
        self.assertEqual(assess("s1", replace(self.e, verified_at=self.now.replace(tzinfo=None)), self.now, self.age), Assurance.UNVERIFIED)
    def test_bad_policy(self):
        with self.assertRaises(ValueError):
            assess("s1", self.e, self.now, timedelta(0))
    def test_destination(self):
        d = DestinationObservation("external-1","external-1",True,True,True)
        self.assertTrue(destination_eligible(d))
        for bad in (replace(d, observed_id=None), replace(d, observed_id="wrong"), replace(d, mounted=False), replace(d, external=False), replace(d, writable=False), replace(d, expected_id="", observed_id="")):
            with self.subTest(bad=bad):
                self.assertFalse(destination_eligible(bad))
