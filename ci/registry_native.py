"""Native OI builds. Run on the same OS and architecture as the published worker."""
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform as host
import stat
import subprocess
import sys
import tarfile
import tempfile
from threading import Timer
import zipfile

import yaml


def _browser_archive(archive, platform, commit):
    # Read the output of the app's packaging task, never its mutable build directory.
    files = {}
    prefix = f"browser-{platform}-x64/"

    def add(filename, data, mode):
        path = filename.removeprefix(prefix)
        if (filename == path or not path or path in files or ":" in path or "\\" in path
                or path.startswith("/") or ".." in path.split("/") or str(PurePosixPath(path)) != path):
            raise ValueError("unexpected Browser package entry")
        files[path] = data, 0o755 if mode & 0o111 else 0o644

    if platform == "linux":
        with tarfile.open(archive, "r|gz") as package:
            for entry in package:
                if entry.isreg():
                    add(entry.name, package.extractfile(entry).read(), entry.mode)
                elif not entry.isdir():
                    raise ValueError("unsupported Browser tar entry")
    else:
        with zipfile.ZipFile(archive) as package:
            for entry in package.infolist():
                if stat.S_ISLNK(entry.external_attr >> 16):
                    raise ValueError("unsupported Browser ZIP link")
                if not entry.is_dir():
                    add(entry.filename, package.read(entry), entry.external_attr >> 16)

    node = "runtime/node.exe" if platform == "windows" else "runtime/node"
    for key in ("LICENSES/Node-LICENSE", "LICENSES/Chromium-credits.html", "LICENSES/Chromium-terms.html",
                "checksums.txt", "release-lock.json", "app.yaml", "worker/main.cjs", node):
        if key not in files or not files[key][0]:
            raise ValueError(f"missing Browser file: {key}")
    expected = {hashlib.sha256(data).hexdigest() + "  " + path
                for path, (data, _) in files.items() if path != "checksums.txt"}
    if sorted(expected) != sorted(files["checksums.txt"][0].decode().splitlines()):
        raise ValueError("Browser checksums mismatch")
    lock = json.loads(files["release-lock.json"][0])
    if (lock["source_commit"] != commit or lock["platform"] != platform or lock["arch"] != "x64"
            or lock["node_sha256"] != hashlib.sha256(files[node][0]).hexdigest()):
        raise ValueError("unexpected Browser release lock")
    return files


def _browser(src, platform, commit):
    npm = "npm.cmd" if platform == "windows" else "npm"
    # The app's package task launches the sandboxed, locked Chromium and records
    # its actual version, terms and credits. Do not fall back to a system browser.
    for args in (["ci", "--ignore-scripts", "--no-audit", "--no-fund"],
                 ["run", "install-browser"], ["run", "package"]):
        subprocess.run([npm, *args], cwd=src, env=dict(os.environ, OI_SOURCE_COMMIT=commit), check=True)
    ext = "zip" if platform == "windows" else "tar.gz"
    return _browser_archive(src / "dist" / f"browser-{platform}-x64.{ext}", platform, commit)


def _probe(binary):
    with tempfile.TemporaryDirectory() as state, subprocess.Popen(
        [binary], cwd=state, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf-8"
    ) as worker:
        # Invocations run asynchronously. Closing stdin before the result exits the worker.
        timeout = Timer(30, worker.kill)
        timeout.start()
        try:
            def exchange(frame):
                worker.stdin.write(json.dumps(frame) + "\n")
                worker.stdin.flush()
                return json.loads(worker.stdout.readline())

            ready = exchange(dict(type="start", protocol=1, config={"state_dir": state}))
            if ready.get("type") != "ready" or "execute" not in ready.get("handlers", []):
                raise ValueError("Code Mode did not announce execute")
            result = exchange(dict(type="invoke", handler="execute", call_id="probe",
                                   context={"access_identity": "ci"}, input={"code": "return 6*7"}))
            if (result.get("type"), result.get("call_id"), result.get("result")) != ("result", "probe", 42):
                raise ValueError("Code Mode Lua execution failed")
            worker.stdin.close()
            if worker.wait() != 0:
                raise ValueError("Code Mode worker exited abnormally")
        finally:
            timeout.cancel()
            if worker.poll() is None:
                worker.kill()


def _code_mode(src, platform):
    target = "x86_64-pc-windows-msvc" if platform == "windows" else "x86_64-unknown-linux-gnu"
    exe = "loom-code-mode.exe" if platform == "windows" else "loom-code-mode"
    with tempfile.TemporaryDirectory() as out:
        subprocess.run(["cargo", "build", "--release", "--locked", "--target", target, "--target-dir", out],
                       cwd=src, check=True)
        binary = Path(out, target, "release", exe)
        _probe(binary)
        manifest = yaml.safe_load((src / "app.yaml").read_bytes())
        manifest["runtime"]["command"] = ["./" + exe]
        return {"app.yaml": (yaml.safe_dump(manifest, sort_keys=False).encode(), 0o644),
                exe: (binary.read_bytes(), 0o755)}


def native_files(name: str, root: Path, platform: str, commit: str) -> dict[str, tuple[bytes, int]]:
    if (platform not in ("windows", "linux") or sys.platform != {"windows": "win32", "linux": "linux"}[platform]
            or host.machine().lower() not in ("amd64", "x86_64")):
        raise ValueError("native build requires a matching x64 host")
    src = root / "apps" / name
    if name == "browser":
        return _browser(src, platform, commit)
    if name == "code-mode":
        return _code_mode(src, platform)
    raise ValueError("unsupported native package")
