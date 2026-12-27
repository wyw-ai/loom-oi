#!/usr/bin/env python3
"""Source-bound business probes for the base Loom OI Apps and Workspace."""

from __future__ import annotations

import argparse
import json
import os
import ssl
import sys
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlencode, urlsplit

PROFILES = {
    "code-mode": ("list_programs", {}, "items"),
    "file-store": ("list_directory", {"store_dir": ".", "limit": 1}, "entries"),
    "filesystem": ("list_directory", {"path": ".", "limit": 1}, "entries"),
    "skills": ("list_skills", {"limit": 1}, "items"),
    "workspace": ("list_workspaces", {"limit": 1}, "workspaces"),
    "shell": ("exec_command", {"cmd": ":", "yield_time_ms": 1000, "max_output_tokens": 100}, "exit_code"),
}
LOOPBACK = ("127.0.0.1", "::1", "localhost")


class ProbeError(Exception):
    def __init__(self, code, **details):
        super().__init__(code)
        self.code, self.details = code, details


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def validate_origin(url):
    parts = urlsplit(url)
    if (
        not parts.hostname or parts.username or parts.password or parts.query or parts.fragment
        or parts.path not in ("", "/")
        or not (parts.scheme == "https" or (parts.scheme == "http" and parts.hostname in LOOPBACK))
    ):
        raise SystemExit("OIS URL must be HTTPS without credentials or a path; HTTP is loopback only")


def business_status(app, result):
    if not isinstance(result, dict):
        raise ProbeError("bad_result")
    field = PROFILES[app][2]
    ready = type(result.get(field)) is int and result[field] == 0 and not result.get("session_id") if app == "shell" else isinstance(result.get(field), list)
    if not ready:
        raise ProbeError("degraded")
    return {"ok": True, "app": app}


def request(opener, options, token, deadline, path, body=None):
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise ProbeError("probe_timeout")
    req = urllib.request.Request(
        options.ois_url.rstrip("/") + path,
        json.dumps(body).encode() if body is not None else None,
        {"Authorization": "Bearer " + token, "Content-Type": "application/json"},
    )
    try:
        with opener.open(req, timeout=remaining) as response:
            reply = json.loads(response.read(1024 * 1024))
    except urllib.error.HTTPError as error:
        raise ProbeError("ois_rejected", http=error.code) from None
    except (OSError, ValueError):
        raise ProbeError("ois_unreachable") from None
    if not isinstance(reply, dict) or reply.get("error"):
        error = reply.get("error") if isinstance(reply, dict) else None
        raise ProbeError("ois_error", ois_code=error.get("code") if isinstance(error, dict) else None)
    return reply


def resolve(fetch, options, action):
    cursor = ""
    seen = set()
    while True:
        params = {"limit": 50}
        if cursor:
            params["cursor"] = cursor
        page = fetch("/api/v1/consumer/instances?" + urlencode(params))
        rows = page.get("instances")
        if not isinstance(rows, list):
            raise ProbeError("invalid_catalog")
        matches = [r for r in rows if isinstance(r, dict) and r.get("id") == options.instance_ref]
        if matches:
            if len(matches) != 1:
                raise ProbeError("ambiguous_instance")
            break
        cursor = page.get("next_cursor")
        if not cursor:
            raise ProbeError("instance_not_found")
        if not isinstance(cursor, str) or cursor in seen:
            raise ProbeError("invalid_catalog")
        seen.add(cursor)

    row = matches[0]
    if row.get("ready") is not True:
        raise ProbeError("instance_not_ready")
    members = row.get("actions")
    if not isinstance(members, list):
        raise ProbeError("invalid_catalog")
    entries = [m for m in members if isinstance(m, dict) and m.get("name") == action]
    if len(entries) != 1:
        raise ProbeError("action_unavailable")
    member = entries[0]
    src = member.get("source")
    revision = row.get("revision", "")
    # A Workspace action belongs to a child package and its actual worker
    # instance. Neither identifier can be inferred from the manager name.
    if (
        not isinstance(src, dict) or src.get("channel") != options.source_channel
        or not isinstance(src.get("app"), str) or not src["app"].strip()
        or src.get("action") != action or member.get("package") != options.app
        or not isinstance(revision, str)
    ):
        raise ProbeError("source_mismatch")
    return {k: src[k] for k in ("channel", "app", "action")}, revision


def check(options):
    token = os.environ.get(options.token_env, "").strip()
    if not token:
        raise ProbeError("token_missing", env=options.token_env)
    action, arguments, _ = PROFILES[options.app]
    context = ssl.create_default_context(cafile=options.ca_file) if options.ca_file else None
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect, urllib.request.HTTPSHandler(context=context))
    deadline = time.monotonic() + options.timeout

    def fetch(path, body=None):
        return request(opener, options, token, deadline, path, body)

    source, revision = resolve(fetch, options, action)
    reply = fetch("/api/v1/exec", {
        "instance_ref": options.instance_ref, "action": action, "arguments": arguments,
        "expected_source": source, "expected_revision": revision,
    })
    return business_status(options.app, reply.get("result"))


def serve(address, options):
    host, port = address.rsplit(":", 1)
    if host not in LOOPBACK:
        raise SystemExit("refusing to expose the probe on a non-loopback address")

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if self.path != "/health":
                self.send_response(404)
                self.end_headers()
                return
            try:
                summary, status = check(options), 200
            except ProbeError as exc:
                summary, status = {"ok": False, "error": {"code": exc.code, **exc.details}}, 503
            payload = json.dumps(summary).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(payload)

    server = ThreadingHTTPServer((host, int(port)), Handler)
    server.daemon_threads = True
    return server


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--once", action="store_true")
    mode.add_argument("--serve", metavar="HOST:PORT")
    parser.add_argument("--app", choices=tuple(PROFILES), default=os.environ.get("PROBE_APP"))
    parser.add_argument("--ois-url", default=os.environ.get("PROBE_OIS_URL"))
    parser.add_argument("--ca-file", default=os.environ.get("PROBE_CA_FILE"))
    parser.add_argument("--token-env", default=os.environ.get("PROBE_TOKEN_ENV", "PROBE_TOKEN"))
    parser.add_argument("--instance-ref", default=os.environ.get("PROBE_INSTANCE_REF"))
    parser.add_argument("--source-channel", default=os.environ.get("PROBE_SOURCE_CHANNEL"))
    parser.add_argument("--timeout", type=float, default=10.0)
    return parser


def main():
    options = build_parser().parse_args()
    if options.app not in PROFILES or not options.ois_url or not options.source_channel or not options.instance_ref:
        raise SystemExit("--app, --ois-url, --instance-ref and --source-channel are required")
    validate_origin(options.ois_url)
    if options.serve:
        serve(options.serve, options).serve_forever()
        return
    try:
        summary, status = check(options), 0
    except ProbeError as exc:
        summary, status = {"ok": False, "error": {"code": exc.code, **exc.details}}, 1
    print(json.dumps(summary))
    sys.exit(status)


if __name__ == "__main__":
    main()
