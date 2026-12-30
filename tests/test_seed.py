"""Standard OI smoke tests. The optional integration test uses isolated ports and data."""
from contextlib import ExitStack
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import shutil
import ssl
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock
from urllib.request import Request, build_opener, ProxyHandler


ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import seed
from deploy.seed import bootstrap


class PrepareTests(unittest.TestCase):
    def setUp(self):
        self.stack = ExitStack()
        self.addCleanup(self.stack.close)
        home = Path(self.stack.enter_context(tempfile.TemporaryDirectory()))
        for name in ("STATE", "PRIVATE", "CHECK", "DELIVERY", "PG_INIT", "CACHE_INIT"):
            folder = home / name
            folder.mkdir()
            self.stack.enter_context(mock.patch.object(bootstrap, name, folder))
        (bootstrap.CHECK / "postgres").mkdir()
        (bootstrap.CHECK / "redis").mkdir()
        self.stack.enter_context(mock.patch.object(os, "chown", create=True))
        self.stack.enter_context(mock.patch.object(os, "ST_RDONLY", 1, create=True))
        self.mount = self.stack.enter_context(mock.patch.object(os, "statvfs", create=True))
        self.mount.return_value.f_flag = 1

    def test_idempotent_private_volumes(self):
        bootstrap.prepare()
        one = (bootstrap.PRIVATE / "credentials.json").read_bytes()
        bootstrap.prepare()
        self.assertEqual(one, (bootstrap.PRIVATE / "credentials.json").read_bytes())
        self.assertEqual(set(json.loads((bootstrap.STATE / "oi-services.json").read_bytes())), {"oi", "redis"})
        self.assertNotIn(json.loads(one)["postgres"], (bootstrap.STATE / "seed.json").read_text())
        self.assertEqual(bootstrap.delivery(), ({}, None))
        (bootstrap.STATE / "seed.json").unlink()
        with self.assertRaisesRegex(RuntimeError, "original"):
            bootstrap.prepare()

    @unittest.skipUnless(shutil.which("openssl"), "requires the seed image's OpenSSL")
    def test_private_registry_rolls_forward_once_and_never_reissues_a_lost_key(self):
        state = bootstrap.STATE / "oi"
        old = dict(server=dict(listen="127.0.0.1:25220"), instance_grants=[
            seed.grant("registry", ["search_packages", "resolve_package"])])
        path = state / "ois.yaml"
        seed.pin(path, old)
        (bootstrap.STATE / "services").mkdir()
        desired, env, client = seed.registry_profile(state, "realm", old)
        seed.migrate_owned(path, old, desired, True)
        self.assertEqual(old, json.loads(path.with_name("ois.yaml.before-registry").read_bytes()))
        self.assertEqual(desired["instance_grants"][0], old["instance_grants"][0])
        writer = desired["instance_grants"][1]
        self.assertEqual(writer["actions"], ["publish_package", "publish_bundle"])
        self.assertTrue(writer["access"]["require_https"])
        self.assertEqual(list(env), [writer["access"]["credential_env"]])
        self.assertEqual(client["url"], desired["server"]["https"]["public_url"])
        ssl.create_default_context(cafile=client["ca_file"])
        lane = bootstrap.STATE / "services/registry-lane"
        self.assertNotIn(next(iter(env.values())), (lane / "connection.json").read_text())
        (lane / "artifacts/access.json").write_text('{"record":["server"]}')
        self.assertEqual(seed.registry_profile(state, "realm", old), (desired, env, client))
        seed.migrate_owned(path, old, desired, True)
        self.assertIn("record", json.loads((lane / "artifacts/access.json").read_bytes()))
        (lane / "publish.key").unlink()
        with self.assertRaisesRegex(RuntimeError, "Restore"):
            seed.registry_profile(state, "realm", old)
        self.assertFalse((lane / "publish.key").exists())

    def test_migration_does_not_take_over_custom_ois_or_oic(self):
        for filename in ("ois.yaml", "oic.yaml"):
            path = bootstrap.STATE / filename
            seed.pin(path, {"custom": True})
            with self.assertRaisesRegex(RuntimeError, "mismatch"):
                seed.migrate_owned(path, {"original": True}, {"new": True}, True)
            self.assertEqual(json.loads(path.read_bytes()), {"custom": True})

    def test_existing_data_and_mismatched_grants_fail_closed(self):
        (bootstrap.CHECK / "postgres/PG_VERSION").write_text("17")
        with self.assertRaisesRegex(RuntimeError, "Existing"):
            bootstrap.prepare()
        self.assertFalse((bootstrap.PRIVATE / "credentials.json").exists())
        path = bootstrap.STATE / "binding.json"
        seed.pin(path, {"app": "one"})
        with self.assertRaisesRegex(RuntimeError, "mismatch"):
            seed.pin(path, {"app": "two"})
        self.assertEqual(json.loads(path.read_bytes()), {"app": "one"})

    def test_explicit_delivery_only(self):
        root = bootstrap.DELIVERY
        (root / "adapter").write_text("#!/bin/sh\nexit 1\n")
        (root / "adapter").chmod(0o755)
        (root / "sample").mkdir()
        (root / "sample/deployment.yaml").write_text("project: sample")
        (root / "extra.json").write_text("{}")
        spec = dict(sample=dict(path="sample", manifest="deployment.yaml", argv=["adapter", "sample"]))
        delivery = root / "packages.json"
        delivery.write_text(json.dumps(spec))
        with mock.patch.object(os, "access", return_value=True):
            packages, extra = bootstrap.delivery()
        self.assertEqual(packages["sample"]["argv"], [str(root / "adapter"), "sample"])
        self.assertEqual(extra, root / "extra.json")
        self.mount.return_value.f_flag = 0
        with self.assertRaisesRegex(ValueError, "read-only"):
            bootstrap.delivery()
        self.mount.return_value.f_flag = 1
        for argv in (["../adapter"], [sys.executable], ["adapter", "-c", "print(1)"]):
            spec["sample"]["argv"] = argv
            delivery.write_text(json.dumps(spec))
            with self.assertRaises(ValueError):
                bootstrap.delivery()

    def test_catalog_requires_private_project_and_every_default_action(self):
        def row(app, names, ref=None):
            return dict(id=ref or seed.instance(app), ready=True, host=seed.CHANNEL, channel=seed.CHANNEL, actions=[
                dict(name=a, source=dict(channel=seed.CHANNEL, app=app, action=a)) for a in names])

        page1 = dict(instance_id="local", instances=[row("code-mode", ["execute"])], next_cursor="cursor1")
        host = row("oic", seed.HOST_ACTIONS, seed.HOST_REF)
        manager = row("workspace-manager", ["get_workspace"], "workspace-manager")
        work = row("child", ["read_file", "write_file", "exec_command", "list_skills"], "workspace-manager-a")
        work.update(revision="r", metadata=dict(capabilities=["loom.workspace.v1"], manager_ref="workspace-manager",
                                               alias="local", binding_revision="r", workspace_id="a"))

        def visible(ref=None, actions=seed.ACTIONS):
            page2 = dict(instance_id="local", instances=[work, manager, host, row("loom-devops", actions)])
            with mock.patch.object(seed, "request", side_effect=[page1, page2]) as http:
                result = seed.catalog_workspace("http://127.0.0.1", "example", "local", ref)
                self.assertIn("cursor=cursor1", http.call_args.args[1])
                return result

        self.assertEqual(visible(), work)
        self.assertEqual(visible("a"), work)
        self.assertFalse(visible("other"))
        self.assertFalse(visible(actions=seed.ACTIONS[:-1]))
        for field in ["host", "channel"]:
            work[field] = "other"
            self.assertFalse(visible("a"))
            work[field] = seed.CHANNEL
        for item in [host, work]:
            saved = item["actions"]
            for action in saved:
                item["actions"] = [a for a in saved if a != action]
                self.assertFalse(visible())
            item["actions"] = saved
        host["actions"].append(dict(name="install_app", source={}))
        self.assertFalse(visible())
        with mock.patch.object(seed, "request", return_value=page1):
            self.assertFalse(seed.catalog_workspace("http://127.0.0.1", "example", "local"))

    def test_seed_cannot_make_an_external_workspace_writable(self):
        external = bootstrap.STATE / "external"
        external.mkdir()
        marker = external / "keep"
        marker.write_text("keep")
        with self.assertRaisesRegex(ValueError, "private seed workspace"):
            seed.start_oi(self.stack, state=bootstrap.STATE / "oi", workspace=external, bundle=ROOT,
                          devops_app=ROOT / "README.md", manager_port=8850, grant_file=bootstrap.STATE / "grant",
                          redis_url="redis://localhost")
        self.assertEqual(list(external.iterdir()), [marker])
        self.assertEqual(marker.read_text(), "keep")

    def test_workspace_accepts_extra_members_but_never_another_binding(self):
        wid = "ws_" + "a" * 32
        row = dict(metadata=dict(workspace_id=wid), revision="r")
        project = dict(workspace_id=wid, status="ready", binding_revision="r",
                       directory_policy=dict(mode="shared"), environment="projects", directory="",
                       instances=[dict(app=app, instance_id="id_" + app, ready=True, registered=True)
                                  for app in ("filesystem", "shell", "skills", "optional")])
        self.assertEqual(seed.workspace_children(project, row)["shell"], "id_shell")
        for i in range(3):
            project["instances"][i]["ready"] = False
            with self.assertRaisesRegex(RuntimeError, "Incomplete"):
                seed.workspace_children(project, row)
            project["instances"][i]["ready"] = True
        for change in [dict(directory="other"), dict(binding_revision="other"),
                       dict(workspace_id="ws_" + "b" * 32), dict(directory_policy=dict(mode="per_subject"))]:
            with self.assertRaisesRegex(RuntimeError, "Unexpected"):
                seed.workspace_children({**project, **change}, row)

    def test_existing_grant_never_reissued(self):
        path = bootstrap.STATE / "grant"
        with self.assertRaisesRegex(RuntimeError, "Restore"):
            seed.save(path, "replacement", required=True)
        self.assertFalse(path.exists())

    def test_extra_actions_are_explicit(self):
        config = bootstrap.STATE / "extra.json"
        config.write_text(json.dumps(dict(grants=[dict(app="additional", actions=["*"])])))
        with self.assertRaisesRegex(ValueError, "Invalid extra grant"):
            seed.start_oi(self.stack, state=bootstrap.STATE / "oi", bundle=ROOT,
                          devops_app=ROOT / "README.md", manager_port=8850, grant_file=bootstrap.STATE / "grant",
                          redis_url="redis://localhost", extra_config=config)
        self.assertFalse((bootstrap.STATE / "grant").exists())


