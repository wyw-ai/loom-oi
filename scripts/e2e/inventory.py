"""Inventory fixture for testing consent against a real OIS/OIC.

Uses only fresh loopback endpoints, ephemeral credentials and a temporary
SQLite inventory. Run with --ois and --oic, or import game() from a RA test.
The worker makes no assumptions about who has granted an Agent permission.
It checks the current encounter and item ownership at the point of use.
"""
import argparse
import json
import os
import secrets
import socket
import sqlite3
import subprocess as sp
import sys
import tempfile
import time
from contextlib import ExitStack, contextmanager
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, ProxyHandler, build_opener

PLAYER = "player_01"
ITEM = "potion_007"
ENCOUNTER = "battle_01"


def manifest(database):
    fields = {"encounter": {"type": "string"}, "item": {"type": "string"},
              "quantity": {"type": "integer", "minimum": 1}}
    schema = {"type": "object", "properties": fields, "required": list(fields),
              "additionalProperties": False}
    return {
        "version": 1,
        "app": {"code": "inventory"},
        "runtime": {"command": [sys.executable, "-I", "-B", "-u", "worker.py",
                                "--worker", str(database)]},
        "actions": {"take": {"description": "在当前遭遇中从玩家背包领取一件已获准的物品。"
                                            "传入事件中的 encounter、item 和 quantity。",
                             "input_schema": schema}},
        "exports": {"actions": ["take"]},
    }


def take(db, args):
    # The encounter belongs to a single player and is consumable once.
    # The worker obtains the actual state exclusively from the inventory.
    if (set(args) != {"quantity", "encounter", "item"}
            or type(args["quantity"]) is not int or args["quantity"] != 1):
        return "quantity_mismatch"
    with db:
        db.execute("BEGIN IMMEDIATE")
        active, encounter, player, item, owner, remaining = db.execute(
            "SELECT active, encounter, player, item, owner, remaining FROM state").fetchone()
        if not active or args["encounter"] != encounter:
            return "stale_encounter"
        if args["item"] != item or owner != player:
            return "invalid_ownership"
        if remaining < 1:
            return "already_taken"
        db.execute("UPDATE state SET remaining=remaining-1, taken=taken+1")
    return None


def worker(database):
    db = sqlite3.connect(database)
    for line in sys.stdin:
        frame = json.loads(line)
        if frame["type"] == "start":
            out = {"type": "ready", "protocol": 1, "handlers": ["take"]}
        elif frame["type"] == "invoke":
            issue = take(db, frame["input"]) if frame["handler"] == "take" else "unknown"
            if issue:
                out = {"type": "error", "call_id": frame["call_id"],
                       "error": {"code": "INVALID_REQUEST", "message": issue}}
            else:
                out = {"type": "result", "call_id": frame["call_id"],
                       "result": {"taken": 1, "item": frame["input"]["item"]}}
        else:
            break
        print(json.dumps(out), flush=True)
    db.close()


class Game:
    player = PLAYER

    def __init__(self, path, db):
        self.path, self.db = path, db
        self.channel = "game-" + secrets.token_hex(6)
        self.token = secrets.token_urlsafe(32)
        self.args = {"encounter": ENCOUNTER, "item": ITEM, "quantity": 1}
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            self.url = f"http://127.0.0.1:{s.getsockname()[1]}"
        self.http = build_opener(ProxyHandler({}))

    def inventory(self):
        return dict(self.db.execute("SELECT * FROM state").fetchone())

    def expire(self):
        with self.db:
            self.db.execute("UPDATE state SET active=0")

    def request(self, path, data=None):
        req = Request(self.url + path, headers={"Authorization": "Bearer " + self.token,
                                               "Content-Type": "application/json"},
                      data=json.dumps(data).encode() if data is not None else None)
        with self.http.open(req, timeout=8) as response:
            return json.load(response)

    def invoke(self, args):
        data = {"instance_ref": self.ref, "action": "take", "arguments": args,
                "expected_source": {"app": "inventory", "action": "take",
                                    "channel": self.channel}}
        return self.request("/api/v1/exec", data)


def write(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False), encoding="utf8")


def ready(process, check):
    for _ in range(80):
        if process.poll() is not None:
            raise RuntimeError("test service exited before announcing readiness")
        try:
            result = check()
            if result:
                return result
        except OSError:
            pass
        time.sleep(0.2)
    raise TimeoutError("test service did not become ready")


def launch(stack, path, args, env):
    log = stack.enter_context(path.open("wb"))
    process = sp.Popen([*args, "start", "--foreground"], env=env, cwd=path.parent,
                       stdin=sp.DEVNULL, stdout=log, stderr=sp.STDOUT,
                       creationflags=getattr(sp, "CREATE_NO_WINDOW", 0))

    def stop():
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(10)
            except sp.TimeoutExpired:
                process.kill()
                process.wait()

    stack.callback(stop)
    return process


