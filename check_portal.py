"""Offline verification. No external connections, accounts, or secrets."""
import contextlib, http.cookiejar, json, os, pathlib, socket, subprocess, sys, tempfile, threading, time
import urllib.request as urlreq
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlparse
from mock_sub import Fixture, Handler, ThreadingHTTPServer

@contextlib.contextmanager
def isolated(exe):
    with tempfile.TemporaryDirectory(dir=".") as tmp, ThreadingHTTPServer(("127.0.0.1",0),Handler) as api:
        api.fixture=Fixture()
        threading.Thread(target=api.serve_forever,daemon=True).start()
        with socket.socket() as sock:
            sock.bind(("127.0.0.1",0))
            port=sock.getsockname()[1]
        addr="127.0.0.1:%d"%port
        credential=pathlib.Path(tmp)/"key"
        credential.write_text("ADMIN_API_KEY=demo-management-key")
        base="http://127.0.0.1:%d"%api.server_port
        store=pathlib.Path(tmp)/"members.json"
        cmd=[str(pathlib.Path(exe).resolve()),"-origins","http://"+addr,"-listen",addr,"-upstream",base+"/api/v1","-credential",str(credential),"-state",str(store)]
        p=None
        def start():
            nonlocal p
            if p:p.terminate();p.wait()
            p=subprocess.Popen(cmd)
            for _ in range(120):
                try:
                    with socket.create_connection(("127.0.0.1",port),1):return
                except OSError:
                    if p.poll()!=None:break
                    time.sleep(.04)
            raise Exception("portal didn't start")
        try:
            start()
            yield "http://"+addr,base,api.fixture,store,start
        finally:
            if p:p.terminate();p.wait()
            api.shutdown()

