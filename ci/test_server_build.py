import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import yaml

from ci import build, build_registry


class BinaryBuildTest(unittest.TestCase):
    def setUp(self):
        self.home = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.sha = "a" * 40
        self.enterContext(patch("ci.build.os")).environ = {"GITHUB_SHA": self.sha}
        self.enterContext(patch("ci.build.clean_commit", side_effect=lambda path:
                                self.sha if path == build.ROOT else build.CORE))

    def compile(self, staging, commit, name):
        binary = staging / name
        binary.write_bytes(b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00" +
                           f"path\tgithub.com/wyw-ai/loom-oi/cmd/{name}\n{commit}{build.CORE}".encode())
        return binary

    def test_independent_sources_for_same_commit(self):
        with patch("ci.build.build", side_effect=self.compile):
            build.main(self.home / "server")
            build.main(self.home / "client", "oic")
        for path, name in (("server", "ois"), ("client", "oic")):
            root = self.home / path
            self.assertEqual({p.name for p in root.iterdir()}, {name, "SHA256SUMS", "source.json"})
            payload = (root / name).read_bytes()
            sha = hashlib.sha256(payload).hexdigest()
            self.assertEqual(json.loads((root / "source.json").read_bytes()), dict(
                schema=1, repository=build.REPOSITORY, commit=self.sha, artifact=name, sha256=sha,
                size=len(payload), platform="linux/amd64", dependencies={"loom-core": build.CORE}))
            self.assertEqual((root / "SHA256SUMS").read_text(), f"{sha}  {name}\n")

    def test_reject_mislabeled_server(self):
        def swapped(staging, commit, name):
            return self.compile(staging, commit, "ois").rename(staging / name)

        with patch("ci.build.build", side_effect=swapped), self.assertRaises(SystemExit):
            build.main(self.home / "client", "oic")
        self.assertFalse((self.home / "client").exists())


class DataContractTest(unittest.TestCase):
    def test_use_worker_history_at_event_and_reject_shallow_or_missing_history(self):
        home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        tree = home / "source"
        tree.mkdir()

        def git(*args):
            return subprocess.check_output(
                ["git", "-c", "user.name=Test", "-c", "user.email=ci@example.invalid",
                 "-c", "commit.gpgSign=false", *args], cwd=tree, text=True
            ).strip()

        def change(path, content):
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf8")
            git("add", ".")
            git("commit", "-q", "-m", content)
            return git("rev-parse", "HEAD")

        git("init", "--quiet", "--object-format=sha1")
        worker = tree / "apps/registry/cmd/worker/main.go"
        initial = change(tree / "README.md", "initial")
        original = change(worker, "original")
        event = change(tree / "apps/registry/app.yaml", "metadata")
        newer = change(worker.parent / "index.go", "new schema")
        self.assertEqual(build_registry.data_contract(tree, event), original)
        self.assertEqual(build_registry.data_contract(tree, newer), newer)
        for revision in (initial, "HEAD", event[:12]):
            with self.assertRaises(ValueError):
                build_registry.data_contract(tree, revision)
        shallow = home / "shallow"
        git("clone", "--quiet", "--no-local", "--depth=1", str(tree), str(shallow))
        with self.assertRaises(ValueError):
            build_registry.data_contract(shallow, newer)


class ServiceBuildTest(unittest.TestCase):
    def setUp(self):
        self.home = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.sha = "a" * 40
        self.enterContext(patch.dict(os.environ, GITHUB_SHA=self.sha))
        self.enterContext(patch("ci.build_registry.clean_commit", return_value=self.sha))
        self.contract = self.enterContext(patch("ci.build_registry.data_contract", return_value="b" * 40))
        self.descriptor = (build.ROOT / "apps/registry/app.yaml").read_bytes()
        self.binary = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        self.files = self.enterContext(patch("ci.build_registry.app_files"))
        self.files.side_effect = lambda *args: ({
            "app.yaml": (self.descriptor, 0o644),
            build_registry.WORKER: (self.binary, 0o755),
        }, {})

    def test_deterministic_server_only_archive(self):
        copies = []
        for folder in ("first", "second"):
            target = self.home / folder
            build_registry.main(target)
            name = "registry-server.zip"
            self.assertEqual({f.name for f in target.iterdir()}, {name, "source.json", "SHA256SUMS"})
            copies.append((target / name).read_bytes())
            digest = hashlib.sha256(copies[-1]).hexdigest()
            self.assertEqual((target / "SHA256SUMS").read_text(), f"{digest}  {name}\n")
            self.assertEqual(json.loads((target / "source.json").read_text()), dict(
                schema=1, repository=build.REPOSITORY, commit=self.sha, artifact=name, sha256=digest,
                size=len(copies[-1]), platform="linux/amd64", dependencies={"data-contract": "b" * 40}))
            with zipfile.ZipFile(target / name) as z:
                self.assertEqual(z.namelist(), ["app.yaml", build_registry.WORKER])
                self.assertEqual(z.read(build_registry.WORKER), self.binary)
                self.assertEqual([x.external_attr >> 16 for x in z.infolist()], [0o100644, 0o100755])
                expected = yaml.safe_load(self.descriptor)
                self.assertNotIn("deprecate_package", expected["exports"]["actions"])
                expected["exports"]["actions"].append("deprecate_package")
                payload = z.read("app.yaml")
                self.assertEqual(json.loads(payload), expected)
                self.assertEqual(yaml.safe_load(payload), expected)
        self.assertEqual(copies[0], copies[1])
        self.files.assert_called_with(build.ROOT, "registry", "linux", self.sha, "ci-" + self.sha)
        self.contract.assert_called_with(build.ROOT, self.sha)

    def test_expand_aliases_in_service_only(self):
        template = yaml.safe_load(self.descriptor)
        original = template["actions"]
        self.assertIs(original["search_packages"]["input_schema"], original["search_bundles"]["input_schema"])
        payload = build_registry.server_descriptor(self.descriptor)
        self.assertFalse(any(isinstance(e, yaml.AliasEvent) or getattr(e, "anchor", None)
                             for e in yaml.parse(payload)))
        equivalent = yaml.safe_dump(template, sort_keys=True).encode()
        self.assertEqual(payload, build_registry.server_descriptor(equivalent))
        self.assertEqual(json.loads(payload)["actions"], original)
        self.assertNotIn("deprecate_package", template["exports"]["actions"])

    def test_reject_unknown_exports_missing_action_or_unexpected_payload(self):
        for before, after in [(b"publish_bundle]", b"publish_bundle, other]"),
                              (b"deprecate_package:", b"something_else:"),
                              (b"./runtime/oiapp-registry", b"./other")]:
            with self.subTest(before=before), self.assertRaises(ValueError):
                build_registry.server_descriptor(self.descriptor.replace(before, after))
        self.binary = b"not a worker"
        with self.assertRaises(ValueError):
            build_registry.main(self.home / "invalid")
        self.files.side_effect = None
        self.files.return_value = ({"data/state": (b"state", 0o600)}, {})
        with self.assertRaises(ValueError):
            build_registry.main(self.home / "invalid")
        self.assertFalse((self.home / "invalid").exists())

    def test_reject_wrong_event(self):
        with patch.dict(os.environ, GITHUB_SHA="b" * 40), self.assertRaises(SystemExit):
            build_registry.main(self.home / "wrong")
        self.contract.assert_not_called()
        self.files.assert_not_called()
