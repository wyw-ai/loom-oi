"""Archive validation and native target checks, without network or toolchain downloads."""
import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import yaml

from ci import registry_native as native


class RegistryNativeTest(unittest.TestCase):
    commit = "a" * 40

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def archive(self, platform, *, remove=None, corrupt=False):
        out = self.root / "test"
        node = "runtime/node.exe" if platform == "windows" else "runtime/node"
        lock = dict(source_commit=self.commit, platform=platform, arch="x64",
                    node_sha256=hashlib.sha256(b"node").hexdigest())
        files = {node: b"node", "worker/main.cjs": b"main", "app.yaml": b"manifest",
                 "LICENSES/Node-LICENSE": b"node", "LICENSES/Chromium-credits.html": b"credits",
                 "LICENSES/Chromium-terms.html": b"terms", "release-lock.json": json.dumps(lock).encode()}
        if remove:
            del files[remove]
        files["checksums.txt"] = "".join(hashlib.sha256(v).hexdigest() + "  " + k + "\n"
                                        for k, v in files.items()).encode()
        if corrupt:
            files["worker/main.cjs"] = b"changed"
        prefix = f"browser-{platform}-x64/"
        if platform == "windows":
            with zipfile.ZipFile(out, "w") as z:
                for path, data in files.items():
                    z.writestr(prefix + path, data)
        else:
            with tarfile.open(out, "w:gz") as z:
                for path, data in files.items():
                    entry = tarfile.TarInfo(prefix + path)
                    entry.size, entry.mode = len(data), 0o755 if path == node else 0o644
                    z.addfile(entry, io.BytesIO(data))
        return out

    def test_browser_files_and_permissions(self):
        for platform in ("windows", "linux"):
            files = native._browser_archive(self.archive(platform), platform, self.commit)
            self.assertEqual(files["app.yaml"][0], b"manifest")
            if platform == "linux":
                self.assertEqual(files["runtime/node"], (b"node", 0o755))

    def test_browser_requires_license_integrity_and_commit(self):
        with self.assertRaisesRegex(ValueError, "missing Browser file"):
            native._browser_archive(self.archive("linux", remove="LICENSES/Chromium-terms.html"),
                                    "linux", self.commit)
        with self.assertRaisesRegex(ValueError, "checksums mismatch"):
            native._browser_archive(self.archive("windows", corrupt=True), "windows", self.commit)
        with self.assertRaisesRegex(ValueError, "release lock"):
            native._browser_archive(self.archive("windows"), "windows", "b" * 40)

    def test_windows_code_mode_msvc_build_and_probe(self):
        def build(command, cwd, check):
            self.assertIn("--locked", command)
            self.assertIn("x86_64-pc-windows-msvc", command)
            out = Path(command[command.index("--target-dir") + 1]) / "x86_64-pc-windows-msvc" / "release"
            out.mkdir(parents=True)
            (out / "loom-code-mode.exe").write_bytes(b"worker")

        with patch.object(native.subprocess, "run", side_effect=build), patch.object(native, "_probe") as probe:
            files = native._code_mode(Path(__file__).resolve().parents[1] / "apps/code-mode", "windows")
            probe.assert_called_once()
        self.assertEqual(files["loom-code-mode.exe"], (b"worker", 0o755))
        self.assertEqual(yaml.safe_load(files["app.yaml"][0])["runtime"]["command"], ["./loom-code-mode.exe"])

    @patch.object(native.sys, "platform", "linux")
    def test_cross_build_is_refused(self):
        with self.assertRaisesRegex(ValueError, "matching x64 host"):
            native.native_files("browser", self.root, "windows", self.commit)
