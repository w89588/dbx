#!/usr/bin/env python3
"""Real MySQL test. No existing database, volume or credentials are touched."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time

from smoke_native import api as native_api, docker, wait_for


def smoke(image, mysql_image, dist=None, win_node=None, playwright=None, chromium=None):
    for name in (image, mysql_image):
        docker("image", "inspect", name)
    tag = "dbx-query-test-" + secrets.token_hex(5)
    team, db = tag + "-team", tag + "-mysql"
    team_vol, db_vol = team + "-data", db + "-data"
    password, rootpass, reader = (secrets.token_urlsafe(24) for _ in range(3))

    origin = "https://team-test.invalid"
    if dist:
        assert win_node and playwright and chromium
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            origin = f"http://127.0.0.1:{sock.getsockname()[1]}"

    def api(base, path, *args, **kwargs):
        return native_api(base, path, *args, **kwargs, origin=origin)

    def sql(query):
        return subprocess.run(["docker", "exec", "-i", db, "sh", "-c",
                               'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N'],
                              input=query, text=True, capture_output=True, check=True).stdout.strip()

    with tempfile.TemporaryDirectory(prefix=tag) as tmp:
        path=Path(tmp)
        bootstrap=path/"bootstrap"
        bootstrap.write_text(password,encoding="utf-8")
        sources=path/"sources.json"
        sources.write_text(json.dumps({"fixture":{"name":"MySQL fixture","host":db,"port":"3306",
                         "database":"sample","username":"dbx_reader","password":reader,"private_network":True},
                         "unsafe":{"name":"Incorrect grant fixture","host":db,"port":"3306",
                         "database":"sample","username":"dbx_writer","password":reader,"private_network":True},
                         "untrusted":{"name":"Untrusted TLS fixture","host":db,"port":"3306",
                         "database":"sample","username":"dbx_reader","password":reader}}),encoding="utf-8")
        for p in (bootstrap,sources):
            os.chmod(p,0o444)

        def start_team():
            docker("run","-d","--pull=never","--name",team,"--network",tag,"--read-only",
                   "--cap-drop=ALL","--security-opt=no-new-privileges","-p", origin.removeprefix("http://")+":4224" if dist else "127.0.0.1::4224",
                   "-v",f"{team_vol}:/team-data","-v",f"{bootstrap}:/run/bootstrap:ro",
                   "-v",f"{sources}:/run/sources:ro","-e","DBX_TEAM_ADMIN_PASSWORD_FILE=/run/bootstrap",
                   "-e","DBX_TEAM_MYSQL_SOURCES_FILE=/run/sources","-e","DBX_TEAM_ORIGIN="+origin,
                   *(["-v",f"{dist}:/team-workbench:ro","-e","DBX_TEAM_WORKBENCH_DIR=/team-workbench"] if dist else []), image)
            port = docker("port",team,"4224/tcp")
            assert port.startswith("127.0.0.1:") and "\n" not in port
            base="http://"+port
            wait_for(lambda:api(base,"/healthz"))
            return base

        def login(base,user):
            return api(base,"/api/team/login","POST",{"username":user,"password":password})[1]

        try:
            docker("network","create",tag)
            for volume in (team_vol,db_vol): docker("volume","create",volume)
            docker("run","-d","--pull=never","--name",db,"--network",tag,
                   "-v",f"{db_vol}:/var/lib/mysql","-e","MYSQL_ROOT_PASSWORD="+rootpass,mysql_image)
            for _ in range(80):
                try:
                    if sql("SELECT 1;")=="1": break
                except subprocess.CalledProcessError:
                    pass
                time.sleep(.5)
            else:
                raise RuntimeError("disposable MySQL did not start")
            sql("CREATE DATABASE sample; CREATE TABLE sample.items (id INT, name VARCHAR(32));"
                "INSERT INTO sample.items VALUES (1,'fixture-original');"
                "CREATE DATABASE other; CREATE TABLE other.items (id INT);"
                f"CREATE USER 'dbx_reader'@'%' IDENTIFIED BY '{reader}';"
                f"CREATE USER 'dbx_writer'@'%' IDENTIFIED BY '{reader}';"
                "GRANT SELECT ON sample.* TO 'dbx_reader'@'%';"
                "GRANT SELECT, UPDATE ON sample.* TO 'dbx_writer'@'%';")
            base=start_team()
            admin=login(base,"admin")
            member={}
            def add_member(user, actor_cookie):
                account,_=api(base,"/api/team/users","POST",{"username":user,"role":"editor","password":password},cookie=actor_cookie,expected=201)
                member[user]=account["id"]

            add_member("alice",admin)
            alice=login(base,"alice")
            endpoint="/api/team/query/"
            valid={"connection_id":"fixture","sql":"SELECT id,name FROM items"}
            grant={"user_id":member["alice"],"connection_id":"fixture","enabled":True}
            api(base,endpoint+"run","POST",valid,cookie=alice,expected=403)
            api(base,endpoint+"grants","PATCH",grant,cookie=alice,expected=403)
            api(base,endpoint+"grants","PATCH",grant,cookie=admin)
            assert api(base,endpoint+"sources",cookie=alice)[0]==[{"id":"fixture","name":"MySQL fixture"}]
            # A real in-flight query acts as a witness that creating Bob did
            # not restart the single team app or invalidate Alice's session.
            # MySQL's process list confirms the query is running, rather than
            # assuming a thread reaching the HTTP client means it has started.
            workspace="/api/team/workspace"
            alice_draft={"draft_sql":"SELECT 'alice private scratch';"}
            api(base,workspace,"PUT",alice_draft,cookie=alice)
            identity=docker("inspect","-f","{{.Id}} {{.State.StartedAt}}",team)
            slow={**valid,"sql":"SELECT SLEEP(4) AS onboarding_witness, name FROM items"}
            with ThreadPoolExecutor(max_workers=1) as executor:
                running=executor.submit(api,base,endpoint+"run","POST",slow,cookie=alice)
                for _ in range(40):
                    if sql("SELECT COUNT(*) FROM information_schema.PROCESSLIST "
                           "WHERE USER='dbx_reader' AND INFO LIKE '%onboarding_witness%';")=="1":
                        break
                    assert not running.done(), "fixture query completed before MySQL could confirm it was active"
                    time.sleep(.05)
                else:
                    raise AssertionError("could not observe an active read during onboarding")
                add_member("bob",admin)
                assert not running.done(), "new member was not created before Alice's query finished"
                assert running.result(timeout=8)[0]["rows"]==[["0","fixture-original"]]
            assert docker("inspect","-f","{{.Id}} {{.State.StartedAt}}",team)==identity
            assert api(base,"/api/team/me",cookie=alice)[0]["id"]==member["alice"]
            bob=login(base,"bob")
            assert api(base,workspace,cookie=bob)[0]=={"draft_sql":""}
            bob_draft={"draft_sql":"SELECT 'bob private scratch';"}
            api(base,workspace,"PUT",bob_draft,cookie=bob)
            assert api(base,workspace,cookie=alice)[0]==alice_draft
            assert api(base,endpoint+"sources",cookie=bob)[0]==[]
            for enabled in (False,True):
                updated,_=api(base,"/api/team/users","PATCH",{"username":"bob","enabled":enabled},cookie=admin)
                assert updated["id"]==member["bob"] and updated["enabled"] is enabled
                api(base,"/api/team/me",cookie=bob,expected=401)
                assert api(base,workspace,cookie=alice)[0]==alice_draft
            bob=login(base,"bob")
            assert api(base,workspace,cookie=bob)[0]==bob_draft
            print("PASS: one team app container, new member added during a real in-flight read, previous session and private drafts preserved across onboarding and suspension")
            api(base,endpoint+"run","POST",valid,cookie=bob,expected=403)
            api(base,endpoint+"run","POST",valid,cookie=admin,expected=403)
            api(base,endpoint+"run","POST",{**valid,"host":"ignored.invalid"},cookie=alice,expected=400)
            result,_=api(base,endpoint+"run","POST",valid,cookie=alice)
            assert result["columns"]==["id","name"] and result["rows"]==[["1","fixture-original"]]
            for statement in ("UPDATE items SET name='unexpected'", "SELECT id FROM other.items", "SELECT id FROM items; SELECT 2"):
                api(base,endpoint+"run","POST",{**valid,"sql":statement},cookie=alice,expected=422)
            assert sql("SELECT name FROM sample.items;")=="fixture-original"
            api(base,endpoint+"grants","PATCH",{**grant,"connection_id":"unsafe"},cookie=admin)
            api(base,endpoint+"run","POST",{**valid,"connection_id":"unsafe"},cookie=alice,expected=422)
            api(base,endpoint+"grants","PATCH",{**grant,"connection_id":"untrusted"},cookie=admin)
            api(base,endpoint+"run","POST",{**valid,"connection_id":"untrusted"},cookie=alice,expected=422)
            library = "/api/team/native/saved-sql"
            saved = {"id":"restart-sql","name":"Private restart fixture","sql":"SELECT 'private-restart-marker'"}
            api(base,library,"POST",saved,cookie=alice,extra_headers={"If-None-Match":"*"})
            assert api(base,library+"/restart-sql",cookie=bob)[0] is None
            assert api(base,library+"/restart-sql",cookie=admin)[0] is None
            logs=docker("logs",team)
            assert '"connection_id":"fixture"' in logs and '"outcome":"success"' in logs
            for private in (password,reader,valid["sql"],slow["sql"],alice_draft["draft_sql"],saved["sql"],"fixture-original"):
                assert private not in logs
            docker("rm","-f",team)
            base=start_team()
            admin,alice=login(base,"admin"),login(base,"alice")
            assert api(base,library+"/restart-sql",cookie=alice)[0]["sql"]==saved["sql"]
            print("PASS: private SQL survives team container replacement and stays private without a stock DBX worker")
            api(base,endpoint+"run","POST",valid,cookie=alice)
            api(base,endpoint+"grants","PATCH",{**grant,"enabled":False},cookie=admin)
            api(base,endpoint+"run","POST",valid,cookie=alice,expected=403)
            if dist:
                script = Path(__file__).resolve().with_name("smoke_workbench_query.mjs")
                windows_path = subprocess.check_output(["wslpath","-w",str(script)], text=True).strip()
                subprocess.run([win_node,windows_path], input=json.dumps({
                    "origin":base,"password":password,"playwright":playwright,"chromium":chromium
                }), text=True, check=True, timeout=100)
                assert sql("SELECT name FROM sample.items;") == "fixture-original"
            print("PASS: real MySQL least privilege, scoped grants, denied writes, unchanged database, safe audit, persistence and revocation")
        finally:
            for name in (team,db): docker("rm","-f",name,check=False)
            for name in (team_vol,db_vol): docker("volume","rm",name,check=False)
            docker("network","rm",tag,check=False)


if __name__=="__main__":
    smoke(*sys.argv[1:])
