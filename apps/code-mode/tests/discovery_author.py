"""Model-authored Lua movement on fresh synthetic workers, with replay and an independent holdout."""

import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import tempfile
import time
from urllib.request import Request, ProxyHandler, build_opener
import uuid

from continuous_worker import Discovery, DEPS, Worker


@contextmanager
def local_author(model, server):
    """Launch an isolated CPU-only, loopback-only server. Never attach to an existing model."""
    server = server.resolve(strict=True)
    model = model.resolve(strict=True)
    if model.suffix.lower() != ".gguf":
        raise ValueError("expected a local GGUF")
    common = {k: v for k, v in os.environ.items() if k.upper() in
              {"WINDIR", "SYSTEMROOT", "PATH", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"}}
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    endpoint = f"http://127.0.0.1:{port}/v1"
    client = build_opener(ProxyHandler({}))
    token = secrets.token_urlsafe(32)
    headers = {"Content-Type": "application/json", "Authorization": "Bearer " + token}
    with tempfile.TemporaryDirectory() as folder, (Path(folder) / "server.log").open("wb") as log:
        secret = Path(folder) / "key"
        secret.write_text(token, encoding="ascii")
        command = [server, "--offline", "--no-ui", "--host", "127.0.0.1", "--port", str(port),
                   "--api-key-file", secret, "--model", model, "--alias", "selector",
                   "--ctx-size", "8192", "--parallel", "1", "--jinja", "--reasoning", "off",
                   "--temp", "0", "--seed", "245", "--device", "none", "--n-gpu-layers", "0",
                   "--no-op-offload", "--threads", "8"]
        process = subprocess.Popen(command, cwd=folder, env=common, stdout=log, stderr=log)

        def generate(prompt):
            request = dict(model="selector", messages=[dict(role="user", content=prompt)],
                           temperature=0, max_tokens=700)
            req = Request(endpoint + "/chat/completions", json.dumps(request).encode(), headers)
            with client.open(req, timeout=240) as response:
                msg = json.load(response)["choices"][0]
            if msg["finish_reason"] != "stop":
                raise RuntimeError("model answer truncated")
            return msg["message"]["content"].strip()

        try:
            until = time.monotonic() + 120
            while process.poll() is None and time.monotonic() < until:
                try:
                    with client.open(Request(endpoint + "/models", headers=headers), timeout=2) as response:
                        if any(m["id"] == "selector" for m in json.load(response)["data"]):
                            break
                except OSError:
                    time.sleep(.2)
            else:
                raise RuntimeError("local llama.cpp failed to start")
            secret.unlink(missing_ok=True)
            yield generate
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


API = """Write the body of a Lua 5.4 function choose(view) for a simulated tile controller.
Return Lua statements only, no enclosing function declaration and no explanation. Under 15 lines.
view.moves is an unordered array of legal moves. Every move is already safe and brings us closer.
Each move m has m.key (an opaque string), m.dx and m.dy (numeric changes to our position).
Horizontal moves have nonzero dx. Vertical moves have nonzero dy. Each move is on a single axis.
Return the preferred move's key. If only one move exists, always use it. Return nil if empty.
Use ipairs. Do not hardcode key names. No tools."""
INITIAL = "For the first trial try horizontal alignment first. Always prefer horizontal moves over vertical moves."
REVISION = """Review your previous code and actual playback below. We lost the target when it moved
vertically onto our tile. Change the movement preference so we approach from the side, leaving
a horizontal gap. Give vertical movement higher priority than horizontal movement. Rewrite the full body."""
REVIEW = """审查以下隔离模拟的事实。请只根据三份记录对比第一版、修订版和另一视角复测。
分别检查第4到7帧的输入和第16到20帧的状态。说明最后状态、步数、改写效果和仍缺少的证据。
用中文不超过180字，不用再写代码。"""


def assemble(source, response):
    body = re.sub(r"^```(?:lua)?\s*|\s*```$", "", response.strip(), flags=re.I).strip()
    if body.startswith("function choose(view)") or body.startswith("local function choose(view)"):
        body = re.sub(r"^(?:local )?function choose\(view\)\s*|\s*end$", "", body).strip()
    if not body or len(body) > 4096:
        raise ValueError("empty or excessive response")
    head, remainder = source.split("-- BEGIN SELECTOR")
    _, tail = remainder.split("-- END SELECTOR")
    return head + "-- BEGIN SELECTOR\n" + body + "\n    -- END SELECTOR" + tail


def preview(worker, source, learned, clip, stage):
    doc = dict(id="walk", expected_revision=worker.revision, description="Track a demonstrated pattern",
               schema=dict(input={"type": "object"}, output={"type": "object"}), code=source, dependencies=DEPS)
    worker.revision = worker.call("save_program", doc)["revision"]
    first = clip["frames"][0]
    trial = dict(observation=first, settings=learned, intent={}, state={}, step_seq=1)
    # test_program cannot touch any device. Change the key names for the
    # replay so no fixed key literal can pass as an inferred direction.
    options = [dict(m, key=f"option-{i}") for i, m in enumerate(learned["moves"])]
    trial["settings"] = dict(learned, moves=options)
    for index in (1, 2):
        trial["observation"] = dict(first, frame_seq=index)
        reply = worker.call("test_program", dict(id="walk", revision=worker.revision, input=trial))
        if reply["children"]:
            raise ValueError("unexpected child request")
        result = reply["result"]
        trial["state"] = result["state"]
        if index == 1 and "keys" in result:
            raise ValueError("moved before confirming the observation")
    proposed = next((m for m in options if [m["key"]] == result.get("keys")), None)
    if proposed is None or not proposed["dx" if stage == 1 else "dy"]:
        expected = "horizontal" if stage == 1 else "vertical"
        raise ValueError(f"Expected {expected} motion, got {proposed}. In this replay the target starts at "
                         f"({result['state'].get('from_x',result['state'].get('x'))}, "
                         f"{result['state'].get('from_y',result['state'].get('y'))}). "
                         "Use abs(view.x - m.dx) + abs(view.y - m.dy). "
                         "Compare each m numerically, never compare against fixed key names.")
    # Even if generated code assumes a nonempty array, the surrounding
    # controller must hold still when no movement is currently allowed.
    trial["settings"]["moves"] = []
    trial["state"] = dict(frame=1, x=result["state"]["from_x"], y=result["state"]["from_y"])
    empty = worker.call("test_program", dict(id="walk", revision=worker.revision, input=trial))
    assert empty["result"]["summary"] == "no clear approach" and "keys" not in empty["result"]
    worker.call("publish_program", dict(id="walk", revision=worker.revision))


def run_trial(worker, learned, scene):
    """Publish to an independent virtual process; replay every observation without devices."""
    op = uuid.uuid4().hex
    root = Path(worker.root) / op
    root.mkdir()
    worker.screen = Worker(worker.device, dict(output_root=str(root), action_surface=worker.surface, sandbox_scene=scene))
    worker.addCleanup(worker.screen.close)
    worker.messages.clear()
    worker.observations.clear()
    worker.op = op
    worker.grant.update(operation_id=op, revision=worker.revision, expires_at_ms=int(time.time() * 1000) + 9000)
    worker.args.update(operation_id=op, revision=worker.revision, input=learned)
    worker.call("start_program", worker.args)
    worker.until(lambda r: r["rounds"] >= 20)
    final = worker.call("stop_program")
    assert final["fenced"] and final["release_confirmed"] and final["steps"] == final["device_steps"]
    steps = {args["frame_ref"]: args for action, args in worker.messages if action == "input_step"}
    state, trace = {}, []
    for view in worker.observations[:20]:
        trial = dict(observation=view, settings=learned, state=state, intent={}, step_seq=view["observed_after_step"] + 1)
        reply = worker.call("test_program", dict(id="walk", revision=worker.revision, input=trial))
        assert not reply["children"]
        result = reply["result"]
        got = steps.get(view["frame_ref"], {}).get("keys")
        assert got == result.get("keys")
        state = result.get("state", {})
        trace.append([view["frame_seq"], result["summary"], got, state.get("from_x", state.get("x")),
                      state.get("from_y", state.get("y"))])
    assert len(trace) == 20 and all(not row[2] for row in trace if row[1] != "approaching")
    # The reviewer receives only frame summaries and measured effects.
    return dict(revision=worker.revision, steps=final["steps"], observed_after_step=final["observed_after_step"],
                release_confirmed=final["release_confirmed"], frame_gaps=final["frame_seq"] - final["rounds"],
                columns=["frame", "status", "keys", "relative_x", "relative_y"], replay=trace)


def experiment(ask, record):
    Discovery.setUpClass()
    fixture = Discovery("test_trial_one")
    try:
        fixture.setUp()
        clips = fixture.lessons()
        learned = fixture.learn(clips)
        record("calibration", learned)
        vectors = [[m["dx"], m["dy"]] for m in learned["moves"]]
        prompt = API + "\n" + INITIAL + "\nMovement vectors learned from demonstrations\n" + json.dumps(vectors)
        reports = []
        for stage in (1, 2):
            for attempt in range(3):
                response = ask(prompt)
                record(f"generation-{stage}-{attempt + 1}", dict(prompt=prompt, response=response))
                try:
                    source = assemble(fixture.code, response)
                    preview(fixture, source, learned, clips[0], stage)
                    break
                except (AssertionError, ValueError, KeyError) as err:
                    record(f"failure-{stage}-{attempt + 1}", dict(reason=str(err)[:450]))
                    prompt += "\n上一版\n" + response + "\n回放失败，请修复并只输出函数体。\n" + str(err)[:450]
            else:
                raise RuntimeError("model did not pass offline replay")
            record(f"revision-{stage}", dict(revision=fixture.revision, source=source,
                                            sha256=hashlib.sha256(source.encode()).hexdigest()))
            result = run_trial(fixture, learned, "trial-one")
            record(f"trial-{stage}", result)
            reports.append(result)
            prompt = API + "\n" + REVISION + "\n" + response + "\n" + json.dumps(result)
        assert reports[0]["revision"] != reports[1]["revision"]
        assert all(row[1] == "lost" for row in reports[0]["replay"][15:])
        assert reports[1]["replay"][-1][1] == "holding"
        # The second view is never used in generating or repairing the code.
        repeat = run_trial(fixture, learned, "trial-two")
        assert repeat["revision"] == reports[1]["revision"] and repeat["replay"][-1][1] == "holding"
        for report in (reports[1], repeat):
            assert report["steps"] == report["observed_after_step"] == 7
            assert report["frame_gaps"] == 0
            assert all(not row[2] for row in report["replay"][3:8])
            assert report["replay"][15][1] == "motion changed"
            assert report["replay"][16][2]
            assert all(row[1] == "holding" for row in report["replay"][17:])
        record("holdout", repeat)
        record("review", ask(REVIEW + "\n" + json.dumps(reports + [repeat])))
    finally:
        fixture.doCleanups()
        Discovery.doClassCleanups()


def check_recording(output, replay):
    # Compare the immutable source and the entire 20-frame trajectory for
    # all three operations. The progress poll and wall clock are excluded.
    names = ("revision-1", "revision-2", "trial-1", "trial-2", "holdout")
    measured = {}
    for name in names:
        obj = json.loads((output / (name + ".json")).read_text(encoding="utf8"))
        data = json.dumps(obj, sort_keys=True, separators=(",", ":")).encode()
        measured[name] = hashlib.sha256(data).hexdigest()
    if replay:
        expected = json.loads((replay / "checks.json").read_text(encoding="utf8"))
        if measured != expected:
            raise RuntimeError("published source or measured playback differs from the recording")
    (output / "checks.json").write_text(json.dumps(measured, indent=2), encoding="utf8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--gguf", type=Path)
    parser.add_argument("--server", type=Path)
    parser.add_argument("--replay", type=Path)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if not __debug__:
        parser.error("Run with assertions enabled")
    args.output.mkdir(exist_ok=False, parents=True)

    def record(name, data):
        (args.output / (name + ".json")).write_text(json.dumps(data, ensure_ascii=False, indent=2), encoding="utf8")
        print(name, data if name == "review" else "", flush=True)

    if args.replay:
        files = sorted(args.replay.glob("generation-*.json"))
        responses = iter(json.loads(p.read_text(encoding="utf8"))["response"] for p in files)
        record("origin", dict(mode="replay"))
        experiment(lambda prompt: "离线重放，未再次请求模型评审。" if prompt.startswith(REVIEW) else next(responses), record)
    elif args.gguf and args.server:
        record("origin", dict(mode="local-cpu", model=args.gguf.name, runtime=args.server.name))
        with local_author(args.gguf, args.server) as ask:
            experiment(ask, record)
    else:
        parser.error("supply --gguf and --server, or --replay")
    check_recording(args.output, args.replay)
