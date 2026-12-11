"""Build OIS, OIC, the embedded workspace manager and project packages."""
import argparse
import os
from pathlib import Path
import subprocess


ROOT = Path(__file__).resolve().parents[1]


def build(target, arch, out):
    env = dict(os.environ, GOWORK="off", CGO_ENABLED="0")
    env.pop("GOOS", None)
    env.pop("GOARCH", None)
    cross = dict(env, GOOS=target, GOARCH=arch)
    ext = ".exe" if target == "windows" else ""

    def binary(cwd, name, pkg):
        subprocess.run(["go", "build", "-trimpath", "-o", str(out / (name + ext)), pkg],
                       cwd=cwd, env=cross, check=True)

    for name in ("ois", "oic"):
        binary(ROOT, name, "./cmd/" + name)
    manager = out / "apps/workspace"
    manager.mkdir(parents=True, exist_ok=True)
    (manager / "app.yaml").write_bytes((ROOT / "apps/workspace/app.yaml").read_bytes())
    for name in ("filesystem", "shell"):
        subprocess.run(["go", "run", "./cmd/package", "-os", target, "-arch", arch,
                        "-out", str(out / "apps" / name)], cwd=ROOT / "apps" / name,
                       env=env, check=True)
    skills = ROOT / "apps/skills"
    binary(skills, "apps/skills/runtime/oiapp-skills", "./cmd/worker")
    manifest = (skills / "app.yaml").read_text(encoding="utf-8")
    (out / "apps/skills/app.yaml").write_text(
        manifest.replace("./runtime/oiapp-skills]", "./runtime/oiapp-skills" + ext + "]"),
        encoding="utf-8")
    if target == "linux":
        for name in ("Dockerfile", "start.sh", "oic.yaml"):
            source = ROOT / "scripts/workspace" / name
            (out / name).write_bytes(source.read_bytes().replace(b"\r\n", b"\n"))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--os", choices=["linux", "windows", "darwin"], default="linux")
    parser.add_argument("--arch", choices=["amd64", "arm64"], default="amd64")
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    build(args.os, args.arch, args.out.resolve())
