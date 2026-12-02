"""The launcher and contract stamp must both come from the SDK snapshot selected at build time."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest


class BuildTests(unittest.TestCase):
    def setUp(self):
        source = Path(__file__).resolve().parent
        self.work = Path(self.enterContext(TemporaryDirectory()))
        self.example = self.work / "author's notifier"
        self.example.mkdir()
        for name in ("build.py", "main.py", "runtime.py"):
            shutil.copyfile(source / name, self.example / name)
        self.sdk = self.work / "SDK snapshot"
        self.proto = self.sdk / "plugin/proto"
        self.proto.mkdir(parents=True)
        for name in ("provisioner.proto", "notifier.proto"):
            shutil.copyfile(source.parents[1] / "plugin/proto" / name, self.proto / name)
        self.contract = self.sdk / "plugin/contract.go"
        self.contract.write_text("package plugin\nconst ContractVersion = 73\n")
        self.launcher = self.example / "dist/notifier-python-example"
        self.stamp = self.example / "_generated/contract.py"

    def build(self):
        return subprocess.run(
            [sys.executable, "-B", str(self.example / "build.py"), "--sdk-root", str(self.sdk)],
            cwd=self.work, capture_output=True, text=True, timeout=30,
        )

    def test_launcher_reports_selected_contract_from_an_unrelated_directory(self):
        built = self.build()
        self.assertEqual(built.returncode, 0, built.stderr)
        result = subprocess.run(
            [str(self.launcher), "-rb-plugin-info"], cwd=self.sdk, env={"PATH": os.defpath},
            capture_output=True, text=True, timeout=10, check=True,
        )
        metadata = json.loads(result.stdout)
        self.assertEqual((metadata["kind"], metadata["name"], metadata["contract"]),
                         ("notifier", "python-example", 73))

    def test_missing_contract_refuses_to_generate_a_launcher(self):
        self.contract.write_text("package plugin\n")
        result = self.build()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot read ContractVersion", result.stderr)
        self.assertFalse(self.stamp.exists())
        self.assertFalse(self.launcher.exists())

    def test_failed_compilation_does_not_stamp_a_clean_build(self):
        (self.proto / "notifier.proto").write_text('syntax = "proto3";\nmessage Incomplete {\n')
        result = self.build()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("notifier.proto:", result.stderr)
        self.assertFalse(self.stamp.exists())
        self.assertFalse(self.launcher.exists())
