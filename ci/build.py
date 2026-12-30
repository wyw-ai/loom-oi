"""Build one immutable Linux OI binary in a fresh directory without site credentials."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
REPOSITORY = "https://github.com/wyw-ai/loom-oi"
ARTIFACTS = ("ois", "oic")
CORE = "c403ff808e4cce23719bcbed5165181161cc6d65"


def clean_commit(path):
    def git(*args):
        return subprocess.check_output(["git", *args], cwd=path, text=True).strip()

    if Path(git("rev-parse", "--show-toplevel")).resolve() != path or git("status", "--porcelain"):
        raise SystemExit(f"Expected a clean checkout in {path}")
    return git("rev-parse", "HEAD")


def build(staging, commit, artifact):
    binary = staging / artifact
    subprocess.run(
        ["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags",
         f"-s -w -X main.buildCommit={commit} -X main.coreCommit={CORE}",
         "-o", binary, "./cmd/" + artifact],
        check=True, cwd=ROOT,
        env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0", GOWORK="off"),
    )
    return binary


def publish_files(out, binary, commit, dependencies):
    """Write one self-contained, independently receipted CI artifact."""
    with binary.open("rb") as stream:
        digest = hashlib.file_digest(stream, "sha256").hexdigest()
    source = dict(schema=1, repository=REPOSITORY, commit=commit, artifact=binary.name,
                  sha256=digest, size=binary.stat().st_size, platform="linux/amd64",
                  dependencies=dependencies)
    out.mkdir()
    binary.replace(out / binary.name)
    (out / "SHA256SUMS").write_bytes(f"{digest}  {binary.name}\n".encode("ascii"))
    (out / "source.json").write_bytes((json.dumps(source, sort_keys=True) + "\n").encode())
    print(json.dumps(source))


def main(out, artifact="ois"):
    if artifact not in ARTIFACTS:
        raise SystemExit("Unknown binary")
    commit = clean_commit(ROOT)
    if os.environ.get("GITHUB_SHA", commit) != commit:
        raise SystemExit("Source commit differs from the triggering revision")
    if clean_commit(ROOT.parent / "loom-core") != CORE:
        raise SystemExit(f"Check out wyw-ai/loom-core at {CORE} beside the server repository")
    out.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=out.parent) as temporary:
        binary = build(Path(temporary), commit, artifact)
        if clean_commit(ROOT) != commit or clean_commit(ROOT.parent / "loom-core") != CORE:
            raise SystemExit("Source changed during the build")
        data = binary.read_bytes()
        if not data.startswith(b"\x7fELF\x02\x01") or data[18:20] != b"\x3e\x00":
            raise SystemExit("Expected an amd64 Linux binary")
        if (binary.name != artifact or f"path\tgithub.com/wyw-ai/loom-oi/cmd/{artifact}\n".encode() not in data
                or commit.encode() not in data or CORE.encode() not in data):
            raise SystemExit("Build metadata missing")
        publish_files(out, binary, commit, {"loom-core": CORE})


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--artifact", choices=ARTIFACTS, default="ois")
    args = parser.parse_args()
    main(args.out.resolve(), args.artifact)
