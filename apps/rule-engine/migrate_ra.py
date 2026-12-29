"""Offline migration of fixed RA targets. Run without --apply first.

Accepts an OIC configuration or the rule-engine's own JSON/YAML settings.
The worker must be stopped before applying. No OIS grants are written.
"""
import argparse
from contextlib import closing
from copy import deepcopy
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import sqlite3
import tempfile

from rule_engine import actor, check, dump, select, text


def settings(document):
    return document["app_config"]["rule-engine"] if "app_config" in document else document


def convert(raw):
    """Patch just the relevant scalars in YAML, leaving unrelated apps untouched."""
    content = raw.decode("utf-8")
    try:
        original = json.loads(content)
        tree = None
    except json.JSONDecodeError:
        import yaml

        original = yaml.safe_load(content)
        tree = yaml.compose(content, Loader=yaml.SafeLoader)
    result = deepcopy(original)
    config = settings(result)
    registered = {}
    changes = []
    targets = config.get("targets", [])
    for i, target in enumerate(targets):
        if target.get("mode") != "ra":
            continue
        ref = text(target["instance_ref"])
        text(target["channel"])
        check(target["app"] == "remote-agent" and target["action"] in ("call_agent", "dispatch"),
              "unexpected RA target")
        check(sum(t["instance_ref"] == ref for t in targets) == 1, "ambiguous RA target")
        sources = [s for s in config["sources"] if s.get("ra_target") == ref]
        check(sources, "RA target has no fixed chat binding")
        for source in sources:
            actor(source["receiver"])
            text(source["deployment"])
        if target["action"] != "dispatch":
            changes.append(i)
            target["action"] = "dispatch"
        registered[ref] = target

    if not changes:
        return config, registered, raw
    if tree is None:
        updated = json.dumps(result, ensure_ascii=False, indent=2)
    else:
        def member(node, key):
            (value,) = [value for k, value in node.value if k.value == key]
            return value

        if "app_config" in original:
            tree = member(member(tree, "app_config"), "rule-engine")
        nodes = member(tree, "targets").value
        updated = content
        for i in reversed(changes):
            value = member(nodes[i], "action")
            check(value.value == "call_agent", "ambiguous action in YAML")
            updated = updated[:value.start_mark.index] + "dispatch" + updated[value.end_mark.index:]
        check(yaml.safe_load(updated) == result, "unsafe YAML alias")
    return config, registered, updated.encode("utf-8")


def validate_source(config, raw, ref):
    fields = ("instance_ref", "event", "view_id", "scope_id")
    sources = [s for s in config["sources"] if select(s, *fields) == select(raw, *fields)]
    check(len(sources) == 1 and sources[0].get("ra_target") == ref, "chat binding changed")
    return sources[0]


def plan(db, config, registered):
    check(db.execute("SELECT identity FROM owner").fetchall() == [(text(config["operator"], 512),)],
          "state owner changed")
    changes = []
    for rid, spec in db.execute("SELECT id,spec FROM rules WHERE removed=0"):
        rule = json.loads(spec)
        target = rule.get("target", {})
        ref = target.get("instance_ref")
        if ref not in registered or target.get("action") != "call_agent" or "call_agent" not in rule["effects"]:
            continue
        check("after_position" in rule["params"], "RA group boundary missing")
        validate_source(config, rule["source"], ref)
        target["action"] = "dispatch"
        changes.append((dump(rule), rid))

    staged, unconfirmed = [], []
    pending = db.execute("""SELECT p.decision,p.binding,p.attempts,w.source
        FROM dispatch p LEFT JOIN ra_wakes w ON p.decision=w.decision WHERE p.due IS NOT NULL""")
    for decision, binding, attempts, source in pending:
        prior = json.loads(binding)
        if prior.get("mode") != "ra" or prior["action"] != "call_agent":
            continue
        ref = prior["instance_ref"]
        check(dict(prior, action="dispatch") == registered.get(ref), "pending RA binding changed")
        old = json.loads(source)
        check(validate_source(config, old, ref) == old, "pending chat source changed")
        if attempts:
            # A lost ACK can mean that an earlier call already created a Run.
            # A request under a different wire action cannot prove otherwise.
            unconfirmed.append((decision,))
        else:
            staged.append((dump(registered[ref]), decision))
    return changes, staged, unconfirmed


def replace(path, data):
    stat = path.stat()
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        tmp = Path(f.name)
        f.write(data)
        f.flush()
        os.fsync(f.fileno())
    try:
        if hasattr(os, "chown"):
            os.chown(tmp, stat.st_uid, stat.st_gid)
        tmp.chmod(stat.st_mode & 0o777)
        os.replace(tmp, path)
    finally:
        tmp.unlink(missing_ok=True)


def migrate(path, *, apply=False):
    check(path.is_file() and not path.is_symlink(), "invalid configuration path")
    raw = path.read_bytes()
    config, registered, updated = convert(raw)
    if not registered:
        return {"status": "current"}
    state = Path(config["db"])
    check(state.is_absolute() and state.is_file() and not state.is_symlink(), "invalid state path")
    lease = Path(str(state) + ".owner")
    check(not lease.is_symlink(), "invalid lock")
    with closing(sqlite3.connect(lease if apply else ":memory:", timeout=0)) as owner:
        if apply:
            owner.execute("BEGIN EXCLUSIVE")
        with closing(sqlite3.connect(state.as_uri() + ("?mode=rw" if apply else "?mode=ro"), uri=True)) as db:
            changes, staged, unconfirmed = plan(db, config, registered)
            if raw == updated and not (changes or staged or unconfirmed):
                return {"status": "current"}
            report = {"status": "planned", "rules": len(changes), "staged": len(staged),
                      "unconfirmed": len(unconfirmed), "config": raw != updated}
            if not apply:
                return report
            suffix = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S-%f")
            backup = state.parent / ("rule-engine-backup-" + suffix)
            backup.mkdir(mode=0o700)
            (backup / "config").write_bytes(raw)
            with closing(sqlite3.connect(backup / "ledger.sqlite")) as snapshot:
                db.backup(snapshot)
                check(snapshot.execute("PRAGMA integrity_check").fetchone() == ("ok",), "invalid backup")
            check((backup / "config").read_bytes() == path.read_bytes() == raw, "configuration changed")
            replaced = False
            try:
                with db:
                    db.execute("BEGIN IMMEDIATE")
                    db.executemany("UPDATE rules SET spec=? WHERE id=?", changes)
                    db.executemany("UPDATE dispatch SET binding=? WHERE decision=?", staged)
                    db.executemany("""UPDATE dispatch SET due=NULL,
                        last_error='RA admission unconfirmed across upgrade' WHERE decision=?""", unconfirmed)
                    db.executemany("UPDATE decisions SET status='unknown' WHERE id=?", unconfirmed)
                    check(not any(plan(db, config, registered)), "migration incomplete")
                    if raw != updated:
                        replace(path, updated)
                        replaced = True
            except BaseException:
                if replaced:
                    replace(path, raw)
                raise
            return {**report, "status": "migrated", "backup": str(backup)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True, type=Path)
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    print(json.dumps(migrate(args.config, apply=args.apply)))