class Client:
    def __init__(self,site):
        self.site=site
        self.c=urlreq.build_opener(urlreq.ProxyHandler({}),urlreq.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def req(self,path,data=None,want=200,origin=None):
        h={"X-Self-Service":"1","Origin":origin or self.site,"Content-Type":"application/json"}
        req=urlreq.Request(self.site+"/self/api/"+path,headers=h,data=None if data==None else json.dumps(data).encode())
        try:r=self.c.open(req,timeout=6)
        except HTTPError as e:r=e
        with r: out=json.load(r)
        assert r.code==want,(r.code,path,want,out.get("error"))
        assert all(k not in json.dumps(out) for k in ["demo-management-key","demo-upstream-private","PortalDemo42!","demo-refresh","shared@example.invalid"])
        return out
    def login(self,name,want=200):return self.req("login",{"email":name+"@example.com","password":"PortalDemo42!"},want)

def model(api,k,want):
    try:r=urlreq.urlopen(urlreq.Request(api+"/v1/models",headers={"Authorization":"Bearer "+k}))
    except HTTPError as e:r=e
    with r:assert r.code==want,(r.code,want)

def test(exe,ui=False):
  with isolated(exe) as (site,base,fx,path,restart):
    if ui:
        subprocess.run(["node","browser.cjs",site],check=True)
        return
    admin,alice,bob,bad=[Client(site) for _ in range(4)]
    old=fx.keys[1]["key"];model(base,old,200)
    bad.req("me",want=401)
    bad.req("login",{},403,origin="https://invalid.example")
    bad.login("outsider",403)
    assert admin.login("admin")["role"]=="admin"
    assert admin.req("members")["members"]==[]
    admin.req("preview",dict(email="admin@example.com"),409)
    admin.req("preview",dict(email="lic@example.com"),404)
    def grant(name,uid,pub=[]):return dict(email=name+"@example.com",id=uid,public_group_ids=pub)
    assert admin.req("preview",{"email":"alice@example.com"})["affected_keys"]==1
    admin.req("grant",grant("bob",2),409)
    admin.req("grant",grant("alice",2,[3]),400)
    admin.req("grant",grant("alice",2))
    admin.req("grant",grant("bob",3,[2]))
    ga=alice.login("alice")["group_id"];gb=bob.login("bob")["group_id"];assert ga!=gb and ga>3
    assert fx.users[1]["allowed_groups"]==[3] and not fx.users[1]["restrict_public_groups"]
    assert fx.users[2]["allowed_groups"]==[ga] and fx.users[2]["restrict_public_groups"]
    assert fx.users[3]["allowed_groups"]==[gb,2] and fx.users[3]["restrict_public_groups"]
    model(base,old,403)
    print("PASS administrator, exact address, whitelist, public opt-in and old key permissions")
    alice.req("members",want=403);alice.req("access",dict(id=2,public_group_ids=[1]),403)
    def add(who,name):who.req("import",dict(name=name,content=json.dumps(dict(tokens=dict(access_token="demo-import"),group_ids=[1],update_existing=True))))
    alice.req("import",dict(content="[]"),400)
    add(alice,"A");add(bob,"B")
    a=alice.req("dashboard");b=bob.req("dashboard")
    assert [x["name"] for x in a["accounts"]]==["A"] and [x["name"] for x in b["accounts"]]==["B"]
    assert isinstance(a["accounts"][0]["weekly"]["reset_at"],int)
    assert a["keys"]==[] and len(b["groups"])==2
    aid=a["accounts"][0]["id"];bid=b["accounts"][0]["id"]
    assert fx.accounts[aid]["group_ids"]==[ga] and fx.accounts[bid]["group_ids"]==[gb]
    alice.req("account/delete",dict(id=bid),403)
    alice.req("account/status",dict(id=bid,schedulable=False),403)
    alice.req("account/status",dict(id=aid,schedulable=False))
    assert not fx.accounts[aid]["schedulable"] and fx.accounts[bid]["schedulable"]
    alice.req("key/create",dict(name="oops",group_id=gb),403)
    alice.req("key/create",dict(name="bad",group_id=1),403)
    alice.req("key/create",dict(name="bad",group_id=ga,user_id=3),400)
    ka=alice.req("key/create",dict(name="a",group_id=ga))["key"]
    kb=bob.req("key/create",dict(name="b",group_id=gb))["key"]
    b=bob.req("dashboard");a=alice.req("dashboard")
    assert ka not in json.dumps(a) and kb not in json.dumps(b)
    alice.req("key/delete",dict(id=b["keys"][0]["id"]),403)
    model(base,ka,200);model(base,kb,200)
    print("PASS single-account import, server group selection, API key lifecycle, denied cross-owner operations")
    link=alice.req("oauth/start",dict(name="Linked"))["auth_url"];s=parse_qs(urlparse(link).query)["state"][0]
    cb=dict(callback="http://localhost:1455/auth/callback?state="+s+"&code=demo")
    bob.req("oauth/finish",cb,400);alice.req("oauth/finish",cb);alice.req("oauth/finish",cb,400)
    assert len(alice.req("dashboard")["accounts"])==2
    fx.accounts[aid]["group_ids"].append(gb)
    alice.req("dashboard",want=409);bob.req("dashboard",want=409)
    fx.accounts[aid]["group_ids"].pop()
    assert all(k not in path.read_text() for k in ["demo-management-key","demo-import","PortalDemo42!",ka,kb])
    restart()
    alice.req("me",want=401);alice.login("alice");admin.login("admin")
    assert len(alice.req("dashboard")["accounts"])==2
    print("PASS OAuth flow/session binding, multi-group conflict refusal, secret-free disk state and restart")
    admin.req("access",dict(id=2,public_group_ids=[1]))
    model(base,old,200)
    pub=alice.req("key/create",dict(name="pub",group_id=1))["key"]
    model(base,pub,200)
    admin.req("access",dict(id=2,public_group_ids=[]));model(base,old,403);model(base,pub,403)
    admin.req("revoke",dict(id=2));alice.req("me",want=401);alice.login("alice",403)
    model(base,ka,403);model(base,kb,200)
    admin.req("grant",grant("alice",2));assert alice.login("alice")["group_id"]==ga
    model(base,ka,200);model(base,old,403)
    alice.req("account/delete",dict(id=aid));alice.req("key/delete",dict(id=a["keys"][0]["id"]))
    assert aid not in fx.accounts and bid in fx.accounts and not alice.req("dashboard")["keys"]
    print("PASS public access on/off, revocation, regrant, preserved owner state, deletion")

if __name__=="__main__":test(sys.argv[1],"--ui" in sys.argv)
