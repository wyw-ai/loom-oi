"""Render the OI and RA Compose entry points from the same pinned source set.

Run by release maintainers from adjacent checkouts, not by end users.
Advance source pins before generating the Compose files for a release.
"""
import argparse
import hashlib
from pathlib import Path

OI = Path(__file__).resolve().parents[1]
REPOS = {
    "core": ("loom-core", "684941cba6c2178a0c99c9930a9eb0e1b2ec114d"),
    "oi": ("loom-oi", "1559130218f83a20dd00a61f8c0447e224378728"),
    "ra": ("loom-remote-agent", "ee5d569962ac923bd13a50782c21156ac3d9f8b1"),
    "devops": ("loom-devops-use", "487011eb93b49dcd540507290fe111d1b75ce6de"),
}


def release_tag():
    # Both entry points use one immutable source tag. The requested install
    # target belongs to Compose runtime configuration, not the built image.
    seal = hashlib.sha256(repr(REPOS).encode())
    for file in ("scripts/seed.py", "scripts/seed-Dockerfile.in", "deploy/seed/bootstrap.py"):
        seal.update((OI / file).read_text("utf8").encode())
    return seal.hexdigest()[:16]


def render(entry, tag):
    base = OI.parent / REPOS[entry][0]
    if entry == "ra" and not (base / "compose.workspace.yaml").exists():
        raise RuntimeError("Preserve the workspace-only Compose file before generating the RA entry")
    setup = base / "deploy/seed"
    files = {}
    sources = []
    for role, (repo, sha) in REPOS.items():
        if entry == role:
            continue
        remote = f"https://github.com/wyw-ai/{repo}.git"
        block = (f"RUN mkdir {repo} && cd {repo} && git init -q . && \\\n"
                 f"    (for attempt in 1 2 3; do git -c http.version=HTTP/1.1 fetch -q --depth=1 --no-tags {remote} {sha} && exit 0; sleep 3; done; exit 1) && \\\n"
                 f'    test "$(git rev-parse FETCH_HEAD)" = {sha} && git checkout -q --detach FETCH_HEAD && rm -rf .git')
        if role == "devops":
            devops = block
        else:
            sources.append(block)
    docker = (OI / "scripts/seed-Dockerfile.in").read_text("utf8")
    local_oi = ["COPY go.mod go.sum /src/loom-oi/",
                "COPY deploy/registry/ /src/loom-oi/deploy/registry/",
                "COPY deploy/seed/bootstrap.py /src/loom-oi/deploy/seed/"] + [
        f"COPY {d}/ /src/loom-oi/{d}/" for d in ("apps", "cmd", "internal", "scripts", "sdk")]
    local_ra = ["COPY Cargo.toml Cargo.lock /src/loom-remote-agent/"] + [
        f"COPY {d}/ /src/loom-remote-agent/{d}/" for d in ("src", "vendor", "docs/spec/reference")]
    files[setup / "Dockerfile"] = docker.replace("SOURCES", "\n".join(sources)).replace(
        "DEVOPS_FETCH", devops).replace(
        "CORE_REV", REPOS["core"][1]).replace("OI_REV", REPOS["oi"][1]).replace(
        "OI_FILES", "\n".join(local_oi) if entry == "oi" else "").replace(
        "RA_FILES", "\n".join(local_ra) if entry == "ra" else "").replace(
        "RA_SCRIPT", "COPY scripts/standard_oi.py /dist/ra/scripts/" if entry == "ra" else
        "RUN cp scripts/standard_oi.py /dist/ra/scripts/")
    compose = (OI / "scripts/seed-compose.yaml.in").read_text("utf8")
    files[base / "compose.yaml"] = compose.replace("RELEASE_TAG", tag).replace(
        "DEFAULT_INSTALL", "ra" if entry == "ra" else "")
    src = {"oi": ["go.mod", "go.sum", "apps", "cmd", "internal", "scripts", "sdk", "deploy/registry"],
           "ra": ["Cargo.lock", "Cargo.toml", "src", "vendor", "docs/spec/reference", "scripts/standard_oi.py"]}
    files[base / ".dockerignore"] = "\n".join(
        ["**", "!deploy/seed/"] + ["!" + x for x in src[entry]] +
        ["**/target", "**/.git", "**/.env", "**/__pycache__", "**/*.token", "**/node_modules", ""])
    files[base / ".gitattributes"] = ("# Keep the local and pinned Linux builds byte-equivalent on every checkout.\n"
        + "".join(f"{path}{'/**' if path == 'deploy/seed' or (base / path).is_dir() else ''} text=auto eol=lf\n"
                  for path in [*src[entry], "deploy/seed"]))
    return files


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--check", action="store_true")
    args = cli.parse_args()
    tag = release_tag()
    for repo in ("oi", "ra"):
        for target, body in render(repo, tag).items():
            if args.check:
                if target.read_text("utf8") != body:
                    raise SystemExit(f"Re-render {target}")
            else:
                target.parent.mkdir(exist_ok=True, parents=True)
                target.write_text(body, encoding="utf8", newline="\n")
