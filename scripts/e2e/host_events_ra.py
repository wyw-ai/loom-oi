"""Fixture workers and end-to-end assertions for sdk_ra.py --events <oic>.
No third-party messaging account is contacted. All transports, SDK, OIS, OIC
and RA processes are real; the three test Apps and model are local fixtures.
"""
import json
import os
import secrets
import subprocess
import sys
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from sdk_ra import instance_ref


APPS = {"wechat": ("sender", "emit"), "today-use": ("receiver", "record_message"),
        "rules": ("receiver", "listen")}
SOURCE = {"channel": "ra-main", "app": "remote-agent", "action": "dispatch"}


def ref(app):
    return instance_ref(APPS[app][0], APPS[app][0], app)


def worker(app, log):
    def send(**frame):
        print(json.dumps(frame), flush=True)

    def record(item):
        with log.open("a", encoding="utf-8") as file:
            print(json.dumps(item), file=file)

    pending = {}
    for line in sys.stdin:
        frame = json.loads(line)
        kind, call = frame["type"], frame.get("call_id")
        if kind == "start":
            send(type="ready", protocol=1, handlers=[APPS[app][1]])
        elif kind == "invoke":
            assert frame["handler"] == APPS[app][1]
            if app == "today-use":  # v1 has no event or subscription protocol.
                assert set(frame["input"]) == {"text"}
                record(frame["input"])
                send(type="result", call_id=call, result="recorded")
                continue
            child = secrets.token_hex(16)
            pending[child] = call
            if app == "wechat":
                msg = frame["input"]
                send(type="publish", call_id=child, parent_call_id=call, event="incoming",
                     event_id=msg["id"], payload={"sender": "alice", "content": msg["text"]})
            else:
                send(type="subscribe", call_id=child, parent_call_id=call,
                     instance_ref=ref("wechat"), event="incoming")
        elif kind == "event":
            assert app == "rules" and frame["subscription_id"]
            msg = frame["payload"]
            if "startup error" not in msg["content"]:
                record({"skipped": msg["content"]})
                send(type="result", call_id=call, result=True)
                continue
            child = "rule-" + frame["event_id"]
            pending[child] = call
            send(type="request", target="instance", instance_ref=instance_ref("ra-main","ra","remote-agent"), action="dispatch",
                 expected_source=SOURCE, call_id=child,
                 input={"content": msg["content"], "occasion_key": msg["sender"]})
        elif kind in ("result", "error"):
            if kind == "error" or call.startswith("rule-"):
                record(frame)
            frame["call_id"] = pending.pop(call)
            send(**frame)
        else:
            raise RuntimeError(kind)


def configure(config, env, remote):
    for host in ("sender", "receiver"):
        credential = "CHANNEL_" + host.upper()
        env[credential] = secrets.token_hex(32)
        config["channels"][host] = {"expected_host_id": host, "credential_env": credential}
    config["channels"]["receiver"]["app_consumers"] = {
        "rules": {"credential_env": "SDK_CONSUMER", "instances": [ref("wechat"), remote]}}
    for app, (host, action) in APPS.items():
        grant = {"channel":host, "app":app, "access":{"credential_env":"SDK_CONSUMER"},
                 "actions":[action]}
        if app=="wechat":
            grant["events"] = ["incoming"]
        config["instance_grants"].append(grant)
    config["subscriptions"] = {"wechat-to-today": {
        "source": {"instance_ref": ref("wechat"), "event": "incoming"},
        "target": {"instance_ref": ref("today-use"), "action": "record_message"},
        "credential_env": "SDK_CONSUMER", "input_mapping": {"text": "content"}}}
    env["RECORD_ONLY"] = secrets.token_hex(32)
    config["instance_grants"].append({"channel":"receiver","app":"today-use",
        "actions":["record_message"],"access":{"credential_env":"RECORD_ONLY"}})