@contextmanager
def game(ois, oic):
    with tempfile.TemporaryDirectory(prefix="inventory-") as directory, ExitStack() as stack:
        root = Path(directory).resolve()
        database = root / "state.db"
        db = sqlite3.connect(database)
        db.row_factory = sqlite3.Row
        stack.callback(db.close)
        with db:
            db.execute("CREATE TABLE state (active,encounter,player,item,owner,remaining,taken)")
            db.execute("INSERT INTO state VALUES (1,?,?,?,?,1,0)",
                       (ENCOUNTER, PLAYER, ITEM, PLAYER))
        g = Game(root, db)
        env = {k: v for k, v in os.environ.items()
               if k.upper() in {"PATH", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "COMSPEC",
                                "PATHEXT", "LANG", "LC_ALL", "LD_LIBRARY_PATH"}}
        env.update(TMP=str(root), TEMP=str(root), TMPDIR=str(root), HOME=str(root),
                   USERPROFILE=str(root), TEST_GAME_HOST=secrets.token_urlsafe(32))
        write(root / "ois.yaml", {
            "version": 1, "state_dir": "server",
            "server": {"listen": g.url[7:], "public_url": g.url, "data_file": "server/config.json"},
            "admin": {"token_env": "TEST_GAME_ADMIN"},
            "channels": {g.channel: {"credential_env": "TEST_GAME_HOST", "expected_host_id": g.channel}},
            "instance_grants": [{"channel": g.channel, "app": "inventory", "actions": ["take"],
                                 "access": {"credential_env": "TEST_GAME_CONSUMER"}}],
        })
        server = launch(stack, root / "ois.log", [str(Path(ois).resolve()), "--config", str(root / "ois.yaml")],
                        dict(env, TEST_GAME_ADMIN=secrets.token_urlsafe(32), TEST_GAME_CONSUMER=g.token))
        g.identity = ready(server, lambda: g.request("/.well-known/loom-oi"))["instance_id"]

        write(root / "oic.yaml", {
            "version": 1, "state_dir": "client", "host": {"id": g.channel, "name": "Game"},
            "channel": {"id": g.channel}, "workspace_roles": {"filesystem": {"disabled": True}},
            "ois": {"url": g.url, "credential_env": "TEST_GAME_HOST", "instance_id": g.identity},
        })
        command = [str(Path(oic).resolve()), "--config", str(root / "oic.yaml"), "--json"]
        client = launch(stack, root / "oic.log", command, env)

        def ctl(*args):
            return sp.run([*command, *args], env=env, cwd=root, capture_output=True, timeout=25)

        stack.callback(ctl, "stop")
        ready(client, lambda: (root / "client" / "control.json").exists() and ctl("status").returncode == 0)
        package = root / "app"
        package.mkdir()
        (package / "worker.py").write_bytes(Path(__file__).read_bytes())
        write(package / "app.yaml", manifest(database))
        load = ctl("load", str(package / "app.yaml"))
        if load.returncode:
            raise RuntimeError((load.stdout + load.stderr).decode(errors="replace")[:250])

        def find():
            rows = g.request("/api/v1/consumer/instances")["instances"]
            return next((r["id"] for r in rows if r["app"] == "inventory" and r["ready"]), None)

        g.ref = ready(client, find)
        yield g


def verify(ois, oic):
    with game(ois, oic) as g:
        def reject(reason, **changes):
            before = g.inventory()
            try:
                result = g.invoke(dict(g.args, **changes))
            except HTTPError as error:
                with error:
                    result = json.load(error)
            assert reason in str(result), result
            assert g.inventory() == before

        reject("quantity_mismatch", quantity=2)
        reject("invalid_ownership", item="different")
        reject("stale_encounter", encounter="different")
        with g.db:
            g.db.execute("UPDATE state SET owner='other'")
        reject("invalid_ownership")
        with g.db:
            g.db.execute("UPDATE state SET owner=player")
        assert g.invoke(g.args)["result"] == {"taken": 1, "item": ITEM}
        reject("already_taken")
        assert g.inventory()["taken"] == 1 and g.inventory()["remaining"] == 0
        g.expire()
        reject("stale_encounter")
        print("OIS/OIC inventory passed: quantity, item, owner, encounter, use, replay, expiry")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ois", type=Path)
    parser.add_argument("--oic", type=Path)
    parser.add_argument("--worker", type=Path)
    options = parser.parse_args()
    if options.worker:
        worker(options.worker)
    elif options.ois and options.oic:
        verify(options.ois, options.oic)
    else:
        parser.error("provide --ois and --oic")
