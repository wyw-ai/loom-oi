"""Trusted CI upload job. Only GitHub-issued short-lived identity goes on the wire."""
import argparse
from contextlib import ExitStack
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import ssl
import time
import urllib.parse
import urllib.request

HOST = os.environ["LOOM_SERVER_HOST"]
if urllib.parse.urlsplit("https://" + HOST).hostname != HOST or not HOST:
    raise ValueError("expected DNS hostname")
PATH = "/registry/v1/upload"
AUDIENCE = "https://" + HOST + PATH
CHUNK = 768 * 1024


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def local_file(root, name):
    path = root / name
    if path.resolve() != path or not path.is_relative_to(root) or not path.is_file():
        raise ValueError("invalid artifact path")
    return path


def releases(root):
    repository = os.environ["GITHUB_REPOSITORY"]
    commit = os.environ["GITHUB_SHA"]
    if (repository not in ("wyw-ai/loom-oi", "wyw-ai/loom-oi-apps")
            or os.environ["GITHUB_REF"] != "refs/heads/main" or not re.fullmatch(r"[a-f0-9]{40}", commit)):
        raise ValueError("unexpected Registry source")
    repo = repository.removeprefix("wyw-ai/")
    kinds = ("app", "bundle") if repo == "loom-oi" else ("app",)
    doc = json.loads(local_file(root, "manifest.json").read_text(encoding="utf-8"))
    rows = doc["releases"]
    if doc["schema"] != 1 or not isinstance(rows, list) or not rows:
        raise ValueError("invalid Registry manifest")
    paths = set()
    for row in rows:
        kind, m = row["kind"], row["manifest"]
        if (row["repo"] != repo or row["commit"] != commit
                or kind not in kinds or m["publisher"] != "polaris-b"
                or m["platform"] not in ("windows", "linux") or m["arch"] != "amd64"
                or not re.fullmatch(r"[a-z0-9][a-z0-9-]*", m["name"])
                or not re.fullmatch(r"[0-9]{4}\.[0-9]{1,4}\.[0-9]{1,15}", m["version"])):
            raise ValueError("unexpected Registry release")
        expected = f"polaris-b/{kind}/{m['name']}/{m['version']}/{m['platform']}-amd64.zip"
        if row["path"] != expected or expected in paths:
            raise ValueError("invalid or duplicate Registry path")
        paths.add(expected)
    # A Bundle can only reference App versions already present at the destination.
    return sorted(rows, key=lambda row: row["kind"] == "bundle")


def server(root):
    record = json.loads(local_file(root, "source.json").read_text(encoding="utf-8"))
    if (record["repository"] != "https://github.com/" + os.environ["GITHUB_REPOSITORY"]
            or record["commit"] != os.environ["GITHUB_SHA"] or record["schema"] != 1):
        raise ValueError("unexpected source")
    return dict(record, kind="server", path=record["artifact"], size_bytes=record["size"])


class Uploader:
    def __init__(self):
        self.expires = 0
        self.conn = None

    def identity(self):
        if self.expires > time.monotonic():
            return self.token
        url = os.environ["ACTIONS_ID_TOKEN_REQUEST_URL"]
        url += ("&" if "?" in url else "?") + urllib.parse.urlencode({"audience": AUDIENCE})
        request = urllib.request.Request(url, headers={
            "Authorization": "Bearer " + os.environ["ACTIONS_ID_TOKEN_REQUEST_TOKEN"]})
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=25) as r:
            self.token = json.load(r)["value"]
            self.expires = time.monotonic() + 150
            return self.token

    def send(self, entry, op, offset=0, data=b""):
        body = json.dumps(dict(entry=entry, operation=op, offset=offset), separators=(",", ":")).encode() + b"\n" + data
        for attempt in range(5):
            try:
                if not self.conn:
                    self.conn = http.client.HTTPSConnection(HOST, timeout=145, context=ssl.create_default_context())
                self.conn.request("POST", PATH, body, headers={
                    "Content-Type": "application/octet-stream",
                    "Authorization": "Bearer " + self.identity()})
                response = self.conn.getresponse()
                result = response.read(8192)
                if response.status == 200:
                    return json.loads(result)["offset"]
                if response.status < 500 and response.status not in (408, 429):
                    raise RuntimeError(f"{op}: upload refused ({response.status})")
                print(op, "temporary response", response.status, flush=True)
            except (OSError, http.client.HTTPException) as error:
                print(op, type(error).__name__, flush=True)
            self.conn.close()
            self.conn = None
            time.sleep(2 ** attempt)
        raise RuntimeError(f"{op}: upload retries exhausted")

    def run(self, folder, registry=False):
        root = folder.resolve()
        entries = releases(root) if registry else [server(root)]
        # Validate the entire batch before obtaining an identity or sending any bytes.
        with ExitStack() as stack:
            files = []
            for entry in entries:
                f = stack.enter_context(local_file(root, entry["path"]).open("rb"))
                size = entry["size_bytes"]
                if type(size) is not int or size <= 0 or os.fstat(f.fileno()).st_size != size:
                    raise ValueError("invalid artifact size")
                if hashlib.file_digest(f, "sha256").hexdigest() != entry["sha256"]:
                    raise ValueError("invalid artifact digest")
                files.append((entry, f))
            for entry, f in files:
                self.upload(entry, f)

    def upload(self, entry, f):
        size = entry["size_bytes"]
        offset = self.send(entry, "begin")
        if not 0 <= offset <= size:
            raise RuntimeError("invalid upload offset")
        f.seek(offset)
        while offset < size:
            data = f.read(CHUNK)
            if not data or self.send(entry, "append", offset, data) != offset + len(data):
                raise RuntimeError("incomplete upload")
            offset += len(data)
        if self.send(entry, "publish", offset) != size:
            raise RuntimeError("missing publication receipt")
        print("published", entry["path"], entry["sha256"][:12], flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("folder", type=Path)
    parser.add_argument("--registry", action="store_true", help="Upload App and Bundle releases from manifest.json")
    args = parser.parse_args()
    Uploader().run(args.folder, registry=args.registry)
