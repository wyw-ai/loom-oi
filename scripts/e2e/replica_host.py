"""Linux half of replica_device.py, using a preloaded Kit release and an empty private directory."""
import argparse
import json
import os
from contextlib import ExitStack
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time


def docker(*args):
    return subprocess.check_output(["docker", *args], text=True, timeout=35).strip()


def run(args):
    root = args.private.absolute()
    if (os.name != "posix" or root != root.resolve() or not root.is_dir()
            or root.stat().st_uid != os.getuid() or root.stat().st_mode & 0o777 != 0o700
            or not re.fullmatch(r"/[A-Za-z0-9_./-]+", str(root)) or any(root.iterdir())):
        raise ValueError("Use an empty private 0700 host directory owned by the test user")
    images = json.loads(args.lock.read_text(encoding="utf8"))["images"]
    for name in ("runtime", "postgres", "redis"):
        if not re.fullmatch("sha256:[0-9a-f]{64}", images[name]):
            raise ValueError("Use an exact release lock")
    with ExitStack() as stack:
        relay = root / "relay"
        relay.mkdir()
        stack.callback(relay.rmdir)
        relay.chmod(0o777)  # Container UID and SSH user share only the sockets in this private parent.
        for name in ("b", "c"):
            stack.callback((relay / f"ois-{name}.sock").unlink, missing_ok=True)
        example = Path(stack.enter_context(tempfile.TemporaryDirectory(dir=root)))
        (example / "tests").mkdir()
        shutil.copyfile(Path(__file__).with_name("replica_ra.py"), example / "replica_ra.py")
        for name in ("harness.py", "oi_workspace_e2e.py"):
            shutil.copyfile(args.ra / "tests" / name, example / "tests" / name)
        example.chmod(0o755)
        for path in example.rglob("*"):
            path.chmod(0o755 if path.is_dir() else 0o444)

        def start(*flags):
            handle = docker("run", "--rm", "--pull=never", "-d", *flags)
            if not re.fullmatch("[0-9a-f]{64}", handle):
                raise RuntimeError("Missing private container ID")
            stack.callback(subprocess.run, ["docker", "stop", "-t", "4", handle],
                           stdout=subprocess.DEVNULL, timeout=30, check=True)
            return handle
        pg = start("--network", "none", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
                   "--tmpfs", "/var/lib/postgresql/data:rw,size=256m", images["postgres"])
        net = ("--network", "container:" + pg)
        start(*net, "--tmpfs", "/data:rw,size=128m", images["redis"])
        for _ in range(80):
            if subprocess.run(["docker", "exec", pg, "pg_isready", "-h", "127.0.0.1", "-U", "postgres"],
                              stdout=subprocess.DEVNULL, timeout=5).returncode == 0:
                break
            time.sleep(.25)
        else:
            raise TimeoutError("Disposable PostgreSQL")
        db = "postgresql://postgres@127.0.0.1:5432/postgres"
        subprocess.run([
            "docker", "run", "--rm", "-i", "--init", "--pull=never", "--user", "10001:10001",
            *net, "--cap-drop", "ALL", "--read-only", "--security-opt", "no-new-privileges",
            "--tmpfs", "/tmp:rw,exec,size=225m,mode=1777",
            "-v", f"{example}:/example:ro", "-v", f"{relay}:/relay",
            "-e", "HOME=/tmp", "-e", f"LOOM_TEST_POSTGRES_URL={db}",
            "-e", "LOOM_TEST_REDIS_URL=redis://127.0.0.1:6379",
            "-e", "LOOM_TEST_BIN=/opt/loom/loom-remote-agent/target/debug/loom-harness",
            "--entrypoint", "python", images["runtime"], "-B", "-u", "/example/replica_ra.py",
            "--ra", "/example", "--bin", "/opt/loom/loom-one/target/one-workbench", "--paired", "/relay",
        ], check=True, timeout=210)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("ra", "lock", "private"):
        parser.add_argument("--" + name, required=True, type=Path)
    run(parser.parse_args())
