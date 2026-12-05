import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch

import release
import yaml


class ReleaseTests(unittest.TestCase):
    revision = "a" * 40

    def test_agent_uses_private_api_loopback(self):
        release_config = yaml.safe_load((release.ROOT / "deploy/compose.release.yaml").read_text(encoding="utf-8"))
        agent = release_config["services"]["agent"]
        self.assertEqual(agent["network_mode"], "service:api")
        self.assertNotIn("ports", agent)
        self.assertEqual(agent["command"][agent["command"].index("--host") + 1], "127.0.0.1")
        self.assertEqual(agent["environment"]["GO_TOOLS_BASE_URL"], "http://127.0.0.1:8080")
        self.assertEqual(release_config["services"]["api"]["environment"]["AGENT_BASE_URL"], "http://127.0.0.1:8000")

    @patch.object(release.subprocess, "run")
    @patch.object(release, "image_revision")
    def test_rollback_checks_schema_without_migrations(self, inspect, run):
        inspect.return_value = self.revision
        release.deploy(self.revision, Path("rehearsal.env"), "rehearsal", 2, False)
        commands = [call.args[0] for call in run.call_args_list]
        self.assertEqual(len(commands), 3)
        self.assertIn("-check-schema", commands[1])
        self.assertIn("worker=2", commands[2])
        self.assertTrue(all("-migrate-only" not in command for command in commands))
        self.assertTrue(all(call.kwargs["env"]["RELEASE_REVISION"] == self.revision for call in run.call_args_list))

    @patch.object(release.subprocess, "run")
    @patch.object(release, "image_revision")
    def test_schema_mismatch_does_not_replace_running_services(self, inspect, run):
        inspect.return_value = self.revision
        run.side_effect = [None, None, subprocess.CalledProcessError(1, "check-schema")]
        with self.assertRaises(subprocess.CalledProcessError):
            release.deploy(self.revision, Path("rehearsal.env"), "rehearsal", 1, True)
        commands = [call.args[0] for call in run.call_args_list]
        self.assertEqual(len(commands), 3)
        self.assertIn("-migrate-only", commands[1])
        self.assertIn("-check-schema", commands[2])

    @patch.object(release.subprocess, "run")
    @patch.object(release, "image_revision", return_value=None)
    def test_missing_image_stops_before_touching_environment(self, inspect, run):
        with self.assertRaisesRegex(ValueError, "missing"):
            release.deploy(self.revision, Path("rehearsal.env"), "rehearsal", 1, False)
        run.assert_not_called()
