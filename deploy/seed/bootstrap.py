"""Compose-private bootstrap. No passwords or API tokens are build arguments."""
from pathlib import Path
import json
import os
import re
import secrets
import sys

from seed import pin, save


DELIVERY = Path("/opt/loom-delivery")
STATE = Path("/state")
PRIVATE = Path("/run/seed-manager")
PG_INIT = Path("/run/seed-postgres")
CACHE_INIT = Path("/run/seed-redis")
BUILD = Path("/run/registry-build")
CHECK = Path("/check")
BUNDLE = "/opt/oi/bundle/"
CONFIG = dict(version=1, oi_connection="/state/oi/ra-connection.json",
              ra_binary="/opt/ra/loom-harness", ra_script="/opt/ra/scripts/standard_oi.py",
              ra_port=7331, bind="0.0.0.0", port=8850, ois_port=25220,
              oic_config="/state/oi/oic.yaml", oic_binary=BUNDLE + "oic", ois_binary=BUNDLE + "ois")


def private(path, uid=10001):
    if path.is_symlink():
        raise ValueError("Seed files cannot be symbolic links")
    path.chmod(0o700 if path.is_dir() else 0o600)
    os.chown(path, uid, uid)


def init_file(path, text, uid):
    if save(path, text) != text:
        raise RuntimeError("Service initialization files do not match the seed")
    private(path, uid)


def under(root, value, *, directory=False):
    path = Path(value)
    if not path.parts or ".." in path.parts:
        raise ValueError("Invalid delivery path")
    path = root / path
    if not path.is_relative_to(root) or path.resolve(strict=True) != path:
        raise ValueError("Delivery paths must stay inside the read-only mount")
    if not (path.is_dir() if directory else path.is_file()):
        raise ValueError("Unexpected delivery file type")
    return path


def delivery():
    """Only the local operator can opt in by mounting a read-only delivery."""
    if not DELIVERY.exists():
        return {}, None
    if DELIVERY.resolve(strict=True) != DELIVERY or DELIVERY.is_symlink():
        raise ValueError("Unexpected delivery mount")
    members = {f.name for f in DELIVERY.iterdir()}
    if not members:
        return {}, None
    if not os.statvfs(DELIVERY).f_flag & os.ST_RDONLY:
        raise ValueError("The operator delivery mount must be read-only")
    extra = under(DELIVERY, "extra.json") if "extra.json" in members else None
    packages = {}
    if "packages.json" in members:
        source = under(DELIVERY, "packages.json")
        spec = json.loads(source.read_text("utf8"))
        for name, item in spec.items():
            if (not re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,99}", name) or
                    name in {"devops", "ra", "ois", "oic", "postgres", "redis"} or
                    set(item) - {"path", "manifest", "argv", "inputs"}):
                raise ValueError("Invalid additional package")
            folder = under(DELIVERY, item["path"], directory=True)
            manifest = under(folder, item["manifest"])
            argv, inputs = item["argv"], item.get("inputs", [])
            if (not isinstance(argv, list) or not argv or not isinstance(inputs, list)
                    or any(not isinstance(v, str) or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", v)
                           for v in [*argv[1:], *inputs])):
                raise ValueError("Expected a delivery adapter and plain argument names")
            executable = under(DELIVERY, argv[0])
            if not os.access(executable, os.X_OK):
                raise ValueError("A delivery adapter must be executable")
            packages[name] = dict(path=str(folder), manifest=manifest.relative_to(folder).as_posix(),
                                  argv=[str(executable), *argv[1:]], inputs=inputs)
    return packages, extra


