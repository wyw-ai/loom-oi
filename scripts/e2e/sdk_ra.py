"""Exercise the embedded RA SDK via a real OIS and private Redis.
Supply --ra <loom-remote-agent checkout>, --ois <OIS executable>,
LOOM_TEST_BIN and LOOM_TEST_REDIS_URL. Uses only a local fixture model.
"""
import argparse
import json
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
    services = {}
    entries = []
    for name, app, actions in (
        ("one", "remote-agent", ["call_agent"]),
        ("home", "ra-home", ["list_directory", "read_file", "write_file"]),
    ):
        members = []
        for action in actions:
            source = {"channel": "ra-main", "app": app, "action": action}
            members.append({"name": action, "source": source})
            entries.append({"service": name, "action": action, "expected_source": source,
                            "principal": f"consumer:{name}:SDK_CONSUMER", "owner": "qa",
                            "agent_id": "a", "agents": ["a"]})
        services[name] = {"access": {"credential_env": "SDK_CONSUMER"}, "actions": members}
    event = {"channel": "ra-main", "app": "remote-agent", "event": "run_completed"}
    services["one"]["events"] = [{"name": "run_completed", "source": event}]
    conf = path / "ois.yaml"
    config = {
        "version": 1, "server": {"listen": url.split("//")[1], "public_url": url},
        "admin": {"token_env": "SDK_ADMIN"},
        "core": {"realm": realm, "endpoint": "ois", "redis_url_env": "SDK_REDIS",
                 "peers": {"ra": {"key_env": "SDK_KEY", "channel": "ra-main",
                                  "consumer_token_env": "SDK_CONSUMER"}}},
        "channels": {"ra-main": {"expected_host_id": "ra"}}, "services": services,
    }
    if args.events:
        import host_events_ra
        host_events_ra.configure(config, env)
        for entry in entries:
            if entry["service"] == "home":
                entry["principal"] = "consumer:home:HOME_ONLY"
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
    first = settings
    if args.failover:
        from sdk_cut import cut_before_receipt
        gate = cut_before_receipt(stack, env["SDK_REDIS"])
        settings.update(LOOM_DATABASE_URL=os.environ["LOOM_TEST_PG"], LOOM_WORK_LEASE_SECONDS="3")
        first = dict(settings, SDK_REDIS=gate.url, LOOM_ROLE="api")
    ra = stack.enter_context(Instance(first))
    ra.api("POST", "agents", {"id": "a"})
    ra.api("POST", "agents", {"id": "excluded"})
    catalog = url + "/api/v1/consumer/services"
    bearer = env["SDK_CONSUMER"]
    expected = 1 if args.events else 2
    eventually(lambda: len([s for s in request(catalog, token=bearer)["services"] if s["ready"]]) == expected)
    assert not request(catalog)["services"]
    if args.events:
        return host_events_ra.verify(args.events.resolve(), stack, path, env, url, ra, catalog)

    def call(action, data, reject=False, decision=None):
        entry = next(e for e in entries if e["action"] == action)
        body = {k: entry[k] for k in ("service", "action", "expected_source")}
        body["arguments"] = data
        if decision:
            body["idempotency_key"] = decision
        try:
            result = request(url + "/api/v1/exec", body, bearer)
        except HTTPError as e:
            if not reject or json.load(e)["error"]["code"] != "HOME_REJECTED":
                raise
            return
        assert not reject and result["call_id"]
        return result["result"]

    stream = Request(url + "/api/v1/consumer/events?service=one&event=run_completed",
                     headers={"Authorization": "Bearer " + bearer})
    with urlopen(stream, timeout=12) as events:
        delivered, exported = set(), set()
        for n in (1, 2):
            arguments = {"content": f"inbound {n}", "occasion_key": "same-place"}
            if n == 1 and args.failover:
                decision = "inbound-first"
                with ThreadPoolExecutor(max_workers=1) as pool:
                    pending = pool.submit(call, "call_agent", arguments, decision=decision)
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
                again = call("call_agent", arguments, decision=decision)
                assert again == result
                deliveries = ra.api("GET", "events/" + record["event_id"] + "/deliveries")
                assert [d["id"] for d in deliveries] == [did]
                print("After commit, before XADD: B returned the original Delivery and deduplicated the decision", did)
            else:
                result = call("call_agent", arguments)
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

    file = "agents/a/agent.yaml"
    assert call("list_directory", {"path": "."})["items"] == [file]
    before = call("read_file", {"path": file})
    revised = before["content"].replace("name: standard", "name: updated")
    assert revised != before["content"]
    change = {"path": file, "expected_revision": before["revision"], "content": revised}
    after = call("write_file", change)
    assert after["revision"] != before["revision"]
    assert ra.api("GET", "agents/a")["name"] == "updated"
    call("write_file", change, reject=True)
    call("read_file", {"path": "agents/excluded/agent.yaml"}, reject=True)
    call("read_file", {"path": "../agent.yaml"}, reject=True)
    assert call("read_file", {"path": file})["revision"] == after["revision"]
    print("Verified two deliveries, one Session, two SSE events and revision-checked HOME", session["id"])
    if args.failover:
        ra.stop()
        # The catalog can still advertise the same action when the allowed
        # caller changes. B's successor must honor current entry authorization.
        entries[0]["principal"] = "consumer:one:REPLACEMENT"
        settings["LOOM_OI_PEERS"] = json.dumps({identity: peer})
        ra = stack.enter_context(Instance(settings))
        try:
            call("call_agent", {"content": "after revocation", "occasion_key": "same-place"},
                 decision="revoked-decision")
            raise AssertionError("revoked caller created another delivery")
        except HTTPError as error:
            assert json.load(error)["error"]["code"] == "ENTRY_DENIED"
            error.close()
        assert len(ra.api("GET", "sessions/" + session["id"] + "/runs")) == 2
        print("The previous principal was denied after entry revocation.")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--ra", type=Path, required=True)
    p.add_argument("--ois", type=Path, required=True)
    mode = p.add_mutually_exclusive_group()
    mode.add_argument("--failover", action="store_true", help="require LOOM_TEST_PG and isolated loopback Redis")
    mode.add_argument("--events", type=Path, metavar="OIC", help="use two OIC processes and three local fixture apps")
    with tempfile.TemporaryDirectory(prefix="oi-sdk-") as tmp, ExitStack() as stack:
        run(p.parse_args(), Path(tmp), stack)
