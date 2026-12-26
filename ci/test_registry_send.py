import hashlib
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

with patch.dict(os.environ, LOOM_SERVER_HOST="registry.example"):
    from ci.send import Uploader


class RegistrySendTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.sha = "a" * 40
        self.enterContext(patch.dict(os.environ, GITHUB_REPOSITORY="wyw-ai/loom-oi",
                                     GITHUB_SHA=self.sha, GITHUB_REF="refs/heads/main"))
        self.enterContext(patch("ci.send.print", create=True))
        self.uploader = Uploader()
        self.uploader.send = Mock()

    def release(self, kind):
        name = "filesystem" if kind == "app" else "workspace"
        path = f"polaris-b/{kind}/{name}/2026.1226.2100/linux-amd64.zip"
        data = kind.encode()
        (self.root / path).parent.mkdir(parents=True, exist_ok=True)
        (self.root / path).write_bytes(data)
        return dict(kind=kind, repo="loom-oi", commit=self.sha, path=path,
                    manifest=dict(name=name, publisher="polaris-b", version="2026.1226.2100",
                                  platform="linux", arch="amd64"),
                    sha256=hashlib.sha256(data).hexdigest(), size_bytes=len(data))

    def publish(self, *rows):
        (self.root / "manifest.json").write_text(json.dumps(dict(schema=1, releases=rows)))
        self.uploader.run(self.root, registry=True)

    def test_app_before_bundle_and_resume(self):
        app, bundle = self.release("app"), self.release("bundle")
        self.uploader.send.side_effect = [1, 3, 3, 6, 6]
        self.publish(bundle, app)
        self.assertEqual([c.args for c in self.uploader.send.call_args_list], [
            (app, "begin"), (app, "append", 1, b"pp"), (app, "publish", 3),
            (bundle, "begin"), (bundle, "publish", 6),
        ])

    def test_reject_whole_batch_before_upload(self):
        app, bundle = self.release("app"), self.release("bundle")
        for change in [dict(sha256="a" * 64), dict(size_bytes=9), dict(commit="b" * 40),
                       dict(repo="other"), dict(path="../bundle.zip"),
                       dict(manifest=dict(bundle["manifest"], name="../workspace"))]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.publish(app, dict(bundle, **change))
        with self.assertRaises(ValueError):
            self.publish(app, app)
        with patch.dict(os.environ, GITHUB_REF="refs/heads/test"), self.assertRaises(ValueError):
            self.publish(app)
        self.uploader.send.assert_not_called()

    def test_companion_source_is_bound_to_repository_commit_and_kind(self):
        app = dict(self.release("app"), repo="loom-oi-apps")
        bundle = dict(self.release("bundle"), repo="loom-oi-apps")
        for repository in ("wyw-ai/loom-oi", "another/loom-oi-apps", "wyw-ai/other"):
            with patch.dict(os.environ, GITHUB_REPOSITORY=repository), self.assertRaises(ValueError):
                self.publish(app)
        with patch.dict(os.environ, GITHUB_REPOSITORY="wyw-ai/loom-oi-apps"):
            for bad in (bundle, dict(app, repo="loom-oi"), dict(app, commit="b" * 40)):
                with self.subTest(bad=bad), self.assertRaises(ValueError):
                    self.publish(bad)
            with patch.dict(os.environ, GITHUB_SHA="invalid"), self.assertRaises(ValueError):
                self.publish(dict(app, commit="invalid"))
            self.uploader.send.assert_not_called()
            self.uploader.send.side_effect = [0, 3, 3]
            self.publish(app)
            self.uploader.send.assert_called_with(app, "publish", 3)

    def test_server_default_on_build_branch(self):
        record = dict(schema=1, repository="https://github.com/wyw-ai/loom-oi", commit=self.sha,
                      artifact="ois", size=3, sha256=hashlib.sha256(b"ois").hexdigest())
        (self.root / "source.json").write_text(json.dumps(record))
        (self.root / "ois").write_bytes(b"ois")
        self.uploader.send.side_effect = [0, 3, 3]
        with patch.dict(os.environ, GITHUB_REF="refs/heads/test"):
            self.uploader.run(self.root)
        entry = dict(record, kind="server", path="ois", size_bytes=3)
        self.uploader.send.assert_any_call(entry, "append", 0, b"ois")
        self.uploader.send.assert_called_with(entry, "publish", 3)
