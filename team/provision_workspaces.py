#!/usr/bin/env python3
"""Generate (but never apply) an operator-controlled per-user Compose plan."""
import argparse
import json
import os
from pathlib import Path
import re
import secrets
import stat

IMAGE = "t8y2/dbx:0.6.78"
MAX_WORKERS = 32
OWNER = re.compile(r"[0-9a-f]{32}")
PASSWORD = re.compile(r"[A-Za-z0-9_-]{43}")


def key(owner):
    return "worker-" + owner


def create_file(path, content, mode=0o600):
    # Direct writes are safe in our freshly created, private plan directory.
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
    with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as file:
        file.write(content)
        file.flush()
        os.fchmod(file.fileno(), mode)
        os.fsync(file.fileno())


def read_previous(path):
    if path is None:
        return {}
    with (path / "workers.json").open(encoding="utf-8") as file:
        raw = file.read((64 << 10) + 1)
    if len(raw) > 64 << 10:
        raise ValueError("previous worker plan is too large")
    data = json.loads(raw)
    if type(data) is not dict or len(data) > MAX_WORKERS:
        raise ValueError("invalid previous plan")
    reused = {}
    for owner, entry in data.items():
        if not OWNER.fullmatch(owner) or type(entry) is not dict:
            raise ValueError("invalid previous worker ID")
        pwd = entry.get("password")
        if (
            entry.get("origin") != f"http://{key(owner)}:4224"
            or type(pwd) is not str
            or not PASSWORD.fullmatch(pwd)
            or pwd in reused.values()
        ):
            raise ValueError("previous plan is not managed by this generator")
        reused[owner] = pwd
    return reused


def provision(output, owners, previous=None):
    if os.name != "posix":
        raise ValueError("generate on the Linux Docker host (Windows: use WSL on its Linux filesystem)")
    if len(set(owners)) != len(owners) or not all(OWNER.fullmatch(owner) for owner in owners):
        raise ValueError("each workspace ID must be a unique 32-character lowercase hex ID")
    output = output.resolve()
    if any(c in str(output) for c in "$\n\r"):
        raise ValueError("unsupported Compose path characters")
    if previous is not None and output.resolve() == previous.resolve():
        raise ValueError("choose a new output directory")
    users = read_previous(previous)
    for owner in owners:
        if owner not in users:
            users[owner] = secrets.token_urlsafe(32)
    if not users or len(users) > MAX_WORKERS:
        raise ValueError(f"provide between 1 and {MAX_WORKERS} workspace IDs")
    # The containing directory is private on the host. Docker mounts only
    # workers.json so the unprivileged gateway process can read that file.
    output.mkdir(mode=0o700, exist_ok=False)
    if stat.S_IMODE(output.stat().st_mode) & 0o077:
        raise ValueError("the filesystem did not create a private directory")
    services = {
        "dbx-team": {
            "environment": {"DBX_TEAM_WORKERS_FILE": "/run/secrets/dbx_team_workers"},
            "secrets": ["dbx_team_workers"],
            "networks": ["default"],
        }
    }
    networks, volumes, mapping = {}, {}, {}
    for owner, pwd in sorted(users.items()):
        worker = key(owner)
        network, volume = f"{worker}-net", f"{worker}-data"
        networks[network] = {"internal": True}
        volumes[volume] = {}
        services["dbx-team"]["networks"].append(network)
        env = output / (worker + ".env")
        create_file(env, f"DBX_PASSWORD={pwd}\nDBX_WEB_CAPTCHA=off\nDBX_DISABLE_PASSWORD_VIEWER=true\n")
        services[worker] = {
            "image": IMAGE,
            "env_file": [str(env)],
            "networks": [network],
            "volumes": [f"{volume}:/app/data"],
            "security_opt": ["no-new-privileges:true"],
            "cap_drop": ["ALL"],
        }
        mapping[owner] = {"origin": f"http://{worker}:4224", "password": pwd}
    mapping_file = output / "workers.json"
    create_file(mapping_file, json.dumps(mapping, indent=2) + "\n", 0o444)
    override = {
        "services": services,
        "networks": networks,
        "volumes": volumes,
        "secrets": {"dbx_team_workers": {"file": str(mapping_file)}},
    }
    plan = output / "compose.workspaces.json"
    create_file(plan, json.dumps(override, indent=2) + "\n")
    return plan


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True, help="new private directory on the Linux filesystem")
    parser.add_argument("--reuse", type=Path, help="previous generated directory; retains all IDs and secrets")
    parser.add_argument("workspace_id", nargs="*", help="immutable IDs shown in Team account management")
    args = parser.parse_args()
    try:
        plan = provision(args.out, args.workspace_id, args.reuse)
    except (OSError, ValueError) as error:
        # Avoid including values read from a private mapping in error output.
        parser.exit(2, f"Could not generate workspace plan ({type(error).__name__}). Check IDs and directory.\n")
    print(plan)


if __name__ == "__main__":
    main()
