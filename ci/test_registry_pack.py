import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import yaml

from ci import registry_pack as pack


COMMIT = "e" * 40
VERSION = "2026.1226.2100"


class RegistryPackTest(unittest.TestCase):
    def test_matrix(self):
        self.assertEqual(pack.select("packages", "filesystem"),
                         [("linux", "filesystem"), ("windows", "filesystem")])
        builds = pack.select("packages", "")
        for target in pack.NATIVE:
            builds.extend(pack.select(target, ""))
        self.assertEqual(len(builds), len(set(builds)))
        self.assertEqual(set(builds), {(platform, name) for platform in ("linux", "windows")
                                        for name in (*pack.APPS, "browser", pack.BUNDLE)
                                        if (platform, name) != ("linux", "computer-use")})
        with self.assertRaises(ValueError):
            pack.select("packages", "typo")
        with self.assertRaises(ValueError):
            pack.select("windows", "filesystem")

    def test_descriptor_types(self):
        doc = yaml.load("values: [on, off, no, yes, true, false]", Loader=pack.Descriptor)
        self.assertEqual(doc["values"], ["on", "off", "no", "yes", True, False])
        self.assertEqual(json.loads(pack.dump(doc, b"{}")), doc)

    def test_immutable_bundle(self):
        members = {name: ({"app.yaml": (name.encode(), 0o644)}, hashlib.sha256(name.encode()).hexdigest())
                   for name in pack.MEMBERS}
        content, attrs = pack.bundle_files(pack.ROOT, members, VERSION)
        self.assertEqual({p["name"]: p["sha256"] for p in attrs["packages"]},
                         {name: members[name][1] for name in pack.MEMBERS})
        with tempfile.TemporaryDirectory() as tmp:
            def write(directory):
                return pack.write_release(Path(tmp, directory), COMMIT, VERSION, "windows", pack.BUNDLE,
                                          content, attrs)

            row = write("first")
            self.assertEqual(write("second"), row)
            with self.assertRaises(FileExistsError):
                write("first")
            artifact = Path(tmp, "first", row["path"])
            self.assertEqual(hashlib.sha256(artifact.read_bytes()).hexdigest(), row["sha256"])
            with zipfile.ZipFile(artifact) as archive:
                self.assertEqual(yaml.safe_load(archive.read("bundle.yaml"))["bundle"]["version"], VERSION)
                for name in members:
                    self.assertEqual(archive.read(f"apps/{name}/app.yaml"), name.encode())

    def test_python_recipe_only_ships_runtime_files(self):
        files, _ = pack.app_files(pack.ROOT, "rule-engine", "linux", COMMIT, VERSION)
        self.assertEqual(set(files), {"worker.py", "rule_engine.py", "state.sql", "app.yaml"})
        app = yaml.safe_load(files["app.yaml"][0])
        self.assertEqual(app["app"]["version"], VERSION)
        self.assertEqual(app["app"]["platform"], "linux")

    def test_browser_published_checksums(self):
        files = {"app.yaml": ((pack.ROOT / "apps/browser/app.yaml").read_bytes(), 0o644),
                 "runtime/node.exe": (b"node", 0o755), "checksums.txt": (b"original", 0o644)}
        with patch("ci.registry_native.native_files", return_value=files):
            published, _ = pack.app_files(pack.ROOT, "browser", "windows", COMMIT, VERSION)
        manifest = published["app.yaml"][0]
        self.assertEqual(yaml.safe_load(manifest)["app"]["version"], VERSION)
        self.assertIn(hashlib.sha256(manifest).hexdigest() + "  app.yaml",
                      published["checksums.txt"][0].decode().splitlines())

    def test_companion_app_source(self):
        with tempfile.TemporaryDirectory() as tmp:
            args = (Path(tmp), COMMIT, VERSION, "linux")
            content = {"app.yaml": (b"app", 0o644)}
            with self.assertRaises(ValueError):
                pack.write_release(*args, pack.BUNDLE, content, {}, repo="loom-oi-apps")
            with self.assertRaises(ValueError):
                pack.write_release(*args, "github-use", content, {}, repo="other")
            with self.assertRaises(TypeError):
                pack.write_release(*args, "github-use", content, {}, "loom-oi-apps")
            app = pack.write_release(*args, "github-use", content, {}, repo="loom-oi-apps")
            self.assertEqual((app["repo"], app["kind"], app["commit"]), ("loom-oi-apps", "app", COMMIT))

    def test_invalid_paths(self):
        for path in ("../app.yaml", "/app.yaml", "D:/file", "a\\b", "a//b", "app.YAML"):
            with self.subTest(path=path), tempfile.TemporaryDirectory() as tmp, self.assertRaises(ValueError):
                pack.write_release(Path(tmp), COMMIT, VERSION, "linux", "skills",
                                   {"app.yaml": (b"a", 0o644), path: (b"b", 0o644)}, {})


if __name__ == "__main__":
    unittest.main()
