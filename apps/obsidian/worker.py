"""Scoped Markdown worker. The Vault has one writer authority and a separate receipts DB."""
from contextlib import closing
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import sqlite3
import stat
import sys
from tempfile import mkdtemp
import uuid

ACTIONS = ["search_notes", "read_note", "create_note", "update_note"]
MARKER = re.compile(r"^<!-- loom-note: ([a-f0-9]{32}) -->\r?\n")
HEAD = re.compile(r"^(#{1,6})[ \t]+([^\n]+)", re.M)
MAX = 196608


def demand(ok, code="INVALID_ARGUMENT"):
    if not ok:
        raise ValueError(code)


def digest(data):
    return sha256(data).hexdigest()


def safe(root, name):
    path = PurePosixPath(name)
    demand(not path.is_absolute() and path.suffix.lower() == ".md" and "\\" not in name and ":" not in name)
    current = root
    for part in path.parts:
        demand(not part.startswith(".") and part == part.strip(" .")
               and not getattr(os.path, "isreserved", lambda _: False)(part))
        current = current / part
        demand(not current.is_symlink() and not getattr(current, "is_junction", lambda: False)(), "INVALID_PATH")
    demand(current.resolve().is_relative_to(root))
    return current


def read(root, path):
    safe(root, path.relative_to(root).as_posix())
    info = path.stat()
    demand(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_size <= MAX, "UNSUPPORTED_FILE")
    raw = path.read_bytes()
    text = raw.decode()
    marker = MARKER.match(text)
    identity = f"{info.st_dev}/{info.st_ino}/{info.st_ctime_ns}"
    ref = "note-" + marker[1] if marker else "loc-" + digest(identity.encode())
    body = text[marker.end():] if marker else text
    return dict(path=path.relative_to(root).as_posix(), ref=ref, persistent=bool(marker), revision=digest(raw),
                title=path.stem, markdown=body)


def notes(root):
    for base, dirs, files in os.walk(root, followlinks=False):
        dirs[:] = [d for d in dirs if not d.startswith(".") and not (Path(base)/d).is_symlink()
                   and not getattr(Path(base)/d, "is_junction", lambda: False)()]
        for name in sorted(files):
            if not name.startswith(".") and name.lower().endswith(".md"):
                yield read(root, Path(base) / name)


def locate(root, ref):
    found = [n for n in notes(root) if n["ref"] == ref]
    demand(len(found) == 1, "AMBIGUOUS_OR_MISSING_NOTE")
    return found[0]


def section_bounds(body, section):
    if not section:
        return 0, len(body)
    hits = [m for m in HEAD.finditer(body) if m[2].strip() == section]
    demand(len(hits) == 1, "AMBIGUOUS_OR_MISSING_SECTION")
    hit = hits[0]
    end = next((m.start() for m in HEAD.finditer(body, hit.end()) if len(m[1]) <= len(hit[1])), len(body))
    return hit.start(), end


def apply(root, action, a, key):
    if action == "search_notes":
        query, limit = a["query"].casefold(), a.get("limit", 20)
        demand(1 <= limit <= 100)
        results = []
        for n in notes(root):
            body = n.pop("markdown")
            match = body.casefold().find(query)
            if match >= 0 or query in n["path"].casefold():
                if len(results) >= limit:
                    return dict(items=results, truncated=True)
                results.append({**n, "snippet":body[max(0, match-64):match+128]})
        return dict(items=results, truncated=False)
    if action == "read_note":
        n = locate(root, a["ref"])
        left, right = section_bounds(n["markdown"], a.get("section"))
        n["markdown"] = n["markdown"][left:right]
        return n
    new = action == "create_note"
    if new:
        path = safe(root, a["path"])
        path.parent.mkdir(parents=True, exist_ok=True)
        ref = uuid.uuid4().hex
        body = a["markdown"]
    else:
        n = locate(root, a["ref"])
        demand(a["expected_revision"] == n["revision"], "CONFLICT")
        path = safe(root, n["path"])
        ref = n["ref"][5:] if n["persistent"] else uuid.uuid4().hex
        body = n["markdown"]
        edit = a["edit"]
        left, right = section_bounds(body, edit.get("section"))
        part = body[left:right]
        if edit["op"] == "append":
            part += edit["markdown"]
        else:
            demand(edit["op"] == "replace" and edit["old"] and part.count(edit["old"]) == 1, "EDIT_CONFLICT")
            part = part.replace(edit["old"], edit["new"])
        body = body[:left] + part + body[right:]
    demand("<!-- loom-note:" not in body)
    data = (f"<!-- loom-note: {ref} -->\n" + body).encode()
    demand(len(data) <= MAX)
    stage = Path(mkdtemp(dir=path.parent, prefix=".loom-write-"))
    try:
        with (stage / "next").open("xb") as temp:
            temp.write(data)
            temp.flush()
            os.fsync(temp.fileno())
        sync_dir(stage)
        sync_dir(path.parent)
    except OSError:
        (stage / "next").unlink(missing_ok=True)
        stage.rmdir()
        raise
    reply = dict(ref="note-"+ref, persistent=True, revision=digest(data), path=path.relative_to(root).as_posix(),
                 operation_ref=key)
    return reply, None if new else n["revision"], stage.name


