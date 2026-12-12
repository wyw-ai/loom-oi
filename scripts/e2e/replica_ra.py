"""Exercise Windows OIC handover between two local OIS processes.
Pass --ra <loom-remote-agent checkout> --bin <OIS/OIC binaries>
--filesystem <app.yaml> --code-mode <app.yaml>. LOOM_TEST_BIN selects the
RA executable. Use private LOOM_TEST_POSTGRES_URL and LOOM_TEST_REDIS_URL.
Each run uses a distinct namespace. The only synthetic component is the model.
"""
import argparse
import json
import os
import secrets
import subprocess
import sys
import tempfile
import threading
from contextlib import ExitStack
from http.server import ThreadingHTTPServer
from pathlib import Path


def run(args, folder, stack):
    sys.path.insert(0, str(args.ra.resolve() / "tests"))
    from harness import Instance, free_port
    from oi_onboarding_e2e import request
    from oi_workspace_e2e import Model, eventually, launch, write

    results = []

    class Recorder(Model):
        def do_POST(self):
            from io import BytesIO
            body = self.rfile.read(int(self.headers["Content-Length"]))
            results.append(json.loads(body)["messages"][-1]["content"])
            stream = self.rfile
            try:
                self.rfile = BytesIO(body)
                super().do_POST()
            finally:
                self.rfile = stream

    model = ThreadingHTTPServer(("127.0.0.1", 0), Recorder)
    model.choice = ("files_read_file", {"path": "hello.txt"})
    stack.callback(model.server_close)
    threading.Thread(target=model.serve_forever, daemon=True).start()
    stack.callback(model.shutdown)
    realm = "handover-" + secrets.token_hex(7)
    env = dict(os.environ)
    for key in ("ADMIN", "DEVICE", "CONSUMER", "LINK"):
        env["TEST_" + key] = secrets.token_hex(32)
    env["TEST_REDIS"] = env["LOOM_TEST_REDIS_URL"]
    env["TEST_DB"] = env["LOOM_TEST_POSTGRES_URL"]
    host = "windows"
    suffix = ".exe" if os.name == "nt" else ""
    ois, oic = [args.bin.resolve() / (name + suffix) for name in ("ois", "oic")]

    def member(app, action):
        return {"name": action, "source": {"channel": host, "app": app, "action": action}}

    def service(app, action):
        return {"actions": [member(app, action)], "access": {"credential_env": "TEST_CONSUMER"}}

    urls, identity = [], None
    for label in ("b", "c"):
        url = f"http://127.0.0.1:{free_port()}"
        urls.append(url)
        d = folder / label
        cfg = d / "ois.yaml"
        write(cfg, {
            "version": 1, "server": {"listen": url.split("//")[1], "public_url": url},
            "admin": {"token_env": "TEST_ADMIN"},
            "channels": {host: {"expected_host_id": host, "credential_env": "TEST_DEVICE",
                                "delegate_actions": ["code-mode.execute"]}},
            "core": {"realm": realm, "endpoint": "ois", "database_env": "TEST_DB",
                     "redis_url_env": "TEST_REDIS", "peers": {"ra": {
                         "key_env": "TEST_LINK", "consumer_token_env": "TEST_CONSUMER"}}},
            "services": {"files": service("filesystem", "read_file"),
                         "code-mode": service("code-mode", "execute")},
        })
        launch(stack, ois, cfg, env, d)
        marker = eventually(lambda: request(url + "/.well-known/loom-oi"))
        if identity:
            assert marker["instance_id"] == identity
        identity = marker["instance_id"]
    files = folder / "files"
    files.mkdir()
    conf = folder / "oic.yaml"
    ctl = [str(oic), "--config", str(conf)]
    ra = None
    for n, url in enumerate(urls):
        marker = secrets.token_hex(20)
        (files / "hello.txt").write_text(marker, encoding="utf-8")
        write(conf, {
            "version": 1, "host": {"id": host}, "channel": {"id": host},
            "ois": {"url": url, "credential_env": "TEST_DEVICE"},
            "app_config": {"filesystem": {"root": str(files), "read_only": True},
                           "code-mode": {"state_dir": str(folder / "programs")}},
        })
        with ExitStack() as device:
            launch(device, oic, conf, env, folder)
            eventually(lambda: request(url + "/api/v1/channels/windows",
                                       token=env["TEST_ADMIN"])["online"])
            if n == 0:
                for app in (args.filesystem, args.code_mode):
                    subprocess.run(ctl + ["load", str(app.resolve())], env=env,
                                   stdout=subprocess.PIPE, check=True, timeout=35)
            for endpoint in urls:
                eventually(lambda: request(endpoint + "/api/v1/channels/windows",
                                           token=env["TEST_ADMIN"])["online"])
            if ra is None:
                origin = urls[0]
                peer = {"realm": realm, "endpoint": "ois", "peer": "ra",
                        "origin": origin, "redis_url_env": "TEST_REDIS", "key_env": "TEST_LINK",
                        "consumer_token_env": "TEST_CONSUMER", "executor": {
                            "service": "code-mode", "action": "execute",
                            "expected_source": member("code-mode", "execute")["source"]}}
                extra = {k: env[k] for k in ("TEST_LINK", "TEST_CONSUMER", "TEST_REDIS")}
                extra.update(LOOM_OI_LOCAL_URL=origin, LOOM_OI_LOCAL_INSTANCE_ID=identity,
                             LOOM_OI_LOCAL_OWNER="qa", LOOM_OI_LOCAL_WORKSPACE_TOKEN=env["TEST_CONSUMER"],
                             LOOM_OI_PEERS=json.dumps({identity: peer}), LOOM_NAMESPACE=realm,
                             LOOM_MODEL_ROUTES=json.dumps({"test": {
                                 "base_url": f"http://127.0.0.1:{model.server_port}", "model": "fixture"}}))
                ra = stack.enter_context(Instance(extra))
                def admin(method, path, data=None):
                    return ra.api(method, path, data, token="admin-token")
                svc = eventually(lambda: next((s for s in admin("GET", "catalog/toolsets")
                                               if s.get("service") == "files" and s.get("ready")), None))
                tool = svc["id"] + ".read_file"
                admin("POST", "agents", {"id": "reader", "tools": [{"tool": tool}],
                                          "grants": {"tools": [tool]}, "default_services": []})
                session = ra.api("POST", "sessions", {"agent_id": "reader", "services": [svc["id"]]})["id"]
            run = ra.send(session, f"read hello.txt attempt {n + 1}")["run_id"]
            result = ra.wait(run, timeout=35)
            calls = ra.api("GET", f"runs/{run}/tool-calls")
            native = [c for c in calls if c["tool_id"].endswith(".read_file") or c["tool_id"] == "code_exec"]
            assert result["status"] == "completed" and marker in results[-1], (
                result.get("error"), str(results[-1])[:340],
                [(c["tool_id"], c["status"], c.get("error")) for c in calls])
            assert len(native) == 2 and all(c["external_dispatch"]["transport"] == "core" for c in native)
            print("OIS", "BC"[n], "Session", session, "Run", run, "verified native file content", flush=True)
        eventually(lambda: not request(url + "/api/v1/channels/windows", token=env["TEST_ADMIN"])["online"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("ra", "bin", "filesystem", "code-mode"):
        parser.add_argument("--" + name, type=Path, required=True)
    with tempfile.TemporaryDirectory(prefix="oi-reconnect-") as tmp, ExitStack() as stack:
        run(parser.parse_args(), Path(tmp), stack)
