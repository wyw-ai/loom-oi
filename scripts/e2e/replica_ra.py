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
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
from contextlib import ExitStack, contextmanager
from http.server import ThreadingHTTPServer
from pathlib import Path
from urllib.request import ProxyHandler, Request, build_opener


def request(url, token=None):
    headers = {"Authorization": "Bearer " + token} if token else {}
    with build_opener(ProxyHandler({})).open(Request(url, headers=headers), timeout=5) as response:
        return json.load(response)


def export_fixture(stack, root, node, port):
    """Expose only this temporary OIS to a prearranged SSH stream-local forward."""
    class Proxy(socketserver.BaseRequestHandler):
        def handle(self):
            with socket.create_connection(("127.0.0.1", port), timeout=5) as dest:
                dest.settimeout(80)
                self.request.settimeout(80)

                def relay(source, output):
                    try:
                        while chunk := source.recv(65536):
                            output.sendall(chunk)
                    except OSError:
                        pass
                    finally:
                        try:
                            output.shutdown(socket.SHUT_WR)
                        except OSError:
                            pass

                threading.Thread(target=relay, args=(self.request, dest), daemon=True).start()
                relay(dest, self.request)

    path = root / ("ois-" + node + ".sock")
    server = stack.enter_context(socketserver.ThreadingUnixStreamServer(str(path), Proxy))
    stack.callback(path.unlink, missing_ok=True)
    server.daemon_threads = True
    # The parent on the host is a private, single-user test directory.
    path.chmod(0o666)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    stack.callback(server.shutdown)


def test_environment(folder):
    env = {k: v for k, v in os.environ.items() if k.upper() in
           {"PATH", "SYSTEMROOT", "SYSTEMDRIVE", "TEMP", "TMP", "WINDIR", "COMSPEC", "LANG"}}
    return dict(env, HOME=str(folder), USERPROFILE=str(folder))


@contextmanager
def start_device(exe, folder, url, ticket, manifests, first):
    from oi_workspace_e2e import eventually, launch, write

    env = dict(test_environment(folder), TEST_DEVICE=ticket)
    config = folder / "oic.yaml"
    write(config, {
        "version": 1, "state_dir": "./device", "host": {"id": "windows"}, "channel": {"id": "windows"},
        "ois": {"url": url, "credential_env": "TEST_DEVICE"},
    })
    with ExitStack() as device:
        launch(device, exe, config, env, folder)
        ctl = [str(exe), "--config", str(config)]
        eventually(lambda: subprocess.run(ctl + ["status"], env=env, cwd=folder,
                                          capture_output=True, timeout=5).returncode == 0)
        if first:
            settings = {"filesystem": {"root": str(folder / "files"), "read_only": True},
                        "code-mode": {"state_dir": str(folder / "programs")}}
            for app, manifest in manifests.items():
                subprocess.run(ctl + ["install", str(manifest.resolve()), "--run", "--input",
                                      json.dumps(settings[app])], env=env, cwd=folder,
                               stdout=subprocess.PIPE, check=True, timeout=35)
        yield


