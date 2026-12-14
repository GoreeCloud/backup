import pathlib
import tempfile
import unittest
from unittest.mock import patch
from tools.secondary_engine_drill import drill

class SecondaryGuardTests(unittest.TestCase):
    def test_reject_unqualified_binary(self):
        with tempfile.TemporaryDirectory() as root:
            f = pathlib.Path(root)/"fake"
            f.write_bytes(b"not an engine")
            for engine in ("restic", "rclone"):
                with self.subTest(engine=engine), patch("subprocess.check_output") as probe:
                    with self.assertRaisesRegex(RuntimeError, "unqualified"):
                        drill(engine, f)
                    probe.assert_not_called()
