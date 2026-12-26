"""Build OI Registry artifacts from the selected Git tree without publisher access."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import subprocess
import tarfile
import tempfile
import zipfile

import yaml

ROOT = Path(__file__).resolve().parents[1]
PUBLISHER = "polaris-b"
MEMBERS = ("workspace", "filesystem", "shell", "skills")
PYTHON_FILES = {
    "obsidian": ("worker.py",),
    "sql-use": ("worker.py",),
    "rule-engine": ("worker.py", "rule_engine.py", "state.sql"),
    "one-attention": ("worker.py",),
}
APPS = (*MEMBERS, "registry", "file-store", "loom-oi", "computer-use", *PYTHON_FILES, "code-mode")
BUNDLE = "workspace-bundle"
NATIVE = {"linux": ("linux", "browser"), "windows": ("windows", "browser"),
          "windows-code-mode": ("windows", "code-mode")}


class Descriptor(yaml.SafeLoader):
    # In Go's generic YAML maps, on/off and yes/no remain strings.
    yaml_implicit_resolvers = {
        key: [(tag, pattern) for tag, pattern in rules if tag != "tag:yaml.org,2002:bool"]
        for key, rules in yaml.SafeLoader.yaml_implicit_resolvers.items()
    }


Descriptor.add_implicit_resolver("tag:yaml.org,2002:bool", re.compile(r"^(true|false)$", re.I), list("TtFf"))


def dump(doc, original):
    if original.lstrip().startswith(b"{"):
        return (json.dumps(doc, ensure_ascii=False) + "\n").encode()
    return yaml.safe_dump(doc, allow_unicode=True, sort_keys=False).encode()


def select(target, packages):
    if target in NATIVE:
        if packages:
            raise ValueError("Recipe selection requires the packages target")
        return [NATIVE[target]]
    requested = set(packages.split(",")) if packages else {*APPS, BUNDLE}
    if not requested <= {*APPS, BUNDLE}:
        raise ValueError("Unknown package recipe")
    if BUNDLE in requested:
        requested.update(MEMBERS)
    return [(platform, name) for platform in ("linux", "windows") for name in (*APPS, BUNDLE)
            if name in requested and (platform, name) not in
            {("linux", "computer-use"), ("windows", "code-mode")}]


def snapshot(dest, commit):
    if (not re.fullmatch("[a-f0-9]{40}", commit)
            or os.getenv("GITHUB_SHA", commit) != commit
            or subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip() != commit):
        raise ValueError("Expected the triggering commit at HEAD")
    with tempfile.TemporaryFile() as archive:
        subprocess.run(["git", "archive", commit, "apps", "scripts/workspace", "go.mod", "go.sum",
                        "internal/protocol", "internal/packagesearch"], cwd=ROOT, stdout=archive, check=True)
        archive.seek(0)
        with tarfile.open(fileobj=archive) as tree:
            for entry in tree:
                if not (entry.isfile() or entry.isdir()):
                    raise ValueError("Only regular tracked files can be packaged")
                tree.extract(entry, dest, filter="data")


def app_files(root, name, platform, commit, version):
    folder = root / "apps" / ("rule-engine/attention" if name == "one-attention" else name)
    windows = platform == "windows"
    if name in ("code-mode", "browser"):
        from .registry_native import native_files
        files = native_files(name, root, platform, commit)
        original = files["app.yaml"][0]
    elif name in PYTHON_FILES:
        original = (folder / "app.yaml").read_bytes()
        files = {path: ((folder / path).read_bytes(), 0o644) for path in PYTHON_FILES[name]}
    else:
        binary = "oiapp-" + name + (".exe" if windows else "")
        if name == "shell":
            original = (folder / "app.yaml.tmpl").read_bytes().replace(b"{{.Binary}}", binary.encode())
            original = original.replace(b"{{.Interpreter}}", b"PowerShell 7" if windows else b"Bash")
        else:
            original = (folder / "app.yaml").read_bytes()
        with tempfile.TemporaryDirectory() as tmp:
            worker = Path(tmp) / binary
            subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                            "-ldflags=-s -w", "-o", str(worker), "./cmd/worker"], check=True, cwd=folder,
                           env=dict(os.environ, GOOS=platform, GOARCH="amd64", GOWORK="off", CGO_ENABLED="0"))
            files = {"runtime/" + binary: (worker.read_bytes(), 0o755)}
    app = yaml.load(original, Loader=Descriptor)
    if app["app"]["code"] != name or "service" in app:
        raise ValueError(f"Invalid App descriptor for {name}")
    app["app"].update(version=version, platform=platform, arch="amd64")
    if name not in PYTHON_FILES:
        command = app["runtime"]["command"]
        if windows and not command[0].endswith(".exe"):
            command[0] += ".exe"
        if command[0].removeprefix("./") not in files:
            raise ValueError(f"Missing {name} worker")
    files["app.yaml"] = (dump(app, original), 0o644)
    if name == "browser":
        checks = "".join(f"{hashlib.sha256(files[path][0]).hexdigest()}  {path}\n"
                         for path in sorted(files) if path != "checksums.txt")
        files["checksums.txt"] = (checks.encode(), 0o644)
    return files, {"capabilities": app.get("metadata", {}).get("capabilities", [])}


def bundle_files(root, members, version):
    original = (root / "scripts/workspace/bundle.yaml").read_bytes()
    doc = yaml.load(original, Loader=Descriptor)
    if (doc["bundle"]["code"] != "workspace" or
            [p["path"] for p in doc["packages"]] != [f"./apps/{key}/app.yaml" for key in MEMBERS]):
        raise ValueError("Workspace members changed, review release recipes")
    doc["bundle"]["version"] = version
    files = {"bundle.yaml": (dump(doc, original), 0o644)}
    pins = []
    for name in MEMBERS:
        content, digest = members[name]
        pins.append(dict(name=name, publisher=PUBLISHER, version=version, sha256=digest))
        for path, item in content.items():
            files[f"apps/{name}/{path}"] = item
    return files, {"packages": pins}


def write_release(out, commit, version, platform, recipe, files, attributes, *, repo="loom-oi"):
    kind, name = ("bundle", "workspace") if recipe == BUNDLE else ("app", recipe)
    if repo not in ("loom-oi", "loom-oi-apps") or (repo == "loom-oi-apps" and kind != "app"):
        raise ValueError("Unexpected Registry source or package kind")
    path = f"{PUBLISHER}/{kind}/{name}/{version}/{platform}-amd64.zip"
    artifact = out / path
    artifact.parent.mkdir(parents=True, exist_ok=True)
    seen = set()
    with zipfile.ZipFile(artifact, "x") as z:
        for filename in sorted(files):
            member = PurePosixPath(filename)
            if (not member.parts or str(member) != filename or member.is_absolute() or ".." in member.parts
                    or any(c in filename for c in (":", "\\", "\0")) or filename.casefold() in seen):
                raise ValueError("Unsafe or duplicate artifact member")
            seen.add(filename.casefold())
            raw, mode = files[filename]
            info = zipfile.ZipInfo(filename, (1980, 1, 1, 0, 0, 0))
            info.create_system = 3
            info.external_attr = (stat.S_IFREG | (mode & 0o777)) << 16
            z.writestr(info, raw, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)
    with artifact.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    return dict(repo=repo, commit=commit, kind=kind, path=path, sha256=digest,
                size_bytes=artifact.stat().st_size, manifest=dict(name=name, publisher=PUBLISHER,
                    platform=platform, arch="amd64", version=version, **attributes))


def build(out, target, packages, version, commit):
    if not re.fullmatch(r"[1-9][0-9]{3}\.[1-9][0-9]{0,3}\.[1-9][0-9]{0,14}", version):
        raise ValueError("Expected a numeric version")
    recipes = select(target, packages)
    out.mkdir(parents=True, exist_ok=True)
    if any(out.iterdir()):
        raise ValueError("Expected a fresh output directory")
    releases, members = [], {}
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        snapshot(root, commit)
        for platform, key in recipes:
            print(f"Building {key} {version} for {platform}/amd64", flush=True)
            if key == BUNDLE:
                files, attributes = bundle_files(root, members, version)
                members.clear()
            else:
                files, attributes = app_files(root, key, platform, commit, version)
            row = write_release(out, commit, version, platform, key, files, attributes)
            releases.append(row)
            if key in MEMBERS:
                members[key] = files, row["sha256"]
    releases.sort(key=lambda row: row["kind"])
    (out / "manifest.json").write_text(json.dumps(dict(schema=1, releases=releases)), encoding="utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--target", choices=["packages", *NATIVE], default="packages")
    parser.add_argument("--packages", default="")
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    build(**vars(parser.parse_args()))