def verify(oic, stack, path, env, url, ra, catalog, remote):
    from oi_onboarding_e2e import request
    from oi_workspace_e2e import eventually, launch, write

    def schema(*fields):
        return {"type": "object", "properties": {name: {"type": "string"} for name in fields}}

    def entries(app):
        file = path / (app + ".log")
        return [json.loads(r) for r in file.read_text().splitlines()] if file.exists() else []

    for host in ("sender", "receiver"):
        root = path / host
        cfg = root / "oic.yaml"
        key = "CHANNEL_" + host.upper()
        write(cfg, {"version": 1, "host": {"id": host}, "channel": {"id": host},
                    "ois": {"url": url, "credential_env": key}})
        # No SDK keys, remote consumer credentials or database URLs on devices.
        local = dict(os.environ, **{key: env[key]})
        local.pop("LOOM_TEST_REDIS_URL", None)
        launch(stack, oic, cfg, local, root)
        ctl = [str(oic), "--config", str(cfg)]
        eventually(lambda: request(url + "/api/v1/channels/" + host,
                                   token=env["SDK_ADMIN"])["online"])
        for app, (owner, action) in APPS.items():
            if host != owner:
                continue
            inputs = {"wechat": schema("id", "text"), "today-use": schema("text"), "rules": schema()}
            app_file = root / app / "app.yaml"
            manifest = {
                "version": 1 if app == "today-use" else 2,
                "app": {"code": app}, "runtime": {"command": [
                    sys.executable, str(Path(__file__).resolve()), app, str(path / (app + ".log"))]},
                "actions": {action: {"description": action, "input_schema": inputs[app]}}}
            if app == "wechat":
                manifest["events"] = {"incoming": {"payload_schema": schema("sender", "content")}}
            write(app_file, manifest)
            subprocess.run(ctl + ["install", str(app_file), "--run"], env=local, check=True,
                           stdout=subprocess.PIPE, timeout=15)

    bearer = env["SDK_CONSUMER"]
    eventually(lambda: sum(s["ready"] for s in request(catalog, token=bearer)["instances"]) == 4)
    assert len(request(catalog, token=env["RECORD_ONLY"])["instances"]) == 1

    catalog_rows = {r["id"]:r for r in request(catalog, token=bearer)["instances"]}

    def invoke(app, **args):
        row = catalog_rows[ref(app)]
        action, = row["actions"]
        assert action["name"] == APPS[app][1]
        return request(url + "/api/v1/exec", {"instance_ref": row["id"], "action": action["name"],
                                              "expected_source": action["source"],
                                              "expected_revision":row.get("revision",""),
                                              "arguments": args}, bearer)["result"]

    def stream(name, event, token):
        query = f"/api/v1/consumer/events?instance_ref={name}&event={event}"
        return urlopen(Request(url + query, headers={"Authorization": "Bearer " + token}), timeout=12)

    assert invoke("rules")["subscription_id"]
    ordinary, failure = "good morning", "startup error on Windows"
    with stream(remote, "run_completed", bearer) as runs:
        assert not invoke("wechat", id="msg-1", text=ordinary)["duplicate"]
        eventually(lambda: entries("today-use") and entries("rules"))
        assert entries("today-use") == [{"text": ordinary}]
        assert entries("rules") == [{"skipped": ordinary}]
        assert not ra.api("GET", "sessions")
        assert not invoke("wechat", id="msg-2", text=failure)["duplicate"]
        assert invoke("wechat", id="msg-2", text=failure)["duplicate"]
        eventually(lambda: len(entries("today-use")) == 2 and len(entries("rules")) == 2)
        result = entries("rules")[1]
        assert result["type"] == "result", result
        did = result["result"]["delivery_id"]
        assert ra.api("GET", "event-deliveries/" + did)["id"] == did
        completion = next(json.loads(line[6:]) for line in runs if line.startswith(b"data: "))
        assert completion["payload"] == {"status": "completed"}

    for name, event in ((ref("wechat"), "incoming"), (remote, "run_completed")):
        try:
            with stream(name, event, env["RECORD_ONLY"]):
                raise AssertionError("unauthorized event stream opened")
        except HTTPError as error:
            with error:
                assert error.code == 403 and json.load(error)["error"]["code"] == "FORBIDDEN"
    assert entries("today-use") == [{"text": ordinary}, {"text": failure}]
    assert len(entries("rules")) == 2
    session, = ra.api("GET", "sessions")
    run, = ra.api("GET", "sessions/" + session["id"] + "/runs")
    assert run["status"] == "completed"
    print("Two v1 Actions, one rule match, one Delivery, one completed Run, "
          "one duplicate suppressed, two forbidden SSE subscriptions.", did, run["id"])


if __name__ == "__main__":
    worker(sys.argv[1], Path(sys.argv[2]))
