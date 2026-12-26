"""Exercise the shipped Registry worker protocol against an isolated PostgreSQL instance."""
import contextlib
import hashlib
import http.server
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
import uuid
from concurrent.futures import ThreadPoolExecutor


class Worker:
    def __init__(self, exe, config, replica=None):
        env = dict(os.environ)
        env.pop("LOOM_OIC_REPLICA_ID", None)
        if replica:
            env["LOOM_OIC_REPLICA_ID"] = replica
        self.proc = subprocess.Popen([exe], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                     stderr=subprocess.PIPE, env=env)
        try:
            ready = self.frame({"type": "start", "protocol": 1, "config": config})
            if ready["type"] != "ready":
                raise ValueError(ready)
        except BaseException:
            self.close()
            raise

    def frame(self, message):
        self.proc.stdin.write(json.dumps(message).encode() + b"\n")
        self.proc.stdin.flush()
        line = self.proc.stdout.readline()
        if not line:
            raise RuntimeError("worker stopped: " + self.proc.stderr.read().decode())
        return json.loads(line)

    def call(self, handler, args, *, error=None, publisher="writer"):
        command = {"type": "invoke", "call_id": uuid.uuid4().hex, "input": args, "handler": handler,
                   "context": {"instance_ref": "catalog", "access_identity": publisher}}
        answer = self.frame(command)
        if answer["call_id"] != command["call_id"] or answer.get("error", {}).get("code") != error:
            raise ValueError(answer)
        return answer.get("result")

    def close(self):
        if self.proc.poll() is None:
            self.proc.kill()
        self.proc.wait(timeout=10)
        for pipe in (self.proc.stdin, self.proc.stdout, self.proc.stderr):
            pipe.close()


@unittest.skipUnless(os.getenv("LOOM_REGISTRY_TEST_DSN_FILE") and os.getenv("LOOM_REGISTRY_TEST_WORKER"),
                     "requires an isolated Registry database and worker binary")
