import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from tools.kopia_recovery_drill import drill, PIN
import hashlib

class DrillGuardTests(unittest.TestCase):
    def test_wrong_binary_rejected_before_invocation(self):
        with tempfile.TemporaryDirectory() as root:
            fake = Path(root) / "fake"
            fake.write_bytes(b"not kopia")
            with patch("subprocess.check_output") as invoke:
                with self.assertRaisesRegex(RuntimeError, "unqualified"):
                    drill(fake)
                invoke.assert_not_called()

    def test_non_tmpfs_rejected_before_repository_creation(self):
        with tempfile.TemporaryDirectory() as root:
            fake = Path(root) / "fake"
            fake.write_bytes(b"fixture")
            digest = hashlib.sha256(b"fixture").hexdigest()
            with patch("tools.kopia_recovery_drill.PIN", digest), patch("subprocess.check_output", return_value="ext4\n"), patch("subprocess.run") as invoke:
                with self.assertRaisesRegex(RuntimeError, "RAM-backed"):
                    drill(fake)
                invoke.assert_not_called()
