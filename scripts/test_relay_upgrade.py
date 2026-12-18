"""No systemd, signals, network or installed service needed."""
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import relay_upgrade as deploy


class UpgradeTest(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.live = Path(root.name) / "relay"
        self.new = Path(root.name) / "new"
        self.live.write_bytes(b"original")
        self.new.write_bytes(b"candidate")
        self.args = self.new, deploy.digest(self.new), deploy.digest(self.live)
        self.enterContext(patch.object(deploy, "LIVE", self.live))

    def test_checksum_rejected_without_change(self):
        with self.assertRaises(RuntimeError):
            deploy.upgrade(self.new, "wrong", self.args[2])
        self.assertEqual(self.live.read_bytes(), b"original")

    @patch("relay_upgrade.verify", return_value=3)
    @patch("relay_upgrade.restart")
    @patch("relay_upgrade.wait_ready")
    def test_success(self, ready, restart, _):
        deploy.upgrade(*self.args)
        self.assertEqual(self.live.read_bytes(), b"candidate")
        self.assertEqual(next(self.live.parent.glob("relay.rollback-*")).read_bytes(), b"original")
        ready.assert_called_once()
        restart.assert_called_once()

    @patch("relay_upgrade.verify", return_value=3)
    @patch("relay_upgrade.restart")
    @patch("relay_upgrade.main_pid", return_value=4)
    @patch("relay_upgrade.same_image", return_value=True)
    @patch("relay_upgrade.wait_ready", side_effect=[TimeoutError(), None])
    def test_health_failure_restores_original(self, ready, image, pid, restart, verify):
        with self.assertRaises(TimeoutError):
            deploy.upgrade(*self.args)
        self.assertEqual(self.live.read_bytes(), b"original")
        self.assertEqual(ready.call_count, 2)
        self.assertEqual(restart.call_count, 2)
