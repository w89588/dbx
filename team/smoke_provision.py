#!/usr/bin/env python3
"""Real Compose provisioning and additive upgrade, using only disposable data."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

from provision_workspaces import provision


def call(origin, method, path, data=None, cookie=None, expected=200):
    headers = {"Origin": origin, "Content-Type": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    request = Request(origin + path, None if data is None else json.dumps(data).encode(),
                      headers, method=method)
    try:
        result = urlopen(request, timeout=12)
    except HTTPError as exception:
        result = exception
    with result:
        assert result.status == expected, (method, path, result.status, expected)
        return json.load(result), result.headers.get("Set-Cookie")


def wait_ready(origin):
    for _ in range(40):
        try:
            return call(origin, "GET", "/healthz")
        except (URLError, OSError):
            time.sleep(.25)
    raise RuntimeError("disposable gateway did not start")


def smoke(image, dist=None, win_node=None, playwright=None, chromium=None):
    assert image.startswith("dbx-team:")
    name = "dbxprovision" + secrets.token_hex(5)
    password = secrets.token_urlsafe(28)
    with tempfile.TemporaryDirectory(prefix=name) as tmp:
        root = Path(tmp)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        origin = f"http://127.0.0.1:{port}"
        boot = root / "bootstrap"
        boot.write_text(password + "\n", encoding="utf-8")
        boot.chmod(0o444)
        base = root / "compose.yaml"
        template = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        base.write_text(template.replace("build: .", f"image: {image}").replace(
            "127.0.0.1:4248", f"127.0.0.1:{port}"), encoding="utf-8")
        env = dict(os.environ, DBX_TEAM_PASSWORD_FILE=str(boot))
        active = None
        workbench = []
        if dist:
            assert win_node and playwright and chromium
            env["DBX_TEAM_WORKBENCH_DIR"] = dist
            workbench = ["-f", str(Path(__file__).resolve().with_name("compose.workbench.yaml"))]

        def compose(*args, check=True):
            args = ["docker", "compose", "-p", name, "-f", str(base),
                    *workbench, *([] if active is None else ["-f", str(active)]), *args]
            p = subprocess.run(args, env=env, check=False, capture_output=True, text=True)
            if check and p.returncode:
                # Do not output Compose config or inspect, which can include passwords.
                raise RuntimeError(f"disposable Compose command failed: {args[-1]}")
            return p.stdout.strip()

        def api(method, path, data=None, cookie=None, status=200):
            return call(origin, method, "/api/team/" + path, data, cookie, status)

        def login(user):
            _, cookie = api("POST", "login", {"username": user, "password": password})
            assert cookie
            return cookie.split(";", 1)[0]

        def write_file(cookie, sql):
            data = dict(id="same-file", connectionId="", name="fixture", database="", sql=sql,
                        createdAt="2026-12-07T00:00:00Z", updatedAt="2026-12-07T00:00:00Z")
            api("POST", "native/saved-sql", data, cookie)

        try:
            compose("up", "-d", "--pull", "never")
            wait_ready(origin)
            admin = login("admin")
            ids = {}
            for user in ("alice", "bob"):
                entry, _ = api("POST", "users", {"username": user, "password": password,
                                               "role": "editor"}, admin, 201)
                ids[user] = entry["id"]
            plan1 = root / "first"
            active = provision(plan1, [ids["alice"]])
            try:
                provision(plan1, [ids["bob"]])
            except FileExistsError:
                pass
            else:
                raise AssertionError("must never overwrite a plan")
            bad = root / "invalid"
            try:
                provision(bad, ["not-an-account-id"])
            except ValueError:
                assert not bad.exists()
            else:
                raise AssertionError("invalid ID accepted")
            compose("up", "-d", "--pull", "never")
            wait_ready(origin)
            alice = login("alice")
            write_file(alice, "select 1 /* Alice only */")
            api("GET", "native/saved-sql", cookie=login("bob"), status=503)

            plan2 = root / "second"
            active = provision(plan2, [ids["bob"]], plan1)
            old = json.loads((plan1 / "workers.json").read_text())
            new = json.loads((plan2 / "workers.json").read_text())
            assert old[ids["alice"]] == new[ids["alice"]]
            assert new[ids["alice"]]["password"] != new[ids["bob"]]["password"]
            compose("up", "-d", "--pull", "never")
            wait_ready(origin)
            alice, bob = login("alice"), login("bob")
            found, _ = api("GET", "native/saved-sql/same-file", cookie=alice)
            assert found["sql"] == "select 1 /* Alice only */"
            assert api("GET", "native/saved-sql/same-file", cookie=bob)[0] is None
            write_file(bob, "select 2 /* Bob only */")
            assert api("GET", "native/saved-sql/same-file", cookie=bob)[0]["sql"] != found["sql"]

            workers = []
            for user, owner in ids.items():
                cid = compose("ps", "-q", "worker-" + owner)
                status = subprocess.check_output(
                    ["docker", "inspect", "--format", "{{json .NetworkSettings}}", cid],
                    text=True)
                network = json.loads(status)
                assert not network["Ports"] or not any(network["Ports"].values())
                assert len(network["Networks"]) == 1
                workers.append(set(network["Networks"]))
                assert subprocess.check_output(
                    ["docker", "network", "inspect", "--format", "{{.Internal}}", *network["Networks"]],
                    text=True).strip() == "true"
                if dist:
                    addr = next(iter(network["Networks"].values()))["IPAddress"]
                    direct = f"http://{addr}:4224"
                    _, secret = call(direct,"POST","/api/auth/login",{"password":new[owner]["password"]})
                    cookie = secret.split(";",1)[0]
                    call(direct,"POST","/api/connection/save",{"configs":[{
                        "id":"same-connection","name":user+" connection","db_type":"postgres",
                        "host":"unused.invalid","database":"fixture","port":5432,"username":"fixture",
                        "password":"fixture-unused-db-password"
                    }]},cookie)
                    call(direct,"POST","/api/history/save",{"entry":{
                        "id":"same-history","connection_name":"fixture","database":"",
                        "sql":f"select '{user} history';","executed_at":"2026-01-01T00:00:00Z",
                        "execution_time_ms":1,"success":True
                    }},cookie)
            if dist:
                admin = login("admin")
                api("PATCH", "users", {"username":"bob","role":"viewer"}, admin)
                script = Path(__file__).resolve().with_name("smoke_workbench.mjs")
                windows_path = subprocess.check_output(["wslpath","-w",str(script)],text=True).strip()
                subprocess.run([win_node, windows_path], input=json.dumps({
                    "origin":origin,"password":password,"playwright":playwright,"chromium":chromium
                }), text=True, check=True, timeout=90)
            assert workers[0].isdisjoint(workers[1])
            print("PASS: generated Compose plans, additive upgrade, retained credential and data, separate worker networks, no published worker ports")
        finally:
            compose("down", "-v", check=False)


if __name__ == "__main__":
    smoke(*sys.argv[1:])
