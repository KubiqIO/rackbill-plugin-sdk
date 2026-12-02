"""Process startup, protocol negotiation and shutdown of the installed example."""

import asyncio
import json
import os
from pathlib import Path
import signal
import subprocess
import unittest


LAUNCHER = Path(__file__).resolve().parent / "dist/notifier-python-example"


class StartupTests(unittest.TestCase):
    def run_plugin(self, *args, **env):
        return subprocess.run(
            [str(LAUNCHER), *args], cwd="/tmp", env={"PATH": os.defpath, **env},
            capture_output=True, text=True, timeout=10,
        )

    def test_extra_metadata_arguments_do_not_start_a_plugin_or_publish_info(self):
        result = self.run_plugin("-rb-plugin-info", "unexpected")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn("usage:", result.stderr)

    def test_cookie_is_required(self):
        for env in ({}, {"RACKBILL_PLUGIN": "wrong"}):
            with self.subTest(env=env):
                result = self.run_plugin(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.stdout, "")
                self.assertIn("Let RackBill start it", result.stderr)

    def test_incompatible_protocol(self):
        result = self.run_plugin(
            RACKBILL_PLUGIN="rackbill-gateway-v1", PLUGIN_PROTOCOL_VERSIONS="2,3",
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn("protocol version 1", result.stderr)

    def test_bad_certificate_does_not_fall_back_to_plaintext(self):
        result = self.run_plugin(
            RACKBILL_PLUGIN="rackbill-gateway-v1", PLUGIN_CLIENT_CERT="invalid certificate",
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")

    def test_log_level_metadata_and_safe_fields(self):
        from contextlib import redirect_stderr
        from io import StringIO
        from unittest.mock import AsyncMock, Mock, patch

        from main import ExampleNotifier, notifier

        stream = Mock()
        stream.metadata = {"rackbill-log-level": "debug"}
        request = notifier.SendRequest(
            channel="email", to="private@example.test", subject="private subject",
            body="private body", html_body="private HTML", config={"password": "private password"},
        )
        stream.recv_message = AsyncMock(return_value=request)
        stream.send_message = AsyncMock()
        with patch.dict(os.environ, {"RACKBILL_LOG_LEVEL": "error"}), redirect_stderr(StringIO()) as stderr:
            asyncio.run(ExampleNotifier().Send(stream))
            record = json.loads(stderr.getvalue())
            self.assertEqual(record["@level"], "debug")
            self.assertEqual(record["channel"], "email")
            self.assertNotIn("private", stderr.getvalue())

        stream.metadata = {"rackbill-log-level": "error"}
        with patch.dict(os.environ, {"RACKBILL_LOG_LEVEL": "debug"}), redirect_stderr(StringIO()) as stderr:
            asyncio.run(ExampleNotifier().Send(stream))
            self.assertEqual(stderr.getvalue(), "")


class ProcessLifecycleTests(unittest.IsolatedAsyncioTestCase):
    async def test_negotiates_a_shared_version_and_stops_on_host_signals(self):
        env = {
            "PATH": os.defpath,
            "RACKBILL_PLUGIN": "rackbill-gateway-v1",
            "PLUGIN_PROTOCOL_VERSIONS": "3,1,2",
        }
        for sig in (signal.SIGINT, signal.SIGTERM):
            with self.subTest(signal=sig.name):
                child = await asyncio.create_subprocess_exec(
                    str(LAUNCHER), cwd="/tmp", env=env,
                    stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
                )
                try:
                    handshake = await asyncio.wait_for(child.stdout.readline(), timeout=10)
                    if not handshake:
                        _, stderr = await asyncio.wait_for(child.communicate(), timeout=10)
                        self.fail(f"plugin exited before the handshake: {stderr.decode(errors='replace')}")
                    self.assertRegex(handshake, rb"^1\|1\|tcp\|127\.0\.0\.1:[1-9][0-9]*\|grpc\|\n$")
                    child.send_signal(sig)
                    stdout, stderr = await asyncio.wait_for(child.communicate(), timeout=10)
                    self.assertEqual(child.returncode, 0, stderr)
                    self.assertEqual(stdout, b"")
                finally:
                    if child.returncode is None:
                        child.kill()
                        await asyncio.wait_for(child.communicate(), timeout=10)


if __name__ == "__main__":
    unittest.main()
