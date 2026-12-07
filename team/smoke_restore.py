#!/usr/bin/env python3
"""Cold restore rehearsal on one Docker host; creates only random synthetic fixtures."""
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time

from provision_workspaces import IMAGE, key, provision
from smoke_native import wait_for
from smoke_provision import call, wait_ready

TOOLS = "python:3.12-slim"
MYSQL = "mysql:8.4.13"


def docker(*args, check=True, input=None):
    result = subprocess.run(["docker", *args], input=input, capture_output=True, text=True)
    if check and result.returncode:
        raise RuntimeError(f"disposable Docker step failed: {args[0]} {args[1]}")
    return result


def private_text(path, content):
    path.write_text(content, encoding="utf-8")
    path.chmod(0o444)  # parent is 0700; container bind-mounts the individual file
    return path


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


class Stack:
    def __init__(self, team_image, path, project, network, password, sources):
        path.mkdir(mode=0o700)
        self.path, self.project = path, project
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        self.origin = f"http://127.0.0.1:{port}"
        self.password = password
        base = path / "compose.yaml"
        base.write_text(Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
                        .replace("build: .", f"image: {team_image}")
                        .replace("127.0.0.1:4248", f"127.0.0.1:{port}"), encoding="utf-8")
        overlay = Path(__file__).resolve().with_name("compose.mysql.yaml")
        self.args = ["compose", "-p", project, "-f", str(base), "-f", str(overlay)]
        self.env = dict(os.environ, DBX_TEAM_PASSWORD_FILE=str(private_text(path / "bootstrap", password)),
                        DBX_TEAM_MYSQL_SOURCES_FILE=str(private_text(path / "mysql.json", sources)),
                        DBX_TEAM_MYSQL_NETWORK=network)
        self.plan = None
        self.external = None

    def compose(self, *args, check=True):
        files = [path for path in (self.plan, self.external) if path is not None]
        overrides = [arg for path in files for arg in ("-f", str(path))]
        result = subprocess.run(["docker", *self.args, *overrides, *args], env=self.env,
                                capture_output=True, text=True)
        if check and result.returncode:
            raise RuntimeError(f"disposable Compose step failed: {args[0]}")
        return result

    def volume(self, slot):
        return f"{self.project}_{slot}"

    def use_restored_only(self, slots):
        self.external = self.path / "restored-volumes.json"
        self.external.write_text(json.dumps({"volumes": {
            slot: {"external": True, "name": self.volume(slot)} for slot in slots
        }}), encoding="utf-8")

    def start(self):
        self.compose("up", "-d", "--pull", "never")
        wait_ready(self.origin)

    def api(self, method, path, data=None, cookie=None, status=200):
        return call(self.origin, method, "/api/team/" + path, data, cookie, status)

    def login(self, username):
        entry, cookie = self.api("POST", "login", {"username": username, "password": self.password})
        assert cookie
        return entry, cookie.split(";", 1)[0]


def snapshot(volume, path):
    if docker("volume", "inspect", volume, check=False).returncode:
        raise RuntimeError("required source volume missing")
    with path.open("xb") as stream:
        result = subprocess.run(["docker", "run", "--rm", "--pull=never", "--network=none",
                                 "--read-only", "--mount", f"type=volume,src={volume},dst=/data,readonly",
                                 TOOLS, "tar", "-C", "/data", "-cpf", "-", "."],
                                stdout=stream, stderr=subprocess.PIPE)
    if result.returncode or path.stat().st_size == 0:
        raise RuntimeError("could not make a complete fixture archive")
    return digest(path)


def restore_fresh(volume, path, checksum):
    if not secrets.compare_digest(digest(path), checksum):
        raise ValueError("fixture archive checksum mismatch")
    if docker("volume", "inspect", volume, check=False).returncode == 0:
        raise RuntimeError("restore target volume already exists")
    docker("volume", "create", volume)
    with path.open("rb") as stream:
        result = subprocess.run(["docker", "run", "--rm", "-i", "--pull=never", "--network=none",
                                 "--read-only", "--mount", f"type=volume,src={volume},dst=/data",
                                 TOOLS, "tar", "-C", "/data", "-xpf", "-"],
                                stdin=stream, capture_output=True)
    if result.returncode:
        raise RuntimeError("fixture restore failed; do not start the destination")


def fixture_sql(container, text, check=True):
    return docker("exec", "-i", container, "sh", "-c",
                  'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N',
                  input=text, check=check)