class RegistryReplicas(unittest.TestCase):
    def test_migration_concurrent_publication_and_loss(self):
        exe = os.environ["LOOM_REGISTRY_TEST_WORKER"]
        dsn = os.environ["LOOM_REGISTRY_TEST_DSN_FILE"]
        source = "test-" + uuid.uuid4().hex
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        body = b"immutable release"
        digest = hashlib.sha256(body).hexdigest()
        started, release = threading.Event(), threading.Event()

        class Artifact(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                if self.path == "/slow":
                    started.set()
                    release.wait(timeout=15)
                with contextlib.suppress(ConnectionError):
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)

        server = self.enterContext(http.server.ThreadingHTTPServer(("127.0.0.1", 0), Artifact))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        self.addCleanup(release.set)
        origin = "http://127.0.0.1:" + str(server.server_port)
        config = {"source": source, "artifact_origins": [origin], "publishers": {"writer": "official"}}
        shared = dict(config, postgres_dsn_file=dsn)

        def post(name, path="/app", **manifest):
            return dict(manifest=dict(name=name, version="1", platform="windows", arch="amd64", **manifest),
                        artifact_ref=dict(url=origin + path, file_ref=dict(store="test", file_id="blob",
                                                                         size_bytes=len(body), sha256=digest)))

        def worker(name):
            w = Worker(exe, shared, name)
            self.addCleanup(w.close)
            return w

        def versions(w):
            return w.call("search_packages", {"limit": 100})["items"]

        local = dict(config, state_dir=str(root))
        with self.assertRaisesRegex(RuntimeError, "replicas require"):
            Worker(exe, local, "must-fail")
        with contextlib.closing(Worker(exe, local)) as original:
            original.call("publish_package", post("previous"))
            original.call("deprecate_package", {"name": "previous", "version": "1"})
            old = versions(original)
        seed = root / "releases.json"
        frozen = seed.read_bytes()
        migrate = [exe, "migrate", "--source", source, "--postgres-dsn-file", dsn, "--index", str(seed)]
        # PostgreSQL rejects NUL in JSONB. Force failure on the second
        # insert, then import the original into the same source. No first
        # row or success marker may survive the failed transaction.
        damaged = json.loads(frozen)
        another = json.loads(frozen)[0]
        another["name"] = another["manifest"]["name"] = "broken"
        another["manifest"]["notes"] = "invalid\x00value"
        seed.write_text(json.dumps(damaged + [another]), encoding="utf-8")
        failed = subprocess.run(migrate, capture_output=True, timeout=20)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn(b"PostgreSQL index unavailable", failed.stderr)
        seed.write_bytes(frozen)
        for expected in ("imported", "already_imported"):
            receipt = json.loads(subprocess.check_output(migrate, timeout=20))
            self.assertEqual(receipt["status"], expected)
            self.assertEqual(receipt["sha256"], hashlib.sha256(frozen).hexdigest())
        seed.write_bytes(b"[]")
        self.assertNotEqual(subprocess.run(migrate, capture_output=True, timeout=20).returncode, 0)
        seed.write_bytes(frozen)
        with ThreadPoolExecutor(max_workers=3) as pool:
            a, b, c = list(pool.map(worker, ("one", "two", "three")))
            self.assertEqual(versions(c), old)
            self.assertTrue(old[0]["deprecated"])
            a.call("publish_package", post("untrusted"), publisher="other", error="FORBIDDEN")
            same = list(pool.map(lambda w: w.call("publish_package", post("same")), (a, b, c)))
            self.assertEqual(same, [same[0]] * 3)
            a.call("publish_package", post("same", "/different"), error="RELEASE_CONFLICT")
            pins = [{"publisher": "official", "name": "same", "version": "1", "sha256": digest}]
            package = post("workspace", packages=pins)
            b.call("publish_bundle", package)
            self.assertEqual(c.call("get_bundle", {"name": "workspace"})["manifest"]["packages"], pins)
            slow = pool.submit(a.call, "publish_package", post("interrupted", "/slow"))
            self.assertTrue(started.wait(timeout=8))
            barrier = threading.Barrier(3, timeout=10)

            def live(w, tag):
                for n in range(20):
                    item = tag + str(n)
                    w.call("publish_package", post(item, capabilities=["test"]))
                    self.assertEqual(w.call("get_package", {"name": item})["sha256"], digest)
                    if n == 5:
                        barrier.wait()
                return True

            survivors = [pool.submit(live, w, key) for w, key in [(b, "b"), (c, "c")]]
            barrier.wait()
            a.proc.kill()
            a.proc.wait(timeout=5)
            release.set()
            with self.assertRaises(RuntimeError):
                slow.result(timeout=5)
            for task in survivors:
                self.assertTrue(task.result(timeout=15))
            c.call("publish_package", post("interrupted"))
            b.call("deprecate_package", {"name": "same", "version": "1"})
            self.assertTrue(c.call("publish_package", post("same"))["deprecated"])
            c.call("publish_bundle", post("invalid", packages=pins), error="REGISTRY_ERROR")
            self.assertEqual(b.call("publish_bundle", package)["name"], "workspace")
            fresh = worker("replacement")
            self.assertEqual(len(versions(fresh)), 44)
            self.assertEqual(versions(fresh), versions(b))
            self.assertEqual(versions(fresh), versions(c))
            page = fresh.call("search_packages", {"limit": 10, "capability": "test"})
            more = c.call("search_packages", {"cursor": page["next_cursor"], "limit": 100, "capability": "test"})
            self.assertEqual(len({v["name"] for v in page["items"] + more["items"]}), 40)
            self.assertEqual(json.loads(subprocess.check_output(migrate, timeout=20))["status"], "already_imported")
            self.assertEqual(len(versions(fresh)), 44)
            self.assertEqual(seed.read_bytes(), frozen)
            with contextlib.closing(Worker(exe, dict(shared, source=source + "-other"), "isolated")) as other:
                self.assertEqual(versions(other), [])
            self.assertEqual(len(versions(fresh)), 44)
