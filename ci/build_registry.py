"""Build the server Registry from the ordinary worker without publishing a device app."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory

import yaml

from ci.build import ROOT, clean_commit, publish_files
from ci.registry_pack import Descriptor, app_files, write_release

ARTIFACT = "registry-server.zip"
WORKER = "runtime/oiapp-registry"
INDEX_SOURCES = "apps/registry/cmd/worker"
DEVICE_ACTIONS = {
    "search_packages", "get_package", "list_versions", "resolve_package",
    "search_bundles", "get_bundle", "publish_package", "publish_bundle",
}


def data_contract(root, commit):
    """Identify the last change to the Registry index, schema and migration implementation."""
    def git(*args):
        return subprocess.check_output(
            ["git", "--no-replace-objects", *args], cwd=root, text=True
        ).strip()

    if not re.fullmatch("[0-9a-f]{40}", commit) or git("rev-parse", "--is-shallow-repository") != "false":
        raise ValueError("Registry requires the full history of the triggering commit")
    revision = git("log", "-1", "--format=%H", commit, "--", INDEX_SOURCES)
    if not re.fullmatch("[0-9a-f]{40}", revision):
        raise ValueError("Registry index source history missing")
    return revision


def server_descriptor(original):
    doc = yaml.load(original, Loader=Descriptor)
    actions = doc["exports"]["actions"]
    if (doc["app"]["code"] != "registry" or doc["runtime"]["command"] != ["./" + WORKER]
            or set(actions) != DEVICE_ACTIONS or len(actions) != len(DEVICE_ACTIONS)
            or set(doc["actions"]) != DEVICE_ACTIONS | {"deprecate_package"}):
        raise ValueError("Registry contract changed, review the service exports")
    # This export remains subject to the site's publisher and caller grants.
    actions.append("deprecate_package")
    # DevOps rejects YAML aliases. Expand shared schemas into deterministic
    # JSON so the archive can also be read by a strict, JSON-only importer.
    return (json.dumps(doc, allow_nan=False, sort_keys=True, separators=(",", ":")) + "\n").encode()


def package(staging, commit):
    version = "ci-" + commit
    files, _ = app_files(ROOT, "registry", "linux", commit, version)
    if set(files) != {"app.yaml", WORKER}:
        raise ValueError("Unexpected Registry service payload")
    binary, mode = files[WORKER]
    if mode != 0o755 or not binary.startswith(b"\x7fELF\x02\x01") or binary[18:20] != b"\x3e\x00":
        raise ValueError("Expected an executable amd64 Linux worker")
    files["app.yaml"] = server_descriptor(files["app.yaml"][0]), 0o644
    # Reuse the deterministic ZIP writer. Only the archive is delivered to DevOps.
    record = write_release(staging, commit, version, "linux", "registry", files, {})
    return (staging / record["path"]).rename(staging / ARTIFACT)


def main(out):
    commit = clean_commit(ROOT)
    if os.environ.get("GITHUB_SHA", commit) != commit:
        raise SystemExit("Source commit differs from the triggering revision")
    dependencies = {"data-contract": data_contract(ROOT, commit)}
    out.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=out.parent) as temporary:
        archive = package(Path(temporary), commit)
        if clean_commit(ROOT) != commit:
            raise SystemExit("Source changed during the build")
        publish_files(out, archive, commit, dependencies)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", required=True, type=Path)
    main(parser.parse_args().out.resolve())