def worker_api(stack, owner, plan, database_network=None):
    cid = stack.compose("ps", "-q", key(owner)).stdout.strip()
    assert cid
    network_info = json.loads(docker("inspect", "--format", "{{json .NetworkSettings.Networks}}",
                                     cid).stdout)
    assert len(network_info) == 1
    ip = next(iter(network_info.values()))["IPAddress"]
    endpoint = "http://" + ip + ":4224"
    if database_network:
        # Synthetic re-connect test only. Do not change the generated production plan
        # or expose the worker to a browser or other users.
        docker("network", "connect", database_network, cid)
    credentials = json.loads((plan.parent / "workers.json").read_text(encoding="utf-8"))
    _, auth = wait_for(lambda: call(endpoint, "POST", "/api/auth/login",
                                    {"password": credentials[owner]["password"]}))
    assert auth
    cookie = auth.split(";", 1)[0]
    return lambda method, path, data=None: call(endpoint, method, path, data, cookie)[0]


def verify_private_connection(stack, ids, network, reader, initial=None):
    alice = worker_api(stack, ids["alice"], stack.plan, network)
    bob = worker_api(stack, ids["bob"], stack.plan)
    connection_id = "restored-private-mysql"
    if initial:
        alice("POST", "/api/connection/save", {"configs": [{
            "id": connection_id, "name": "Alice private MySQL", "db_type": "mysql",
            "host": initial, "database": "sample", "port": 3306, "username": "dbx_reader",
            "read_only": True, "password": reader, "save_password": True,
        }]})
    records = alice("GET", "/api/connection/list")
    item, = [entry for entry in records if entry["id"] == connection_id]
    assert not any(entry["id"] == connection_id for entry in bob("GET", "/api/connection/list"))
    assert reader not in json.dumps(item), "native list must not expose the fixture secret"
    # Use only the credential reference returned by this worker. The test never
    # sends the database password in a connect request or reseeds it after restore.
    assert item["password"].startswith("__DBX_SAVED_CREDENTIAL__:")
    alice("POST", "/api/connection/connect", {"config": item})
    result = alice("POST", "/api/query/execute", {
        "connectionId": connection_id, "database": "sample", "sql": "SELECT id FROM items"
    })
    assert [[str(value) for value in row] for row in result["rows"]] == [["73"]]


