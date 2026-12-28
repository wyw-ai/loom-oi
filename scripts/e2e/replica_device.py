"""Windows half of a two-machine test. The server command uses private SSH forwards.

Supply --ra, --bin, --ports B C and, after --, a command executing replica_ra.py
--paired on the Linux test server. The command must forward the two loopback ports
to ois-b.sock and ois-c.sock respectively. No personal OIC configuration is read.
"""
import argparse
from contextlib import ExitStack
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import threading

from replica_ra import request, start_device


def exercise(args, folder, stack):
    sys.path.insert(0, str(args.ra.resolve() / "tests"))
    from oi_workspace_e2e import eventually
    root = Path(__file__).resolve().parents[2]
    exe = args.bin.absolute() / "oic.exe"
    files = folder / "files"
    files.mkdir()
    manifests = {}
    for name, binary, source, target in (
        ("filesystem", "filesystem.exe", "./runtime/oiapp-filesystem", "runtime/oiapp-filesystem.exe"),
        ("code-mode", "loom-code-mode.exe", "./loom-code-mode", "loom-code-mode.exe"),
    ):
        app = folder / name
        (app / target).parent.mkdir(parents=True)
        shutil.copy2(args.bin / binary, app / target)
        manifest = (root / "apps" / name / "app.yaml").read_text(encoding="utf8")
        if manifest.count("[" + source + "]") != 1:
            raise RuntimeError("Review package runtime")
        path = app / "app.yaml"
        path.write_text(manifest.replace("[" + source + "]", "[./" + target + "]"), encoding="utf8")
        manifests[name] = path
    key = secrets.token_hex(32)
    server = stack.enter_context(subprocess.Popen(
        args.server[1:], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf8"
    ))
    timer = threading.Timer(240, server.kill)
    timer.start()
    stack.callback(timer.cancel)
    stack.callback(lambda: server.kill() if server.poll() is None else None)

    def tell(value):
        server.stdin.write(value + "\n")
        server.stdin.flush()

    def receive(start):
        for line in server.stdout:
            if line.startswith(start):
                return line.strip().split()
            if line.startswith("OIS ") and "verified native file content" in line:
                print(line.strip(), flush=True)
        raise RuntimeError("Linux test controller closed before " + start)

    tell(key)
    for i, port in enumerate(args.ports):
        _, index, marker = receive("CONNECT ")
        if int(index) != i or not re.fullmatch("[a-f0-9]{40}", marker):
            raise RuntimeError("Invalid test step")
        (files / "hello.txt").write_text(marker, encoding="utf8")
        url = "http://127.0.0.1:" + str(port)
        eventually(lambda: request(url + "/.well-known/loom-oi")["product"] == "loom-oi", 15)
        with start_device(exe, folder, url, key, manifests, i == 0):
            tell("ready")
            if receive("DISCONNECT ") != ["DISCONNECT", str(i)]:
                raise RuntimeError("Unexpected disconnect")
        tell("closed")
    server.stdin.close()
    if server.wait(timeout=45):
        raise RuntimeError("Controller failed to verify both reads")
    print("PASS Windows device and same RA Session after OIS transfer")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin", type=Path, required=True)
    parser.add_argument("--ra", type=Path, required=True)
    parser.add_argument("--ports", type=int, nargs=2, required=True)
    parser.add_argument("server", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if len(set(args.ports)) != 2 or any(p < 1 or p > 65535 for p in args.ports):
        parser.error("Use two distinct local forwarding ports")
    if len(args.server) < 2 or args.server[0] != "--" or os.name != "nt":
        parser.error("Use on Windows with -- followed by the SSH test command")
    with tempfile.TemporaryDirectory(prefix="device-") as tmp, ExitStack() as stack:
        exercise(args, Path(tmp), stack)