def unused_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


@unittest.skipUnless(os.getenv("LOOM_SEED_TEST_BUNDLE") and os.getenv("LOOM_SEED_TEST_REDIS"),
                     "Set LOOM_SEED_TEST_BUNDLE and LOOM_SEED_TEST_REDIS to exercise packaged binaries")
class NativeSmoke(unittest.TestCase):
    def test_real_workspace_code_mode_and_devops_grant_survive_restart(self):
        with tempfile.TemporaryDirectory() as temp, ExitStack() as resources:
            root, port = Path(temp).resolve(), unused_port()
            redis = subprocess.Popen([os.environ["LOOM_SEED_TEST_REDIS"], "--bind", "127.0.0.1",
                                      "--port", str(port), "--dir", str(root), "--save", ""],
                                     cwd=root, stdout=subprocess.DEVNULL)
            resources.callback(redis.wait)
            resources.callback(redis.terminate)
            accepted = []
            token = root / "devops/oi.token"

            class Handler(BaseHTTPRequestHandler):
                def log_message(self, *args):
                    pass

                def do_POST(self):
                    body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                    ok = (self.path == "/v1/call" and body.get("action") == "interaction.inspect"
                          and self.headers.get("Authorization") == "Bearer " + token.read_text().strip())
                    accepted.append(ok)
                    self.send_response(200 if ok else 403)
                    self.end_headers()
                    self.wfile.write(b'{"fixture":"ok"}')

            srv = resources.enter_context(ThreadingHTTPServer(("127.0.0.1", 0), Handler))
            threading.Thread(target=srv.serve_forever, daemon=True).start()
            resources.callback(srv.shutdown)
            ois = unused_port()
            manifest = os.environ.get("LOOM_SEED_TEST_APP", ROOT.parent / "loom-devops-use/app/app.yaml")
            config = dict(state=root / "oi", bundle=os.environ["LOOM_SEED_TEST_BUNDLE"],
                          devops_app=manifest, manager_port=srv.server_port, grant_file=token,
                          redis_url=f"redis://127.0.0.1:{port}", port=ois)
            identities = []
            for n in range(2):
                with ExitStack() as stack:
                    profile = seed.start_oi(stack, **config)
                    self.assertTrue(seed.healthy(profile.parent, ois))
                    cfg = json.loads(profile.read_bytes())
                    state = profile.parent
                    persisted = json.loads((state / "ready.json").read_bytes())
                    self.assertRegex(cfg["workspace_id"], r"^ws_[a-f0-9]{32}$")
                    self.assertEqual(cfg["workspace_id"], persisted["workspace_id"])
                    identities.append((cfg["instance_id"], persisted["workspace_id"]))
                    self.assertFalse(list((state / "workspace").glob("oi-check-*")))
                    catalog = seed.request(cfg["origin"], "/api/v1/consumer/instances", cfg["consumer_token"])
                    rows = {row["id"]: row for row in catalog["instances"]}
                    host_actions = {a["name"] for a in rows[seed.HOST_REF]["actions"]}
                    self.assertEqual(host_actions, {"get_host", "list_apps", "list_instances"})
                    project = rows["workspace-manager-" + persisted["workspace_id"]]
                    self.assertTrue({"read_file", "write_file", "exec_command", "list_skills"}
                                    <= {a["name"] for a in project["actions"]})
                    note = root / "oi/workspace/test.txt"
                    if n == 0:
                        note.write_text("kept")
                    self.assertEqual(note.read_text(), "kept")
                    body = dict(instance_ref=cfg["devops_ref"], action="inspect", arguments=dict(view="manager"),
                                expected_source=dict(channel="server", app="loom-devops", action="inspect"))
                    req = Request(cfg["origin"] + "/api/v1/exec", data=json.dumps(body).encode(), headers={
                        "Authorization": "Bearer " + cfg["consumer_token"], "Content-Type": "application/json"})
                    with build_opener(ProxyHandler({})).open(req, timeout=15) as response:
                        self.assertEqual(json.load(response)["result"], {"fixture": "ok"})
                    body = dict(instance_ref=cfg["executor_ref"], action="execute",
                                arguments=dict(code="return {sum = 3 + 4}"),
                                expected_source=dict(channel="server", app="code-mode", action="execute"))
                    req = Request(cfg["origin"] + "/api/v1/exec", data=json.dumps(body).encode(), headers={
                        "Authorization": "Bearer " + cfg["consumer_token"], "Content-Type": "application/json"})
                    with build_opener(ProxyHandler({})).open(req, timeout=15) as response:
                        self.assertEqual(json.load(response)["result"], {"sum": 7})
            self.assertEqual(identities[0], identities[1])
            self.assertEqual(accepted, [True, True])
            token.unlink()
            with self.assertRaisesRegex(RuntimeError, "Restore"):
                seed.start_oi(resources, **config)
            self.assertFalse(token.exists())


if __name__ == "__main__":
    unittest.main()