def prepare():
    packages, _ = delivery()
    # The default bookworm images run both servers as uid 999.
    pg_uid = int(os.getenv("LOOM_POSTGRES_UID", "999"))
    cache_uid = int(os.getenv("LOOM_REDIS_UID", "999"))
    if min(pg_uid, cache_uid) < 1:
        raise ValueError("Use non-root service users")
    secret_file = PRIVATE / "credentials.json"
    if not secret_file.exists():
        if any(STATE.iterdir()) or any((CHECK / "postgres").iterdir()) or any((CHECK / "redis").iterdir()):
            raise RuntimeError("Existing service volumes found. Restore the original seed volumes together.")
    if (PRIVATE / "initialized").exists() and not (STATE / "seed.json").exists():
        raise RuntimeError("Restore the original seed state volume")
    if (STATE / "oi/ready.json").is_file():
        if not (CHECK / "postgres/PG_VERSION").is_file() or not any((CHECK / "redis").iterdir()):
            raise RuntimeError("Restore the paired PostgreSQL and Redis volumes before starting OI.")
    for directory in [STATE, PRIVATE]:
        private(directory)
    if BUILD.is_dir():
        private(BUILD)
    private(PG_INIT, pg_uid)
    private(CACHE_INIT, cache_uid)
    credentials = json.loads(save(secret_file, {key: secrets.token_hex(32) for key in
                                                ("postgres", "devops", "oi", "redis")}))
    private(secret_file)
    for key in ["postgres", "devops", "oi", "redis"]:
        if len(bytes.fromhex(credentials[key])) != 32:
            raise ValueError("Invalid seed credentials")
    init_file(PG_INIT / "postgres-password", credentials["postgres"], pg_uid)
    sql = []
    for role in ("devops", "oi"):
        sql.append(f"CREATE ROLE {role} LOGIN PASSWORD '{credentials[role]}';")
        sql.append(f"CREATE DATABASE {role} OWNER {role};")
        sql.append(f"REVOKE CONNECT ON DATABASE {role} FROM PUBLIC;")
        sql.append(f"GRANT CONNECT ON DATABASE {role} TO {role};")
    init_file(PG_INIT / "10-databases.sql", "\n".join(sql), pg_uid)
    init_file(CACHE_INIT / "users.acl", f"user default on >{credentials['redis']} ~* &* +@all", cache_uid)
    pin(STATE / "oi-services.json", {key: credentials[key] for key in ("oi", "redis")})
    private(STATE / "oi-services.json")
    pin(STATE / "seed.json", dict(CONFIG, packages=packages))
    private(STATE / "seed.json")
    save(PRIVATE / "initialized", "1")


def run(role):
    if role == "prepare":
        return prepare()
    packages, extra = delivery()
    pin(STATE / "seed.json", dict(CONFIG, packages=packages), required=True)
    if role == "oi":
        credentials = json.loads((STATE / "oi-services.json").read_text("utf8"))
        os.environ["LOOM_OI_DATABASE_URL"] = f"postgresql://oi:{credentials['oi']}@db:5432/oi"
        cmd = ["/opt/oi/scripts/seed.py", "serve", "--executor"]
        if extra:
            cmd += ["--extra-config", str(extra)]
    elif role == "devops":
        credentials = json.loads((PRIVATE / "credentials.json").read_text("utf8"))
        os.environ["LOOM_SEED_PG_ADMIN_URL"] = f"postgresql://postgres:{credentials['postgres']}@db:5432/postgres"
        os.environ["LOOM_DEVOPS_DATABASE_URL"] = f"postgresql://devops:{credentials['devops']}@db:5432/devops"
        os.environ["LOOM_LOCAL_RECIPES"] = "/opt/devops/catalog/seed.json"
        cmd = ["host/standard.py", "serve", "--root", "/state/devops", "--config", "/state/seed.json"]
    else:
        raise ValueError("Unknown seed role")
    os.environ["LOOM_REDIS_URL"] = f"redis://:{credentials['redis']}@redis:6379/0"
    os.execv(sys.executable, [sys.executable, "-B", *cmd])


if __name__ == "__main__":
    os.umask(0o077)
    run(sys.argv[1])
