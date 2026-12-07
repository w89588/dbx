#!/usr/bin/env python3
"""Exercise an already-built DBX Team image in disposable, loopback-only containers."""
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


ORIGIN = "https://internal-test.invalid"
IMAGE = sys.argv[1] if len(sys.argv) > 1 else "dbx-team:local-control-plane"
NAME = "dbx-team-qa-" + secrets.token_hex(5)
VOLUME = NAME + "-data"
PASSWORD = secrets.token_urlsafe(24)


def docker(*args, check=True):
    return subprocess.run(["docker", *args], check=check, capture_output=True, text=True).stdout.strip()


def start(name, password_file, publish=True):
    docker("run", "--detach", "--name", name, *(["--publish", "127.0.0.1::4224"] if publish else []),
           "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
           "--mount", f"type=volume,source={VOLUME},target=/team-data",
           "--mount", f"type=bind,source={password_file},target=/run/bootstrap,readonly",
           "--env", "DBX_TEAM_ORIGIN=" + ORIGIN,
           "--env", "DBX_TEAM_ADMIN_PASSWORD_FILE=/run/bootstrap", IMAGE)
    if not publish:
        return None
    addr = docker("port", name, "4224/tcp")
    assert addr.startswith("127.0.0.1:") and "\n" not in addr
    return "http://" + addr


def call(base, method, path, data=None, cookie=None, status=200, origin=ORIGIN):
    headers = {"Origin": origin}
    if cookie:
        headers["Cookie"] = cookie
    body = None
    if data is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(data).encode()
    request = Request(base + path, method=method, headers=headers, data=body)
    try:
        r = urlopen(request, timeout=4)
    except HTTPError as error:
        r = error
    with r:
        assert r.status == status, (method, path, r.status, status)
        cookies = r.headers.get("Set-Cookie")
        return json.load(r), cookies


def wait_ready(base):
    retries = 48
    for _ in range(retries):
        try:
            call(base, "GET", "/healthz")
            return
        except (URLError, OSError):
            time.sleep(0.2)
    raise RuntimeError("Container not ready")


def sign_in(base, name):
    a, cookie = call(base, "POST", "/api/team/login", {"username": name, "password": PASSWORD})
    assert a["username"] == name and cookie
    assert "HttpOnly" in cookie and "Secure" in cookie and "SameSite=Strict" in cookie
    return cookie.split(";", 1)[0]


with tempfile.TemporaryDirectory(prefix=NAME) as tmp:
    password = Path(tmp) / "test-password"
    password.write_text(PASSWORD, encoding="utf-8")
    os.chmod(password, 0o444)  # ephemeral synthetic test secret, directory remains 0700
    docker("volume", "create", VOLUME)
    try:
        base = start(NAME, password)
        wait_ready(base)
        admin = sign_in(base, "admin")
        for user in ("alice", "bob"):
            call(base, "POST", "/api/team/users",
                 {"username": user, "password": PASSWORD, "role": "editor"}, admin, 201)
        alice, bob = (sign_in(base, "alice"), sign_in(base, "bob"))
        path = "/api/team/workspace"
        call(base, "PUT", path, {"draft_sql": "select 'alice';"}, alice)
        call(base, "PUT", path, {"draft_sql": "select 'bob';"}, bob)
        a, _ = call(base, "GET", path + "?owner=bob", cookie=alice)
        b, _ = call(base, "GET", path + "?owner=alice", cookie=bob)
        assert a == {"draft_sql": "select 'alice';"} and b == {"draft_sql": "select 'bob';"}
        c, _ = call(base, "GET", path, cookie=admin)
        assert c == {"draft_sql": ""}
        call(base, "GET", "/api/team/users", cookie=bob, status=403)
        call(base, "PUT", path, {"draft_sql": ""}, alice, 403, origin="https://other.invalid")
        call(base, "POST", "/mcp", {}, admin, 404)
        call(base, "PATCH", "/api/team/users", {"username": "bob", "enabled": False}, admin)
        call(base, "GET", path, cookie=bob, status=401)
        call(base, "PATCH", "/api/team/users", {"username": "admin", "enabled": False}, admin, 409)

        # A second writer must not initialize or overwrite the same team volume.
        start(NAME + "-duplicate", password, publish=False)
        for _ in range(30):
            running = docker("inspect", "-f", "{{.State.Running}}", NAME + "-duplicate")
            if running == "false":
                break
            time.sleep(0.2)
        assert running == "false"
        assert docker("inspect", "-f", "{{.State.ExitCode}}", NAME + "-duplicate") != "0"
        docker("restart", NAME)
        base = "http://" + docker("port", NAME, "4224/tcp")
        wait_ready(base)
        call(base, "GET", path, cookie=alice, status=401)
        a, _ = call(base, "GET", path, cookie=sign_in(base, "alice"))
        assert a == {"draft_sql": "select 'alice';"}
        print("PASS: bootstrap, accounts, roles, owner isolation, revocation, persistent restart, one volume writer")
    except BaseException:
        print(docker("logs", NAME, check=False), file=sys.stderr)
        raise
    finally:
        docker("rm", "-f", NAME, NAME + "-duplicate", check=False)
        docker("volume", "rm", VOLUME, check=False)
