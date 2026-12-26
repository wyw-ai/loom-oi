"""Select isolated DevOps candidates only for changes confined to managed apps."""
import json
import os
import re
import subprocess

# Only independent, cross-platform app recipes with publisher-managed dependents.
# Never pass names derived from arbitrary changed paths to the release workflow.
MANAGED = frozenset({"filesystem"})
FULL = ["packages", "linux", "windows", "windows-code-mode"]


def select(paths):
    selected = set()
    for path in paths:
        if path.startswith(("docs/", "ci/", "cmd/ois/")) or path in {
            ".github/workflows/server-build.yml", ".github/workflows/registry.yml",
        } or path.endswith("_test.go"):
            continue
        parts = path.split("/", 2)
        if len(parts) != 3 or parts[0] != "apps" or parts[1] not in MANAGED:
            return []
        selected.add(parts[1])
    return sorted(selected)


def choose(event, before, after):
    if event != "push" or not all(re.fullmatch("[0-9a-f]{40}", sha) for sha in (before, after)):
        return []
    # Keep both sides of renames so moving a shared input never looks app-local.
    diff = subprocess.run(
        ["git", "diff", "--name-only", "--no-renames", "-z", before, after, "--"],
        stdout=subprocess.PIPE,
    )
    if diff.returncode:
        return []
    return select(os.fsdecode(path) for path in diff.stdout.split(b"\0") if path)


if __name__ == "__main__":
    packages = choose(os.environ["GITHUB_EVENT_NAME"], os.getenv("BEFORE", ""), os.environ["GITHUB_SHA"])
    print("targets=" + json.dumps(["packages"] if packages else FULL))
    print("packages=" + ",".join(packages))