def run(args, folder, stack):
    sys.path.insert(0, str(args.ra.resolve() / "tests"))
    from harness import Instance, free_port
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
    stack.callback(model.server_close)
    threading.Thread(target=model.serve_forever, daemon=True).start()
    stack.callback(model.shutdown)
    realm = "handover-" + secrets.token_hex(7)
    env = test_environment(folder)
    for key in ("ADMIN", "DEVICE", "CONSUMER", "LINK"):
        env["TEST_" + key] = secrets.token_hex(32)
    if args.paired:
        ticket = sys.stdin.readline().strip()
        if len(ticket) != 64 or any(c not in "0123456789abcdef" for c in ticket):
            raise ValueError("Expected a fresh device ticket on the SSH pipe")
        env["TEST_DEVICE"] = ticket
    env["TEST_REDIS"] = os.environ["LOOM_TEST_REDIS_URL"]
    env["TEST_DB"] = os.environ["LOOM_TEST_POSTGRES_URL"]
    host = "windows"
    suffix = ".exe" if os.name == "nt" else ""
    ois, oic = [args.bin.resolve() / (name + suffix) for name in ("ois", "oic")]

    apps = {"filesystem": "read_file", "code-mode": "execute"}

    def bindings(endpoint):
        rows = request(endpoint + "/api/v1/consumer/instances", env["TEST_CONSUMER"])["instances"]
        if len(rows) != len(apps) or not all(row["ready"] for row in rows):
            return None
        bound = {}
        for row in rows:
            app = row["app"]
            action, = row["actions"]
            assert action["name"] == apps[app]
            assert action["source"] == {"channel": host, "app": app, "action": apps[app]}
            bound[app] = {"instance_ref": row["id"], "action": action["name"],
                          "expected_source": action["source"]}
        assert bound.keys() == apps.keys()
        return bound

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
            "instance_grants": [{"app": app, "channel": host, "actions": [action],
                                 "access": {"credential_env": "TEST_CONSUMER"}} for app, action in apps.items()],
        })
        launch(stack, ois, cfg, env, d)
        marker = eventually(lambda: request(url + "/.well-known/loom-oi"))
        if identity:
            assert marker["instance_id"] == identity
        identity = marker["instance_id"]
        if args.paired:
            export_fixture(stack, args.paired, label, int(url.rsplit(":", 1)[1]))
    files = folder / "files"
    if not args.paired:
        files.mkdir()
    manifests = {"filesystem": args.filesystem, "code-mode": args.code_mode}
    ra, pinned = None, None
    for n, url in enumerate(urls):
        marker = secrets.token_hex(20)
        if not args.paired:
            (files / "hello.txt").write_text(marker, encoding="utf-8")
        with ExitStack() as device:
            if args.paired:
                print("CONNECT", n, marker, flush=True)
                if sys.stdin.readline().strip() != "ready":
                    raise RuntimeError("Remote OIC failed to load")
            else:
                device.enter_context(start_device(oic, folder, url, env["TEST_DEVICE"], manifests, n == 0))
            for endpoint in urls:
                eventually(lambda: request(endpoint + "/api/v1/channels/windows",
                                           token=env["TEST_ADMIN"])["online"])
                current = eventually(lambda: bindings(endpoint))
                if pinned is None:
                    pinned = current
                assert current == pinned, "instance binding changed after handover"
            if ra is None:
                origin = urls[0]
                peer = {"realm": realm, "endpoint": "ois", "peer": "ra",
                        "origin": origin, "redis_url_env": "TEST_REDIS", "key_env": "TEST_LINK",
                        "consumer_token_env": "TEST_CONSUMER", "executor": pinned["code-mode"]}
                extra = {k: env[k] for k in ("TEST_LINK", "TEST_CONSUMER", "TEST_REDIS")}
                extra.update(LOOM_DATABASE_URL=env["TEST_DB"], LOOM_REDIS_URL=env["TEST_REDIS"],
                             LOOM_DEFAULT_MODEL="test", LOOM_OI_LOCAL_URL=origin, LOOM_OI_LOCAL_INSTANCE_ID=identity,
                             LOOM_OI_LOCAL_OWNER="qa", LOOM_OI_LOCAL_WORKSPACE_TOKEN=env["TEST_CONSUMER"],
                             LOOM_OI_PEERS=json.dumps({identity: peer}), LOOM_NAMESPACE=realm,
                             LOOM_MODEL_ROUTES=json.dumps({"test": {
                                 "base_url": f"http://127.0.0.1:{model.server_port}", "model": "fixture"}}))
                ra = stack.enter_context(Instance(home=folder / "ra", start=False))
                ra.env = {k: v for k, v in ra.env.items() if k in {"LOOM_HOME", "LOOM_BIND", "LOOM_AUTH_JSON"}}
                ra.env.update(test_environment(folder))
                ra.env.update(extra)
                ra.start()

                def admin(method, path, data=None):
                    return ra.api(method, path, data, token="admin-token")
                admin("POST", "agents", {"id": "reader"})

                def file_capability():
                    rows = admin("GET", "agents/reader/capabilities?all=true")
                    return next((r for r in rows if r.get("ready") and
                                 r["instance_ref"] == pinned["filesystem"]["instance_ref"]), None)

                files_app = eventually(file_capability)
                action, = files_app["actions"]
                assert action["id"] == "read_file"
                model.choice = (action["model_name"], {"path": "hello.txt"})
                selection = [{"ref": files_app["ref"], "actions": ["read_file"]}]
                admin("PATCH", "agents/reader", {"allowed_selection": selection, "default_selection": selection})
                session = ra.api("POST", "sessions", {"agent_id": "reader"})["id"]
            results.clear()
            run = ra.send(session, f"read hello.txt attempt {n + 1}")["run_id"]
            result = ra.wait(run, timeout=35)
            calls = ra.api("GET", f"runs/{run}/tool-calls")
            native = [c for c in calls if c["tool_id"] == "code_exec" or (c.get("binding") or {}).get("member") == "read_file"]
            assert result["status"] == "completed" and results and marker in results[-1], (
                result.get("error"), str(results[-1:])[:340],
                [(c["tool_id"], c["status"], c.get("error")) for c in calls])
            assert len(native) == 2 and all(c["status"] == "completed" and
                                            c["external_dispatch"]["transport"] == "core" for c in native)
            execution, = [c for c in native if c["tool_id"] == "code_exec"]
            read, = [c for c in native if c.get("parent_id") == execution["id"]]
            assert read["binding"]["instance_ref"] == pinned["filesystem"]["instance_ref"]
            assert read["arguments"] == {"path": "hello.txt"} and marker in str(read["result"])
            print("OIS", "BC"[n], "Session", session, "Run", run, "verified native file content", flush=True)
        if args.paired:
            print("DISCONNECT", n, flush=True)
            if sys.stdin.readline().strip() != "closed":
                raise RuntimeError("Remote OIC failed to disconnect")
        for endpoint in urls:
            eventually(lambda: not request(endpoint + "/api/v1/channels/windows", token=env["TEST_ADMIN"])["online"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--paired", type=Path, help="Linux test socket directory, using replica_device.py")
    for name in ("ra", "bin"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("filesystem", "code-mode"):
        parser.add_argument("--" + name, type=Path)
    args = parser.parse_args()
    if not __debug__:
        parser.error("Run with assertions enabled")
    if not args.paired and not (args.filesystem and args.code_mode):
        parser.error("Local OIC requires both application manifests")
    with tempfile.TemporaryDirectory(prefix="oi-reconnect-") as tmp, ExitStack() as stack:
        run(args, Path(tmp), stack)
