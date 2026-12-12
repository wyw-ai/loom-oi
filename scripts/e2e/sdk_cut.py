"""Loopback fixture: drop one SDK response before it reaches test Redis."""

import json
import socket
import threading
from socketserver import StreamRequestHandler, ThreadingTCPServer
from urllib.parse import urlsplit


def command(stream):
    header = stream.readline()
    if not header:
        return None
    assert header.startswith(b"*"), "expected RESP command array"
    fields, raw = [], bytearray(header)
    for _ in range(int(header[1:])):
        length = stream.readline()
        assert length.startswith(b"$"), "expected a bulk argument"
        value = stream.read(int(length[1:]) + 2)
        assert value.endswith(b"\r\n")
        raw.extend(length)
        raw.extend(value)
        fields.append(value[:-2])
    return fields, raw


class Relay(StreamRequestHandler):
    def handle(self):
        gate = self.server
        with socket.create_connection(gate.target, timeout=5) as redis:
            redis.settimeout(None)

            def replies():
                try:
                    while chunk := redis.recv(65536):
                        self.request.sendall(chunk)
                except OSError:
                    pass

            threading.Thread(target=replies, daemon=True).start()
            try:
                while frame := command(self.rfile):
                    fields, raw = frame
                    if fields[0] == b"XADD" and b"envelope" in fields:
                        body = json.loads(fields[fields.index(b"envelope") + 1])
                        if body["kind"] == "receipt" and body["type"] == "oi.invoke":
                            gate.receipt = body
                            gate.committed.set()
                            gate.release.wait(15)
                            return  # client A has died; do not forward or acknowledge
                    redis.sendall(raw)
            except OSError:
                pass
            finally:
                try:
                    redis.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass


def cut_before_receipt(stack, url):
    parsed = urlsplit(url)
    if parsed.scheme != "redis" or parsed.hostname != "127.0.0.1":
        raise ValueError("--failover requires an isolated loopback Redis")
    gate = ThreadingTCPServer(("127.0.0.1", 0), Relay)
    gate.daemon_threads = True
    gate.target = (parsed.hostname, parsed.port or 6379)
    gate.committed, gate.release = threading.Event(), threading.Event()
    stack.callback(gate.server_close)
    threading.Thread(target=gate.serve_forever, daemon=True).start()
    stack.callback(gate.shutdown)
    stack.callback(gate.release.set)
    auth = parsed.netloc.rpartition("@")[0]
    gate.url = parsed._replace(
        netloc=(auth + "@" if auth else "") + "127.0.0.1:" + str(gate.server_address[1])
    ).geturl()
    return gate
