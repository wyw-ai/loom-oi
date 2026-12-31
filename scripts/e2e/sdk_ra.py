"""Exercise the embedded RA SDK via a real OIS and private Redis.
Supply --ra <loom-remote-agent checkout>, --ois <OIS executable>,
LOOM_TEST_BIN and LOOM_TEST_REDIS_URL. Uses only a local fixture model.
Add --access <OIC executable> to exercise a delegated request with inventory.
"""
import argparse
import json
import hashlib
import os
import secrets
import sys
import tempfile
import threading
from contextlib import ExitStack
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen


def instance_ref(channel, host, app):
    raw = json.dumps([channel, host, app, app], separators=(",", ":")).encode()
    return "inst-" + hashlib.sha256(raw).hexdigest()[:30]


class Model(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        data = json.dumps({"choices": [{"message": {"role": "assistant", "content": "OK"},
                                         "finish_reason": "stop"}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(data)


def run(args, path, stack):
    sys.path.insert(0, str(args.ra.resolve() / "tests"))
    from harness import Instance, free_port
    from oi_workspace_e2e import launch, eventually, write
    from oi_onboarding_e2e import request

    realm = "sdk-" + secrets.token_hex(8)
    url = "http://127.0.0.1:" + str(free_port())
    env = dict(os.environ, SDK_CONSUMER=secrets.token_hex(32), SDK_KEY=secrets.token_hex(32),
               SDK_ADMIN=secrets.token_hex(32), SDK_REDIS=os.environ["LOOM_TEST_REDIS_URL"])
    app = "remote-agent"
    ref = instance_ref("ra-main", "ra", app)
    actions = ["dispatch", "track", "inspect", "access", "preview", "apply", "control"]
    entries = [
        {"instance_ref": ref, "action": action,
         "expected_source": {"channel":"ra-main", "app":app, "action":action},
         "principal": f"consumer:{ref}:SDK_CONSUMER", "owner":"qa", "agents":["a"],
         "service_principal": True, "fields":["name"],
         **({"agent_id":"a"} if action == "dispatch" else {})}
        for action in actions
    ]
    event = {"channel":"ra-main", "app":app, "event":"run_completed"}
    grants = [{"channel":"ra-main", "app":app, "actions":actions,
               "events":["run_completed"], "access":{"credential_env":"SDK_CONSUMER"}}]
    conf = path / "ois.yaml"
    config = {
        "version": 1, "server": {"listen": url.split("//")[1], "public_url": url},
        "admin": {"token_env": "SDK_ADMIN"},
        "core": {"realm": realm, "endpoint": "ois", "redis_url_env": "SDK_REDIS",
                 "peers": {"ra": {"key_env": "SDK_KEY", "channel": "ra-main",
                                  "consumer_token_env": "SDK_CONSUMER"}}},
        "channels": {"ra-main": {"expected_host_id": "ra"}}, "instance_grants": grants,
    }
    if args.events:
        import host_events_ra
        host_events_ra.configure(config, env, ref)
    write(conf, config)
    launch(stack, args.ois.resolve(), conf, env, path)
    identity = eventually(lambda: request(url + "/.well-known/loom-oi"))["instance_id"]
    model = ThreadingHTTPServer(("127.0.0.1", 0), Model)
    stack.callback(model.server_close)
    threading.Thread(target=model.serve_forever, daemon=True).start()
    stack.callback(model.shutdown)
    peer = {"realm": realm, "endpoint": "ois", "peer": "ra", "key_env": "SDK_KEY",
            "redis_url_env": "SDK_REDIS", "entries": entries,
            "exports": [{**event, "owner": "qa", "agent_id": "a"}]}
    settings = {
        "LOOM_REDIS_STREAM": f"loom:{realm}:events",
        "LOOM_NAMESPACE": realm, "LOOM_OI_PEERS": json.dumps({identity: peer}),
        "SDK_KEY": env["SDK_KEY"], "SDK_REDIS": env["SDK_REDIS"],
        "LOOM_MODEL_ROUTES": json.dumps({"test": {"base_url": f"http://127.0.0.1:{model.server_port}",
                                                   "model": "fixture"}}),
    }
    if args.access:
        from inventory import game
        inventory = stack.enter_context(game(args.ois, args.access))
        settings.update(LOOM_OI_LOCAL_URL=inventory.url, LOOM_OI_LOCAL_INSTANCE_ID=inventory.identity,
                        LOOM_OI_LOCAL_WORKSPACE_TOKEN=inventory.token, LOOM_OI_LOCAL_OWNER="qa")
        entry = next(e for e in entries if e["action"] == "access")
        entry["operations"] = ["capability.acquire"]
        settings["LOOM_OI_PEERS"] = json.dumps({identity: peer})
    first = settings
    if args.failover:
        from sdk_cut import cut_before_receipt
        gate = cut_before_receipt(stack, env["SDK_REDIS"])
        settings.update(LOOM_DATABASE_URL=os.environ["LOOM_TEST_PG"], LOOM_WORK_LEASE_SECONDS="3")
        first = dict(settings, SDK_REDIS=gate.url, LOOM_ROLE="api")
    ra = stack.enter_context(Instance(first))
    ra.api("POST", "agents", {"id": "a"})
    ra.api("POST", "agents", {"id": "excluded"})
    catalog = url + "/api/v1/consumer/instances"
    bearer = env["SDK_CONSUMER"]
    def ready():
        rows = request(catalog, token=bearer)["instances"]
        return next((s for s in rows if s["ready"] and s["id"] == ref), None)
    assert {a["name"] for a in eventually(ready)["actions"]} == set(actions)
    assert not request(catalog)["instances"]
    if args.events:
        return host_events_ra.verify(args.events.resolve(), stack, path, env, url, ra, catalog, ref)

    def call(action, data, reject=False, decision=None):
        entry = next(e for e in entries if e["action"] == action)
        body = {k: entry[k] for k in ("instance_ref", "action", "expected_source")}
        body["arguments"] = data
        if decision:
            body["idempotency_key"] = decision
        try:
            result = request(url + "/api/v1/exec", body, bearer)
        except HTTPError as e:
            if not reject or json.load(e)["error"]["code"] not in {"INVALID_ARGUMENT","ENTRY_DENIED","CONFLICT"}:
                raise
            return
        assert not reject and result["call_id"]
        return result["result"]

    stream = Request(url + f"/api/v1/consumer/events?instance_ref={ref}&event=run_completed",
                     headers={"Authorization": "Bearer " + bearer})
    with urlopen(stream, timeout=12) as events:
        delivered, exported = set(), set()
        for n in (1, 2):
            arguments = {"content": f"inbound {n}", "occasion_key": "same-place"}
            if n == 1 and args.failover:
                decision = "inbound-first"
                with ThreadPoolExecutor(max_workers=1) as pool:
                    pending = pool.submit(call, "dispatch", arguments, decision=decision)
                    assert gate.committed.wait(6), "expected a committed SDK receipt"
                    assert not pending.done(), "the reply reached OIS before the simulated crash"
                    did = gate.receipt["payload"]["result"]["delivery_id"]
                    record = ra.api("GET", "event-deliveries/" + did)
                    assert record["id"] == did
                    original_home = ra.home
                    ra.stop()
                    gate.release.set()
                    ra = stack.enter_context(Instance(settings))
                    assert original_home != ra.home
                    result = pending.result(timeout=8)
                assert result["delivery_id"] == did, "B did not recover the original response"
                again = call("dispatch", arguments, decision=decision)
                assert again == result
                deliveries = ra.api("GET", "events/" + record["event_id"] + "/deliveries")
                assert [d["id"] for d in deliveries] == [did]
                print("After commit, before XADD: B returned the original Delivery and deduplicated the decision", did)
            else:
                result = call("dispatch", arguments)
            delivered.add(result["delivery_id"])
            for line in events:
                if line.startswith(b"data: "):
                    message = json.loads(line[6:])
                    assert message["payload"] == {"status": "completed"}
                    exported.add(message["event_id"])
                    break
            session, = ra.api("GET", "sessions")
            assert len(ra.api("GET", "sessions/" + session["id"] + "/runs")) == n
            assert len(delivered) == len(exported) == n

    tracked = call("track", {"operation_id": result["operation_id"]})
    assert tracked["status"] == "completed" and tracked["session_id"] == session["id"]
    assert tracked.get("output", tracked.get("result")) == "OK" and not tracked.get("error")
    request_agent = {"resource":"agent", "target":"a"}
    before = call("inspect", request_agent)
    change = {**request_agent, "operation":"update", "desired":{"name":"updated"}}
    ready = call("preview", change)
    stale = call("preview", change)
    assert call("inspect", request_agent) == before
    after = call("apply", {"plan_ref":ready["plan_ref"]})
    assert after["revision"] != before["revision"]
    assert call("apply", {"plan_ref":ready["plan_ref"]}) == after
    assert ra.api("GET", "agents/a")["name"] == "updated"
    call("apply", {"plan_ref":stale["plan_ref"]}, reject=True)
    call("inspect", {"target":"excluded"}, reject=True)
    assert call("inspect", request_agent)["revision"] == after["revision"]
    if args.access:
        verify_access(ra, call, inventory, eventually)
    else:
        # Publishing this member alone does not delegate capability.acquire.
        request_read = {"target": "a", "session_id": session["id"], "ref": ref,
                        "actions": ["inspect"], "reason": "read the selected Agent"}
        call("access", request_read, reject=True)
        call("access", {**request_read, "target": "excluded"}, reject=True)
        call("access", {**request_read, "evidence": "current"}, reject=True)
    print("Verified seven members, two deliveries, two SSE events, tool access and revision checks", session["id"])
    if args.failover:
        ra.stop()
        # The catalog can still advertise the same action when the allowed
        # caller changes. B's successor must honor current entry authorization.
        entries[0]["principal"] = f"consumer:{ref}:REPLACEMENT"
        settings["LOOM_OI_PEERS"] = json.dumps({identity: peer})
        ra = stack.enter_context(Instance(settings))
        try:
            call("dispatch", {"content": "after revocation", "occasion_key": "same-place"},
                 decision="revoked-decision")
            raise AssertionError("revoked caller created another delivery")
        except HTTPError as error:
            assert json.load(error)["error"]["code"] == "ENTRY_DENIED"
            error.close()
        assert len(ra.api("GET", "sessions/" + session["id"] + "/runs")) == 2
        print("The previous principal was denied after entry revocation.")


def verify_access(ra, call, inventory, eventually):
    def admin(method, path, body=None, key=None):
        return ra.api(method, path, body, token="admin-token", key=key)

    def live_inventory():
        rows = admin("GET", "agents/a/capabilities?all=true")
        return next((r for r in rows if r["instance_ref"] == inventory.ref and r["ready"]), None)

    row = eventually(live_inventory)
    choice = {"ref": row["ref"], "actions": [row["actions"][0]["id"]]}
    def state(agent="a"):
        rows = admin("GET", f"agents/{agent}/access")["items"]
        return next(r for r in rows if r["ref"] == choice["ref"] and r["actions"] == choice["actions"])

    def decide(action):
        row = state()
        body = {"request_id": row["request_id"]} if row.get("pending") else {}
        return admin("POST", f"agents/a/access/{row['id']}/{action}", body, secrets.token_hex(8))

    # Both visibility and permission are per Agent. Explicitly expose the test
    # tool to the two fixture Agents, with no pending decision for either one.
    for agent in ("a", "excluded"):
        admin("PATCH", f"agents/{agent}", {"allowed_selection": [choice], "default_selection": []})
    assert decide("ask")["status"] == "ask"
    control = state("excluded")["status"]
    session = ra.api("POST", "sessions", {"agent_id": "a"})
    second = ra.api("POST", "sessions", {"agent_id": "a"})
    other = ra.api("POST", "sessions", {"agent_id": "excluded"})
    fixed = ra.api("POST", "sessions", {"agent_id": "a", "selection": []})
    target = {"target": "a", "session_id": session["id"]}
    proposal = {**target, **choice, "reason": "take an item from the player's inventory"}
    for invalid in ({"target": "excluded"}, {"session_id": fixed["id"]},
                    {"session_id": other["id"]}, {"ref": "not-visible"},
                    {"actions": ["missing"]}, {"actions": ["take", "list"]},
                    {"ref": "admin", "actions": ["remote_agent.apply"]},
                    {"ref": "builtin", "actions": ["harness.inspect"]},
                    {"evidence": "current"}, {"scope": "persistent"},
                    {"resource": inventory.args}, {"operation": "revoke"},
                    {"operation": "ban"}, {"operation": "allow"}):
        call("access", {**proposal, **invalid}, reject=True)
    assert state()["status"] == "ask" and not state().get("pending")

    pending = call("access", proposal, decision="proposal-one")
    assert pending["status"] == "ask" and pending["pending"]
    assert call("access", proposal, decision="proposal-one") == pending
    assert state()["request_id"] == pending["request_id"]
    again = {**proposal, "session_id": second["id"]}
    foreign = call("access", again)
    assert foreign["pending"] and not {"reason", "request_id"}.intersection(foreign)
    assert state()["request_id"] == pending["request_id"]
    assert decide("deny")["status"] == "ask" and not state().get("pending")
    fresh = call("access", proposal, decision="proposal-two")
    assert fresh["status"] == "ask" and fresh["pending"]
    assert fresh["request_id"] != pending["request_id"]
    assert decide("allow")["status"] == "allow"
    # A different session sees the same tool permission, never the other Agent's.
    assert call("access", again)["status"] == "allow"
    assert decide("ban")["status"] == "ban"
    blocked = call("access", again)
    assert blocked["status"] == "ban" and not blocked.get("pending")
    assert not state().get("pending")
    assert state("excluded")["status"] == control
    assert inventory.inventory()["taken"] == 0
    print("Delegated tool access passed: ask, deny, re-request, allow across sessions, ban and caller isolation")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--ra", type=Path, required=True)
    p.add_argument("--ois", type=Path, required=True)
    mode = p.add_mutually_exclusive_group()
    mode.add_argument("--failover", action="store_true", help="require LOOM_TEST_PG and isolated loopback Redis")
    mode.add_argument("--events", type=Path, metavar="OIC", help="use two OIC processes and three local fixture apps")
    mode.add_argument("--access", type=Path, metavar="OIC", help="test delegated access against a local inventory")
    with tempfile.TemporaryDirectory(prefix="oi-sdk-") as tmp, ExitStack() as stack:
        run(p.parse_args(), Path(tmp), stack)