def sync_dir(folder):
    if os.name != "nt":
        fd = os.open(folder, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


def revision(path):
    try:
        info = path.lstat()
    except FileNotFoundError:
        return None
    demand(stat.S_ISREG(info.st_mode) and info.st_size <= MAX, "UNSUPPORTED_FILE")
    return digest(path.read_bytes())


def journal_paths(root, row):
    note = safe(root, json.loads(row["reply"])["path"])
    name = row["stage"]
    demand(re.fullmatch(r"\.loom-write-[a-z0-9_]+", name), "INVALID_PATH")
    stage = note.parent / name
    demand(not stage.is_symlink() and stage.resolve() == stage, "INVALID_PATH")
    return note, stage / "prior", stage / "next"


def restore(note, prior):
    # Reclaim an interrupted edit only if nobody has installed a new file.
    # Keep a displaced version for manual reconciliation on any conflict.
    if not prior.exists():
        return
    demand(stat.S_ISREG(prior.lstat().st_mode), "INVALID_PATH")
    try:
        os.link(prior, note)
    except FileExistsError:
        if not os.path.samefile(note, prior):
            return
    prior.unlink()
    sync_dir(note.parent)


def record(c, row, error=None):
    reply = json.dumps({"error": error}) if error else row["reply"]
    c.execute("INSERT INTO commits VALUES(?,?,?)", (row["id"], row["fingerprint"], reply))
    c.execute("DELETE FROM pending WHERE id=?", (row["id"],))


def reconcile(c, root, row, publish=False):
    """Use a commit witness in the Vault, never a second copy of the text in SQLite."""
    note, prior, staged = journal_paths(root, row)
    result = json.loads(row["reply"])
    before = row["before_revision"]
    after = result["revision"]
    try:
        # An exclusive link to our staged inode proves publication. If the
        # worker died during cleanup, the expected whole-file revision is
        # sufficient to finish recording an already delivered result.
        linked = staged.exists() and note.exists() and os.path.samefile(staged, note)
        delivered = linked or (not staged.exists() and revision(note) == after)
        if not delivered:
            if not publish:
                restore(note, prior)
                return
            demand(revision(staged) == after, "COMMIT_UNCONFIRMED")
            if before is not None:
                # Recovery itself may have stopped after linking prior back.
                if prior.exists() and note.exists() and os.path.samefile(prior, note):
                    restore(note, prior)
                if not prior.exists():
                    demand(revision(note) == before, "CONFLICT")
                    # Claim first, then verify what was actually displaced.
                    # An editor can save both before and after this rename.
                    os.rename(note, prior)
                    sync_dir(prior.parent)
                    sync_dir(note.parent)
                demand(revision(prior) == before and prior.stat().st_nlink == 1, "CONFLICT")
            try:
                os.link(staged, note)
            except FileExistsError:
                raise ValueError("CONFLICT") from None
            sync_dir(note.parent)
        if prior.exists():
            demand(revision(prior) == before, "CONFLICT")
        staged.unlink(missing_ok=True)
        demand(revision(note) == after, "COMMIT_UNCONFIRMED")
        prior.unlink(missing_ok=True)
        if staged.parent.exists():
            staged.parent.rmdir()
        sync_dir(note.parent)
        record(c, row)
        return result
    except ValueError as exc:
        restore(note, prior)
        # No retry may replay a rejected append, even if a later edit
        # happens to restore the exact input revision. A conflicting
        # displaced file stays in the hidden directory for its author.
        staged.unlink(missing_ok=True)
        if not prior.exists() and staged.parent.exists():
            staged.parent.rmdir()
        code = str(exc)
        record(c, row, code)
        if publish:
            c.execute("COMMIT")
            raise
    except OSError:
        restore(note, prior)
        raise


def committed(c, key, sig):
    row = c.execute("SELECT fingerprint,reply FROM commits WHERE id=?", (key,)).fetchone()
    if row:
        demand(row["fingerprint"] == sig, "CONFLICT")
        result = json.loads(row["reply"])
        if "error" in result:
            raise ValueError(result["error"])
        return result


def execute(config, frame):
    ctx = frame["context"]
    action = frame["handler"]
    identity = ctx["access_identity"]
    instance_ref = ctx["instance_ref"]
    demand(isinstance(identity, str) and identity and isinstance(instance_ref, str) and instance_ref, "ACCESS_DENIED")
    grants = [g for g in config["allowed_callers"] if identity == g["identity"] and instance_ref == g["instance_ref"]]
    demand(len(grants) == 1 and action in ACTIONS and action in grants[0]["actions"], "ACCESS_DENIED")
    root = Path(config["vault"]).resolve(strict=True)
    db = Path(config["receipts"]).resolve()
    demand(root.is_dir() and not db.is_relative_to(root))
    key = digest(json.dumps([str(root), identity, instance_ref, ctx.get("idempotency_key") or frame["call_id"]]).encode())
    args = frame["input"]
    sig = digest(json.dumps([action, args], sort_keys=True).encode())
    with closing(sqlite3.connect(db, timeout=4, isolation_level=None)) as c:
        c.row_factory = sqlite3.Row
        c.execute("CREATE TABLE IF NOT EXISTS commits (id TEXT PRIMARY KEY, fingerprint TEXT, reply TEXT)")
        c.execute("""CREATE TABLE IF NOT EXISTS pending (
            id TEXT PRIMARY KEY, vault TEXT, fingerprint TEXT, reply TEXT, before_revision TEXT, stage TEXT)""")
        c.execute("BEGIN IMMEDIATE")
        existing = committed(c, key, sig)
        if existing:
            return existing
        # Other callers can repair interrupted publication or restore the
        # displaced version. They cannot authorize a fresh write for it.
        for row in c.execute("SELECT * FROM pending WHERE vault=? AND id<>?", (str(root), key)).fetchall():
            reconcile(c, root, row)
        row = c.execute("SELECT * FROM pending WHERE id=?", (key,)).fetchone()
        if row is None:
            plan = apply(root, action, args, key)
            if action not in ("create_note", "update_note"):
                c.execute("COMMIT")
                return plan
            result, before, stage = plan
            c.execute("INSERT INTO pending VALUES(?,?,?,?,?,?)", (key, str(root), sig, json.dumps(result), before, stage))
            c.execute("COMMIT")
            c.execute("BEGIN IMMEDIATE")
            existing = committed(c, key, sig)
            if existing:
                return existing
            row = c.execute("SELECT * FROM pending WHERE id=?", (key,)).fetchone()
        demand(row is not None and row["fingerprint"] == sig, "CONFLICT")
        result = reconcile(c, root, row, publish=True)
        c.execute("COMMIT")
        return result


def emit(data):
    sys.stdout.buffer.write(json.dumps(data, ensure_ascii=False).encode() + b"\n")
    sys.stdout.buffer.flush()


def main():
    start = json.loads(sys.stdin.buffer.readline(1 << 20))
    demand(start["type"] == "start" and start["protocol"] == 1)
    config = start["config"]
    emit(dict(type="ready", protocol=1, handlers=ACTIONS))
    for raw in sys.stdin.buffer:
        cid = ""
        try:
            frame = json.loads(raw)
            if frame["type"] == "cancel":
                continue
            demand(frame["type"] == "invoke")
            cid = frame["call_id"]
            result = execute(config, frame)
            emit(dict(type="result", call_id=cid, result=result))
        except (ValueError, OSError, TypeError, KeyError, AttributeError, RecursionError, sqlite3.Error) as exc:
            code = str(exc) if isinstance(exc, ValueError) and re.fullmatch(r"[A-Z_]+", str(exc)) else "NOTE_REJECTED"
            emit(dict(type="error", call_id=cid, error=dict(code=code, message="Check grant, path and revision before retry")))


if __name__ == "__main__":
    if os.name != "nt":
        os.umask(0o077)
    main()