def exercise(image):
    if not image.startswith("dbx-team:"):
        raise ValueError("use a locally built dbx-team image")
    for tag in (image, IMAGE, TOOLS, MYSQL):
        docker("image", "inspect", tag)
    token = "dbxrestore" + secrets.token_hex(8)
    network, private_network, db = token + "-net", token + "-private", token + "-mysql"
    password, rootpass, reader = (secrets.token_urlsafe(24) for _ in range(3))
    sources = json.dumps({"fixture": {"name": "MySQL fixture", "host": db, "port": "3306",
                         "database": "sample", "username": "dbx_reader", "password": reader,
                         "private_network": True}})

    with tempfile.TemporaryDirectory(prefix=token) as tmp:
        path = Path(tmp)
        source = Stack(image, path / "first-location", token + "a", network, password, sources)
        target = Stack(image, path / "other-location", token + "b", network, password, sources)
        dest_volumes = []
        try:
            docker("network", "create", "--internal", network)
            docker("run", "-d", "--rm", "--pull=never", "--name", db, "--network", network,
                   "--env", "MYSQL_ROOT_PASSWORD=" + rootpass, MYSQL)
            docker("network", "create", "--internal", private_network)
            docker("network", "connect", "--alias", db, private_network, db)
            for _ in range(80):
                if fixture_sql(db, "SELECT 1;", check=False).returncode == 0:
                    break
                time.sleep(.5)
            else:
                raise RuntimeError("temporary MySQL fixture did not start")
            fixture_sql(db, "CREATE DATABASE sample; CREATE TABLE sample.items(id INT);"
                        "INSERT INTO sample.items VALUES(73);"
                        f"CREATE USER 'dbx_reader'@'%' IDENTIFIED BY '{reader}';"
                        "GRANT SELECT ON sample.* TO 'dbx_reader'@'%';")

            source.start()
            _, admin = source.login("admin")
            ids = {}
            expected = {"alice": "SELECT 1 /* private Alice */", "bob": "SELECT 2 /* private Bob */"}
            for user in expected:
                account, _ = source.api("POST", "users", {"username": user, "role": "editor",
                                                         "password": password}, admin, 201)
                ids[user] = account["id"]
            source.plan = provision(source.path / "workspace-plan", list(ids.values()))
            source.start()
            _, admin = source.login("admin")
            for user, statement in expected.items():
                _, cookie = source.login(user)
                source.api("POST", "native/saved-sql", dict(id="same-file", connectionId="", name="fixture",
                           database="", sql=statement, createdAt="2026-12-07T00:00:00Z",
                           updatedAt="2026-12-07T00:00:00Z"), cookie)
            for user, enabled in (("alice", True), ("bob", True), ("bob", False)):
                source.api("PATCH", "query/grants", {"user_id": ids[user], "connection_id": "fixture",
                                                    "enabled": enabled}, admin)

            def verify(stack):
                _, admin = stack.login("admin")
                assert stack.api("GET", "query/sources", cookie=admin)[0] == []
                for user, statement in expected.items():
                    entry, cookie = stack.login(user)
                    assert entry["id"] == ids[user] and entry["role"] == "editor"
                    record, _ = stack.api("GET", "native/saved-sql/same-file", cookie=cookie)
                    assert record["id"] == "same-file" and record["sql"] == statement
                    grants, _ = stack.api("GET", "query/sources", cookie=cookie)
                    assert [grant["id"] for grant in grants] == (["fixture"] if user == "alice" else [])
                    result, _ = stack.api("POST", "query/run", {"connection_id": "fixture",
                                          "sql": "SELECT id FROM items"}, cookie, 200 if user == "alice" else 403)
                    if user == "alice":
                        assert result["rows"] == [["73"]]

            verify(source)
            verify_private_connection(source, ids, private_network, reader, initial=db)
            _, old_session = source.login("alice")
            source.compose("stop")
            assert not source.compose("ps", "-q", "--status", "running").stdout.strip()
            bundle = path / "cold-backup"
            bundle.mkdir(mode=0o700)
            shutil.copyfile(source.plan.parent / "workers.json", bundle / "workers.json")
            relocated = provision(target.path / "workspace-plan", [], bundle)
            assert (relocated.parent / "workers.json").read_bytes() == (bundle / "workers.json").read_bytes()
            target.plan = relocated
            slots = ["dbx-team-data", *(key(owner) + "-data" for owner in ids.values())]
            hashes = {slot: snapshot(source.volume(slot), bundle / (slot + ".tar")) for slot in slots}
            target.use_restored_only(slots)

            for slot in slots[:-1]:
                vol = target.volume(slot)
                dest_volumes.append(vol)
                restore_fresh(vol, bundle / (slot + ".tar"), hashes[slot])
            missing = target.volume(slots[-1])
            assert docker("volume", "inspect", missing, check=False).returncode != 0
            failed = target.compose("up", "-d", "--pull", "never", check=False)
            assert failed.returncode != 0 and "external" in failed.stderr.lower() and missing in failed.stderr
            assert docker("volume", "inspect", missing, check=False).returncode != 0
            assert not target.compose("ps", "-q", "--status", "running").stdout.strip()
            print("PASS: missing external worker volume stops Compose without seeding empty state", flush=True)

            slot = slots[-1]
            dest_volumes.append(missing)
            try:
                restore_fresh(missing, bundle / (slot + ".tar"), "0" * 64)
            except ValueError:
                assert docker("volume", "inspect", missing, check=False).returncode != 0
            else:
                raise AssertionError("wrong archive digest accepted")
            restore_fresh(missing, bundle / (slot + ".tar"), hashes[slot])
            target.start()
            target.api("GET", "native/saved-sql/same-file", cookie=old_session, status=401)
            verify(target)
            verify_private_connection(target, ids, private_network, reader)
            print("PASS: native private MySQL connection reused only its restored credential reference", flush=True)
            print("PASS: three fresh restored volumes, relocated worker map, stable user IDs and separate SQL;"
                  " real MySQL grant and revocation retained", flush=True)
        finally:
            target.compose("down", check=False)
            for volume in dest_volumes:
                docker("volume", "rm", volume, check=False)
            source.compose("down", "-v", check=False)
            docker("rm", "-f", db, check=False)
            for test_network in (network, private_network):
                docker("network", "rm", test_network, check=False)


if __name__ == "__main__":
    if not __debug__:
        sys.exit("Do not disable assertions for this rehearsal.")
    exercise(*sys.argv[1:])
