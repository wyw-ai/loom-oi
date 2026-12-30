"""Run the standard local OI seed. All external instances stay under their original owner."""
import argparse
from copy import deepcopy
from contextlib import ExitStack
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, ProxyHandler, build_opener, HTTPRedirectHandler

ACTIONS = ("docs", "options", "preview", "apply", "get_operation", "inspect",
           "history", "diagnose", "healthcheck")
HOST_ACTIONS = ("get_host", "list_apps", "list_instances")
CHANNEL = "server"
HOST_REF = "oic-" + CHANNEL
EXT = ".exe" if os.name == "nt" else ""


def save(path, obj, *, required=False):
    """Only create private files. Never silently replace an edited or incomplete profile."""
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    if path.is_symlink():
        raise RuntimeError(f"Unexpected link: {path.name}")
    if path.exists():
        if os.name != "nt" and path.stat().st_mode & 0o077:
            raise RuntimeError(f"Private permissions required: {path.name}")
        return path.read_text("utf8").strip()
    if required:
        raise RuntimeError(f"Restore the original {path.name} before resuming")
    raw = obj if isinstance(obj, str) else json.dumps(obj, ensure_ascii=False, sort_keys=True)
    temp = path.with_name("." + secrets.token_hex(12))
    try:
        with os.fdopen(os.open(temp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w", encoding="utf8") as f:
            f.write(raw)
            f.flush()
            os.fsync(f.fileno())
        os.link(temp, path)
    finally:
        temp.unlink(missing_ok=True)
    return raw


def pin(path, obj, required=False):
    if json.loads(save(path, obj, required=required)) != obj:
        raise RuntimeError(f"Environment mismatch in {path.name}. Restore the original settings.")


def instance(app):
    raw = json.dumps([CHANNEL, CHANNEL, app, app], separators=(",", ":"))
    return "inst-" + hashlib.sha256(raw.encode()).hexdigest()[:30]


class Local(HTTPRedirectHandler):
    def redirect_request(self, *_):
        return None


def request(url, route, token=None, expected=None, *, body=None):
    headers = {"Authorization": "Bearer " + token} if token else {}
    if expected:
        headers["Loom-Expected-Instance"] = expected
    if body is not None:
        headers["Content-Type"] = "application/json"
    req = Request(url + route, data=json.dumps(body).encode() if body is not None else None, headers=headers)
    try:
        with build_opener(ProxyHandler({}), Local()).open(req, timeout=15 if body is not None else 3) as resp:
            return json.load(resp)
    except HTTPError as error:
        error.close()
        raise


def wait_for(proc, check, label, seconds=45):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if proc.poll() is not None:
            raise RuntimeError(f"Process exited while waiting for {label}")
        try:
            if value := check():
                return value
        except (URLError, TimeoutError, ConnectionError):
            pass
        time.sleep(.2)
    raise RuntimeError(f"Timeout waiting for {label}")


def child_env():
    keys = {"PATH", "WINDIR", "SYSTEMROOT", "HOME", "USERPROFILE", "APPDATA",
            "LOCALAPPDATA", "PROGRAMDATA", "TMP", "TEMP", "TMPDIR", "PYTHONUTF8"}
    return {k:v for k,v in os.environ.items() if k.upper() in keys}


def launch(stack, state, bundle, role, env):
    cmd = [str(bundle / (role + EXT)), "--config", str(state / (role + ".yaml")), "--json"]
    with (state / (role + ".log")).open("ab") as log:
        proc = subprocess.Popen([*cmd, "start", "--foreground"], cwd=state,
                                env=env, stdout=log, stderr=log, stdin=subprocess.DEVNULL)
    def owns_control():
        try:
            return json.loads((state / role / "control.json").read_text("utf8"))["pid"] == proc.pid
        except (OSError, ValueError, KeyError):
            return False

    def stop():
        if proc.poll() is not None:
            return
        try:
            if owns_control():
                subprocess.run([*cmd, "stop"], cwd=state, env=env, capture_output=True, timeout=15)
            proc.wait(timeout=6)
        except subprocess.TimeoutExpired:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
    stack.callback(stop)
    wait_for(proc, owns_control, role + " local controller")
    return proc, cmd


def grant(app, actions, credential="OI_ACCESS"):
    return dict(channel=CHANNEL, app=app, actions=list(actions),
                access=dict(credential_env=credential))


def migrate_owned(path, previous, current, completed):
    """Only replace the exact original seed document. Never adopt user edits."""
    if previous == current or not path.exists():
        return pin(path, current, completed)
    old = json.loads(save(path, "", required=True))
    if old == current:
        return
    if old != previous:
        raise RuntimeError(f"Environment mismatch in {path.name}. Restore the original settings.")
    backup = path.with_name(path.name + ".before-registry")
    pin(backup, previous)
    update = path.with_name("." + secrets.token_hex(12))
    pin(update, current)
    update.replace(path)


def registry_profile(state, realm, server, *, tls_port=25221):
    """Standard Compose only. Keep RA on its original listener and binding."""
    lane = state.parent / "services/registry-lane"
    if lane.resolve() != lane:
        raise RuntimeError("Unexpected registry state path")
    issued = lane / "issued.json"
    complete = issued.exists()
    if not complete and (state / "ois.yaml").exists():
        original = json.loads(save(state / "ois.yaml", "", required=True))
        if original != server:
            raise RuntimeError("Restore the original Registry credentials and OIS settings.")
    for directory in (lane, lane / "artifacts", lane / "incoming"):
        if directory.resolve() != directory or (complete and not directory.is_dir()):
            raise RuntimeError("Restore the original Registry directories.")
        directory.mkdir(mode=0o700, exist_ok=True)
        if os.name != "nt" and directory.stat().st_mode & 0o077:
            raise RuntimeError("Private Registry directories required")
    credential = lane / "publish.key"
    token = save(credential, secrets.token_hex(32), required=complete)
    if not re.fullmatch("[0-9a-f]{64}", token):
        raise RuntimeError("Restore the original Registry publisher identity.")
    key = lane / "server.key"
    cert = lane / "server.pem"
    if not complete and not key.exists() and not cert.exists():
        with tempfile.TemporaryDirectory(dir=lane) as temp:
            # The publisher and OIC trust this specific local certificate only.
            subprocess.run(["openssl", "req", "-newkey", "rsa:2048", "-nodes", "-x509",
                            "-days", "3650", "-subj", "/CN=localhost",
                            "-addext", "subjectAltName=IP:127.0.0.1",
                            "-keyout", str(Path(temp) / key.name), "-out", str(Path(temp) / cert.name)],
                           capture_output=True, check=True, timeout=30)
            for target in (key, cert):
                save(target, (Path(temp) / target.name).read_text("ascii"))
    endpoint = f"https://127.0.0.1:{tls_port}"
    connection = dict(directory=str(lane / "artifacts"), spool=str(lane / "incoming"),
                      publisher="local", channel=CHANNEL, channels=[CHANNEL],
                      instance_ref=instance("registry"), credential=str(credential),
                      ois=endpoint, ca=str(cert), origin="http://127.0.0.1:18851")
    pin(lane / "connection.json", connection, complete)
    acl = lane / "artifacts/access.json"
    if not acl.exists():
        pin(acl, {}, complete)
    fingerprints = {p.name: hashlib.sha256(save(p, "", required=True).encode()).hexdigest()
                    for p in (credential, key, cert)}
    pin(issued, dict(version=1, realm=realm, files=fingerprints), complete)
    result = deepcopy(server)
    result["server"]["https"] = dict(listen=f"127.0.0.1:{tls_port}", public_url=endpoint,
                                    cert_file=str(cert), key_file=str(key))
    result["instance_grants"].append(dict(channel=CHANNEL, app="registry",
        actions=["publish_package", "publish_bundle"],
        access=dict(credential_env="LOOM_REGISTRY_PUBLISH", require_https=True)))
    result["device_registry"] = dict(channel=CHANNEL, app="registry", credential_env="OI_ACCESS")
    result["registry_artifacts"] = {k: connection[k] for k in ("directory", "origin")}
    return result, {"LOOM_REGISTRY_PUBLISH": token}, dict(url=endpoint, ca_file=str(cert))


def refresh_manager_worker(ctl, state, manifest):
    """Refresh just the seed-owned DevOps tool contract, keeping its instance."""
    app = "loom-devops"
    view = ctl("inspect", app)
    src = Path(view["source"])
    if src != state / "worker/app.yaml" and not (
            src.parent.parent == state / "workers" and re.fullmatch("[a-f0-9]{64}", src.parent.name)
            and src.name == "app.yaml"):
        return  # A manually deployed or Registry-installed adapter has its own owner.
    rows = view["instances"]
    if (src.resolve() != src or view.get("registry") or view["references"] != [app] or len(rows) != 1
            or rows[0]["instance_id"] != app or rows[0]["owner"] != "local"):
        raise RuntimeError("Check existing DevOps OIApp ownership.")
    doc = json.loads(manifest.read_bytes())
    if doc["app"]["code"] != app or set(doc["actions"]) != set(ACTIONS):
        raise RuntimeError("Unexpected DevOps package")
    doc["runtime"]["command"][0] = sys.executable
    body = (manifest.parent / "worker.py").read_bytes()
    revision = hashlib.sha256(json.dumps(doc, sort_keys=True).encode() + b"\0" + body).hexdigest()
    dest = state / "workers" / revision
    if json.loads(src.read_bytes()) == doc and (src.parent / "worker.py").read_bytes() == body:
        return
    dest.mkdir(mode=0o700, parents=True, exist_ok=True)
    if dest.resolve() != dest:
        raise RuntimeError("Unexpected DevOps worker path")
    pin(dest / "app.yaml", doc)
    target = dest / "worker.py"
    if not target.exists():
        tmp = dest / secrets.token_hex(12)
        with os.fdopen(os.open(tmp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "wb") as f:
            f.write(body)
        tmp.replace(target)
    if target.is_symlink() or target.read_bytes() != body:
        raise RuntimeError("Unexpected DevOps worker file")
    target = str(dest / "app.yaml")
    plan = ctl("upgrade", app, target, "--dry-run")
    if (not plan["exports_compatible"] or plan.get("bundle") or len(plan["packages"]) != 1
            or plan["packages"][0]["name"] != app or plan["instances"][0]["revision"] != rows[0]["revision"]):
        raise RuntimeError("Unexpected DevOps upgrade plan")
    result = ctl("upgrade", app, target, "--restart", "--sha256", plan["sha256"])
    if not result["installed"] or ctl("inspect", app)["sha256"] != plan["sha256"]:
        raise RuntimeError("DevOps upgrade did not commit")


def start_oi(stack, *, state, bundle, devops_app, manager_port, grant_file,
             redis_url, database_url="", port=25220, workspace=None, extra_config=None,
             processes=None, executor=False):
    """Start an owned OIS/OIC pair and return a private RA connection file."""
    state, bundle = Path(state).resolve(), Path(bundle).resolve(strict=True)
    manifest = Path(devops_app).resolve(strict=True)
    path = Path(grant_file).absolute()
    if path.resolve() != path or not redis_url or not 1024 <= manager_port <= 65535:
        raise ValueError("Check Manager and event bus settings")
    if port == manager_port or not 1024 <= port <= 65535:
        raise ValueError("Invalid OIS port")
    state.mkdir(exist_ok=True, parents=True, mode=0o700)
    if os.name != "nt" and state.stat().st_mode & 0o077:
        raise RuntimeError("Use a private seed state directory")
    owned = state / "workspace"
    if ((workspace is not None and Path(workspace).absolute() != owned)
            or owned.resolve() != owned or path.is_relative_to(owned)):
        raise ValueError("The writable workspace must be the private seed workspace")
    workspace = owned
    marker = state / "profile.json"
    if not marker.exists() and any(state.iterdir()):
        raise RuntimeError("Existing unmanaged state. Connect the existing OIS explicitly.")
    completed = (state / "ready.json").is_file()
    url = f"http://127.0.0.1:{port}"
    profile = dict(version=1, origin=url, workspace=str(workspace), grant_file=str(path),
                   manager_port=manager_port, database=bool(database_url))
    extra = json.loads(Path(extra_config).read_text("utf8")) if extra_config else {}
    configs = extra.get("app_config", {})
    additional = extra.get("grants", [])
    reserved = {"oic", "code-mode", "workspace-manager", "loom-devops"}
    if (set(extra) - {"app_config", "grants"} or not isinstance(configs, dict)
            or not isinstance(additional, list) or reserved.intersection(configs)):
        raise ValueError("Invalid extra services")
    grants = [grant("code-mode", ["execute"]), grant("loom-devops", ACTIONS)]
    for row in additional:
        if (set(row) - {"app", "actions", "credential_env"} or row["app"] in reserved
                or row.get("credential_env", "OI_ACCESS") != "OI_ACCESS"
                or not isinstance(row["actions"], list) or not row["actions"]
                or any(not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", name)
                       for name in [row["app"], *row["actions"]])):
            raise ValueError("Invalid extra grant")
        reserved.add(row["app"])
        grants.append(grant(row["app"], row["actions"]))
    pin(marker, profile)
    if completed:
        if not workspace.is_dir():
            raise RuntimeError("Restore the original private workspace before resuming")
        previous = json.loads(save(state / "ra-connection.json", "", required=True))
        if previous["redis_url"] != redis_url:
            raise RuntimeError("Restore the original event bus before resuming")
    if not save(path, secrets.token_hex(32), required=completed):
        raise RuntimeError("Missing Manager grant")
    names = ("OI_ADMIN", "OI_CHANNEL", "OI_LINK_KEY", "OI_ACCESS")
    keys = json.loads(save(state / "identity.json", dict(
        realm="oi-" + secrets.token_hex(8), **{n: secrets.token_hex(32) for n in names}),
        required=completed))
    extensions = {}
    if executor:
        # Only the installed runtime image can provide extra channel and access
        # policies. Catalog items, mounted delivery files and callers cannot.
        sys.path.insert(0, "/opt/devops")
        from host import seed_apps, seed_stack
        services = state.parent / "services"
        services.mkdir(mode=0o700, exist_ok=True)
        if services.resolve() != services:
            raise RuntimeError("Invalid service directory")
        root = state.parent / "devops"
        apps = seed_apps.oi_profile(root, keys["realm"])
        extensions = seed_stack.oi_profile(root, keys["realm"])
        for row in apps["grants"]:
            if row["app"] not in reserved:
                grants.append(grant(row["app"], row["actions"]))
        for row in extensions["grants"]:
            if "channel" in row:
                grants.append(row)
            elif row["app"] not in reserved:
                grants.append(grant(row["app"], row["actions"]))
        configs = {**apps["app_config"], **extensions["app_config"], **configs}
    server = dict(
        version=1, state_dir="./ois",
        server=dict(listen=f"127.0.0.1:{port}", public_url=url, data_file="./ois/catalog.json"),
        admin=dict(token_env="OI_ADMIN"),
        channels={CHANNEL: dict(expected_host_id=CHANNEL, credential_env="OI_CHANNEL",
                                management_actions=list(HOST_ACTIONS),
                                delegate_actions=["code-mode.execute"],
                                managed_apps=["workspace-manager"],
                                project_credential_env="OI_ACCESS",
                                management_credential_env="OI_ACCESS")},
        core=dict(realm=keys["realm"], endpoint="ois", redis_url_env="OI_REDIS",
                  **(dict(database_env="OI_DATABASE") if database_url else {}),
                  peers=dict(ra=dict(key_env="OI_LINK_KEY", consumer_token_env="OI_ACCESS"))),
        instance_grants=grants)
    for channel, policy in extensions.get("channels", {}).items():
        if channel in server["channels"]:
            raise RuntimeError("Duplicate executor channel")
        server["channels"][channel] = policy
    desired, publish_env, client_tls = server, {}, {}
    if executor and "registry" not in reserved and "registry" not in configs:
        # An operator-provided service retains its own credentials and routing.
        seed = state.parent / "seed.json"
        if not seed.exists() or "registry" not in json.loads(seed.read_bytes()).get("packages", {}):
            desired, publish_env, client_tls = registry_profile(state, keys["realm"], server)
    migrate_owned(state / "ois.yaml", server, desired, completed)
    env = child_env()
    ois, _ = launch(stack, state, bundle, "ois", dict(
        env, OI_REDIS=redis_url, OI_DATABASE=database_url, **extensions.get("env", {}), **publish_env,
        **{n:keys[n] for n in names}))
    identity = wait_for(ois, lambda: request(url, "/.well-known/loom-oi")["instance_id"], "OIS")
    ref = instance("loom-devops")
    policy = state / "devops-binding.json"
    pin(policy, dict(version=1, instance_ref=ref, ois_instance_id=identity, port=manager_port,
                     grants=[dict(consumer_env="OI_ACCESS", actions=list(ACTIONS), grant_file=str(path))]),
        completed)
    client = dict(version=1, state_dir="./oic", host=dict(id=CHANNEL, name="Local"),
                  channel=dict(id=CHANNEL), ois=dict(url=url, instance_id=identity,
                                                      credential_env="OI_CHANNEL"),
                  management=dict(actions=list(HOST_ACTIONS)), app_config=configs)
    desired_client = dict(client, ois={**client["ois"], **client_tls})
    migrate_owned(state / "oic.yaml", client, desired_client, completed)
    oicenv = dict(env, OI_CHANNEL=keys["OI_CHANNEL"])
    oic, cmd = launch(stack, state, bundle, "oic", oicenv)
    if processes is not None:
        processes.extend([ois, oic])

    def ctl(*args, check=True):
        result = subprocess.run([*cmd, *args], cwd=state, env=oicenv, timeout=120,
                                capture_output=True, stdin=subprocess.DEVNULL)
        if result.returncode:
            if not check:
                return {}
            with (state / "oic.log").open("ab") as f:
                f.write(result.stderr)
            raise RuntimeError(f"OIC {args[0]} failed. Review local OIC log.")
        return json.loads(result.stdout or "{}")

    wait_for(oic, lambda: ctl("status", check=False).get("status", {}).get("connected"), "OIC")
    if executor and completed:
        refresh_manager_worker(ctl, state, manifest)
    if not completed:
        workspace.mkdir(parents=True, exist_ok=True, mode=0o700)
        for app, src, args in [
            ("code-mode", bundle / "code-mode/app.yaml",
             ["--run", "--set", "state_dir=" + str(state / "programs")]),
            ("workspace-manager", bundle / "workspace-bundle/bundle.yaml",
             ["--set", "root=" + str(workspace), "--set", "name=local",
              "--set", "apps=filesystem,shell,skills", "--set", "read_only=false",
              "--set", "require_all_apps=true"]),
            ("loom-devops", manifest, ["--run", "--set", "binding_file=" + str(policy)])]:
            if ctl("app", "inspect", app, check=False).get("name") == app:
                continue
            if app == "loom-devops":
                doc = json.loads(manifest.read_text("utf8"))
                if doc["app"]["code"] != app or set(doc["actions"]) != set(ACTIONS):
                    raise RuntimeError("Unexpected DevOps package")
                directory = state / "worker"
                directory.mkdir(exist_ok=True)
                doc["runtime"]["command"][0] = sys.executable
                shutil.copyfile(manifest.parent / "worker.py", directory / "worker.py")
                src = directory / "app.yaml"
                pin(src, doc)
            ctl("install", str(src), *args)

    ready = state / "ready.json"
    prior = json.loads(save(ready, "", required=True))["workspace_id"] if completed else None
    project = wait_for(oic, lambda: catalog_workspace(url, keys["OI_ACCESS"], identity, prior),
                       "OIC, private workspace, executor and DevOps OIApp")
    verify_local_workspace(url, keys["OI_ACCESS"], identity, project, workspace)
    connection = state / "ra-connection.json"
    project_id = project["metadata"]["workspace_id"]
    binding = dict(version=1, origin=url, instance_id=identity, channel=CHANNEL,
                   realm=keys["realm"], peer="ra", endpoint="ois", redis_url=redis_url,
                   link_key=keys["OI_LINK_KEY"], consumer_token=keys["OI_ACCESS"],
                   executor_ref=instance("code-mode"), devops_ref=ref, actions=list(ACTIONS))
    # Discovery is optional. Never add a workspace to an existing consumer
    # that had no such selection, or silently change its connection digest.
    if not completed or "workspace_id" in previous:
        binding["workspace_id"] = project_id
    pin(connection, binding, completed)
    pin(ready, dict(version=1, instance_id=identity, workspace_id=project_id), completed)
    return connection


def workspace_children(project, row):
    project_id = row["metadata"]["workspace_id"]
    if (not re.fullmatch(r"ws_[a-f0-9]{32}", project_id) or project["workspace_id"] != project_id
            or project["status"] != "ready" or project["binding_revision"] != row["revision"]
            or project["directory_policy"]["mode"] != "shared"
            or project["environment"] != "projects" or project["directory"] != ""):
        raise RuntimeError("Unexpected local workspace binding")
    children = {r["app"]: r["instance_id"] for r in project["instances"] if r["ready"] and r["registered"]}
    if not {"filesystem", "shell", "skills"} <= children.keys():
        raise RuntimeError("Incomplete workspace workers")
    return children


def verify_local_workspace(url, token, identity, row, directory):
    """Confirm the read-only Host scope and cross-check the actual private project."""
    def call(ref, source, arguments, revision=None):
        body = dict(instance_ref=ref, action=source["action"], arguments=arguments, expected_source=source)
        if revision:
            body["expected_revision"] = revision
        return request(url, "/api/v1/exec", token, identity, body=body)["result"]

    def source(app, action):
        return dict(channel=CHANNEL, app=app, action=action)

    host = call(HOST_REF, source("oic", "get_host"), {})
    if host["host"] != CHANNEL or set(host["actions"]) != set(HOST_ACTIONS):
        raise RuntimeError("Unexpected OIC identity or management grant")
    packages = call(HOST_REF, source("oic", "list_apps"), {})
    if not any(item["name"] == "bundle:workspace" for item in packages["bundles"]):
        raise RuntimeError("The official workspace bundle is not installed")
    instances = call(HOST_REF, source("oic", "list_instances"), {})
    running = {i["name"] for i in instances["instances"] if i["ready"] and i["registered"]}
    if not {"workspace-manager", "code-mode", "loom-devops"} <= running:
        raise RuntimeError("Missing required OIC instances")
    project = call("workspace-manager", source("workspace-manager", "get_workspace"),
                   {"workspace_id": row["metadata"]["workspace_id"]})
    children = workspace_children(project, row)

    def execute(app, name, **args):
        return call(row["id"], source(children[app], name), args, row["revision"])

    if not isinstance(execute("skills", "list_skills", limit=1)["items"], list):
        raise RuntimeError("Unavailable workspace skills")
    # Only a newly allocated subdirectory can receive a probe. An unexpected
    # project root cannot satisfy a create without create_parents.
    probe = Path(tempfile.mkdtemp(prefix="oi-check-", dir=directory))
    file = probe / "probe.txt"
    value = secrets.token_hex(16)
    path = file.relative_to(directory).as_posix()
    try:
        result = execute("filesystem", "write_file", mode="create", path=path, content=value)
        if (not result["created"] or result["state"] != "applied" or file.read_text("utf8") != value
                or execute("filesystem", "read_file", path=path)["text"] != value):
            raise RuntimeError("Workspace read/write verification failed")
        cmd = (f"Get-Content -LiteralPath '{path}' -Raw" if os.name == "nt" else f"cat -- '{path}'")
        shell = execute("shell", "exec_command", cmd=cmd, yield_time_ms=8000)
        if shell.get("exit_code") != 0 or shell.get("output", "").strip() != value:
            raise RuntimeError("Shell did not read the private workspace probe")
    finally:
        if not file.is_symlink() and file.is_file() and file.read_bytes() == value.encode():
            file.unlink()
        probe.rmdir()


def catalog_workspace(url, token, identity, project_id=None):
    ready = {}
    params, seen = {"limit": 50}, set()
    while True:
        page = request(url, "/api/v1/consumer/instances?" + urlencode(params), token, identity)
        if page["instance_id"] != identity:
            return None
        ready.update({r["id"]: r for r in page["instances"]
                      if r["ready"] and r["actions"] and r.get("host") == CHANNEL and r.get("channel") == CHANNEL})
        cursor = page.get("next_cursor")
        if not cursor:
            break
        if not isinstance(cursor, str) or cursor in seen or len(seen) >= 1000:
            return None
        params["cursor"] = cursor
        seen.add(cursor)

    def authorized(ref, app, actions):
        sources = [a.get("source") for a in ready.get(ref, {}).get("actions", [])]
        return all(dict(channel=CHANNEL, app=app, action=a) in sources for a in actions)

    if (not authorized(instance("loom-devops"), "loom-devops", ACTIONS)
            or not authorized(instance("code-mode"), "code-mode", ["execute"])
            or not authorized(HOST_REF, "oic", HOST_ACTIONS)
            or len(ready[HOST_REF]["actions"]) != len(HOST_ACTIONS)
            or not authorized("workspace-manager", "workspace-manager", ["get_workspace"])):
        return None
    matches = []
    for row in ready.values():
        md = row.get("metadata", {})
        if ("loom.workspace.v1" not in md.get("capabilities", []) or md.get("manager_ref") != "workspace-manager"
                or not md.get("workspace_id") or not row.get("revision") or row["revision"] != md.get("binding_revision")
                or row["id"] != "workspace-manager-" + md["workspace_id"]):
            continue
        if project_id is not None and md["workspace_id"] != project_id:
            continue
        if project_id is None and md.get("alias") != "local":
            continue
        matches.append(row)
    if len(matches) != 1:
        return None
    selected = matches[0]
    actions = {a["name"] for a in selected["actions"] if a.get("source", {}).get("channel") == CHANNEL}
    return selected if {"read_file", "write_file", "exec_command", "list_skills"} <= actions else None


def healthy(state, port):
    try:
        expected = f"http://127.0.0.1:{port}"
        cfg = json.loads((state / "ra-connection.json").read_text("utf8"))
        marker = json.loads((state / "ready.json").read_text("utf8"))
        return (cfg["origin"] == expected and cfg["instance_id"] == marker["instance_id"]
                and cfg.get("workspace_id", marker["workspace_id"]) == marker["workspace_id"]
                and request(expected, "/.well-known/loom-oi")["instance_id"] == cfg["instance_id"]
                and bool(catalog_workspace(expected, cfg["consumer_token"], cfg["instance_id"], marker["workspace_id"])))
    except (OSError, ValueError, KeyError):
        return False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["serve", "check"])
    parser.add_argument("--executor", action="store_true")
    parser.add_argument("--state", type=Path, default=Path("/state/oi"))
    parser.add_argument("--port", type=int, default=25220)
    parser.add_argument("--bundle", type=Path, default=Path("/opt/oi/bundle"))
    parser.add_argument("--devops-app", type=Path, default=Path("/opt/devops/app/app.yaml"))
    parser.add_argument("--grant-file", type=Path, default=Path("/state/devops/oi.token"))
    parser.add_argument("--manager-port", type=int, default=8850)
    parser.add_argument("--extra-config", type=Path)
    parser.add_argument("--workspace", type=Path)
    args = parser.parse_args()
    if args.command == "check":
        return 0 if healthy(args.state, args.port) else 1
    del args.command
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    processes = []
    with ExitStack() as stack:
        start_oi(stack, **vars(args), redis_url=os.environ["LOOM_REDIS_URL"],
                 database_url=os.environ.get("LOOM_OI_DATABASE_URL", ""), processes=processes)
        print("OI ready. DevOps can start.", flush=True)
        while all(p.poll() is None for p in processes):
            time.sleep(.5)
        raise RuntimeError("An OI process exited unexpectedly")


if __name__ == "__main__":
    sys.exit(main())
