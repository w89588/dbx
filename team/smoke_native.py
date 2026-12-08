#!/usr/bin/env python3
"""Validate the gateway against two real, disposable DBX Web containers."""
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


def docker(*args, check=True):
    return subprocess.run(["docker", *args], capture_output=True, text=True, check=check).stdout.strip()


def api(base, path, method="GET", data=None, *, cookie=None, expected=200, origin="https://team-test.invalid", extra_headers=None):
    headers = {"Origin": origin, "Accept": "application/json"}
    if extra_headers:
        headers.update(extra_headers)
    if cookie:
        headers["Cookie"] = cookie
    if data is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(data).encode()
    try:
        r = urlopen(Request(base + path, data, headers, method=method), timeout=12)
    except HTTPError as error:
        r = error
    with r:
        if r.status != expected:
            raise AssertionError(f"{method} {path}: HTTP {r.status}, expected {expected}")
        cookie = r.headers.get("Set-Cookie")
        return json.load(r), cookie.split(";", 1)[0] if cookie else None


def wait_for(fn):
    for _ in range(50):
        try:
            return fn()
        except (URLError, OSError):
            time.sleep(0.2)
    raise RuntimeError("test service did not start")


def smoke(team_image, worker_image):
    for image in (team_image, worker_image):
        docker("image", "inspect", image)
    tag = "dbx-native-test-" + secrets.token_hex(5)
    names = [tag, tag + "-alice", tag + "-bob"]
    vols = [name + "-data" for name in names]
    user_pass = secrets.token_urlsafe(30)
    worker_pass = {user: secrets.token_urlsafe(30) for user in ("alice", "bob")}
    with tempfile.TemporaryDirectory(prefix=tag) as root:
        root = Path(root)
        bootstrap, workers = root / "bootstrap", root / "workers.json"
        bootstrap.write_text(user_pass, encoding="utf-8")
        os.chmod(bootstrap, 0o444)

        def start_team():
            docker("run", "-d", "--pull=never", "--name", names[0], "--network", tag, "--cap-drop=ALL",
                   "--security-opt=no-new-privileges", "--read-only", "-p", "127.0.0.1::4224",
                   "-v", f"{vols[0]}:/team-data", "-v", f"{bootstrap}:/run/bootstrap:ro",
                   "-v", f"{root}:/opt/test-secret:ro", "-e", "DBX_TEAM_ADMIN_PASSWORD_FILE=/run/bootstrap",
                   "-e", "DBX_TEAM_ORIGIN=https://team-test.invalid",
                   *(["-e", "DBX_TEAM_WORKERS_FILE=/opt/test-secret/workers.json"] if workers.exists() else []),
                   team_image)
            addr = docker("port", names[0], "4224/tcp")
            assert addr.startswith("127.0.0.1:") and "\n" not in addr
            base = "http://" + addr
            wait_for(lambda: api(base, "/healthz"))
            return base

        def team_login(base, name):
            user, cookie = api(base, "/api/team/login", "POST", {"username": name, "password": user_pass})
            assert cookie.startswith("dbx_team_session=")
            return user, cookie

        try:
            docker("network", "create", tag)
            for vol in vols:
                docker("volume", "create", vol)
            base = start_team()
            _, admin = team_login(base, "admin")
            mapping = {}
            for i, (user, password) in enumerate(worker_pass.items(), 1):
                info, _ = api(base, "/api/team/users", "POST", {
                    "username": user, "password": user_pass, "role": "editor"}, cookie=admin, expected=201)
                docker("run", "-d", "--pull=never", "--name", names[i], "--network", tag,
                       "--cap-drop=ALL", "--security-opt=no-new-privileges",
                       "-v", f"{vols[i]}:/app/data", "-e", "DBX_PASSWORD=" + password,
                       "-e", "DBX_WEB_CAPTCHA=off", worker_image)
                ip = docker("inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", names[i])
                direct = "http://" + ip + ":4224"
                _, worker_cookie = wait_for(lambda: api(direct, "/api/auth/login", "POST", {"password": password}))
                assert worker_cookie.startswith("dbx_session=")
                api(direct, "/api/connection/save", "POST", {"configs":[{
                    "id":"same-connection-id", "name":user+" connection", "db_type":"postgres",
                    "host":"unused.invalid", "port":5432, "username":"fixture",
                    "password":"fixture-only-"+password, "database":"fixture"}]}, cookie=worker_cookie)
                # Only the disposable test harness seeds the upstream endpoint.
                api(direct,"/api/history/save","POST",{"entry":{
                    "id":"same-history-id","connection_name":"fixture","database":"",
                    "sql":"select '"+user+" history';","executed_at":"2026-01-01T00:00:00Z",
                    "execution_time_ms":1,"success":True}},cookie=worker_cookie)
                mapping[info["id"]] = {"origin": "http://" + names[i] + ":4224", "password": password}
            workers.write_text(json.dumps(mapping), encoding="utf-8")
            os.chmod(workers, 0o444)
            os.chmod(root,0o711)  # synthetic secrets in this disposable directory
            docker("rm", "-f", names[0])
            base = start_team()
            _, admin = team_login(base, "admin")
            _, alice = team_login(base, "alice")
            _, bob = team_login(base, "bob")
            native = "/api/team/native/"
            files = native + "saved-sql"
            assert api(base, files, cookie=admin)[0] == {"files": [], "folders": []}
            for name, cookie in (("alice", alice), ("bob", bob)):
                row = {"id":"same-id","connectionId":"","database":"","name":name,"sql":"select '"+name+" SQL';",
                       "createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}
                _, leaked = api(base, files, "POST", row, cookie=cookie)
                assert not leaked
            def verify(base, name, cookie):
                lib, _ = api(base, files, cookie=cookie)
                assert [f["name"] for f in lib["files"]] == [name]
                sql, _ = api(base, files+"/same-id", cookie=cookie)
                assert name+" SQL" in sql["sql"]
                history, _ = api(base, native+"history", cookie=cookie)
                assert [h["sql"] for h in history] == ["select '"+name+" history';"]
                connections, _ = api(base,native+"connections",cookie=cookie)
                assert connections == [{"id":"same-connection-id","name":name+" connection","db_type":"postgres"}]
            verify(base,"alice",alice)
            verify(base,"bob",bob)
            api(base, files, expected=401)
            api(base, native+"query/execute","POST",{},cookie=alice,expected=404)
            api(base, "/api/team/users","PATCH",{"username":"bob","role":"viewer"},cookie=admin)
            api(base, files, cookie=bob, expected=401)
            _, bob = team_login(base,"bob")
            verify(base,"bob",bob)
            api(base,files+"/same-id","DELETE",cookie=bob,expected=403)
            api(base,files+"/same-id","DELETE",cookie=alice)
            after, _ = api(base,files+"/same-id",cookie=alice)
            assert after is None
            verify(base,"bob",bob)
            docker("restart", names[2])
            ip = docker("inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", names[2])
            # Wait for the restarted upstream server, not merely Docker's process start.
            wait_for(lambda: api("http://" + ip + ":4224", "/api/auth/login", "POST",
                                 {"password": worker_pass["bob"]}))
            # A worker restart invalidates its native cookie; a read refreshes it.
            verify(base,"bob",bob)
            print("PASS: real DBX files/history/connection summaries A/B isolation, scoped viewer, admin isolation, restart persistence")
        finally:
            for name in names:
                docker("rm", "-f", name, check=False)
            for vol in vols:
                docker("volume", "rm", vol, check=False)
            docker("network", "rm", tag, check=False)


if __name__ == "__main__":
    smoke(*sys.argv[1:])
