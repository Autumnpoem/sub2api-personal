"""Local, in-memory subset of Sub2API v0.2.32 for portal acceptance.

Run python mock_sub.py [port]. No external services or files are used.
All credentials are fictional. Never send real credentials to the fixture.
"""

import argparse
import json
import re
import secrets
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import RLock
from urllib.parse import parse_qs, urlsplit


def now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


class Problem(Exception):
    def __init__(self, status, reason):
        self.status = status
        self.reason = reason


def check(valid, status=400, reason="BAD_REQUEST"):
    if not valid:
        raise Problem(status, reason)


def one(items, ident):
    check(ident in items, 404, "NOT_FOUND")
    return items[ident]


def group(gid, name, platform="openai", exclusive=False):
    return dict(id=gid, name=name, platform=platform, description="", status="active",
                is_exclusive=exclusive, subscription_type="standard", rate_multiplier=1,
                fallback_group_id=None, fallback_group_id_on_invalid_request=None,
                model_routing_enabled=False, created_at=now(), updated_at=now())


class Fixture:
    def __init__(self):
        self.lock = RLock()
        self.groups = {1: group(1, "OpenAI 公共池"), 2: group(2, "Claude 公共池", "anthropic"),
                       3: group(3, "已有专属组", exclusive=True)}
        self.users = {}
        self.keys = {}
        self.accounts = {}
        self.sessions = {}
        self.oauth = {}
        self.subscriptions = []
        self.next_key = self.next_account = 1
        self.next_group = 4
        for uid, username in enumerate(("admin", "alice", "bob", "outsider"), 1):
            self.users[uid] = dict(id=uid, email=username+"@example.com", username=username,
                                   role="admin" if uid == 1 else "user", balance=125.5,
                                   status="active", restrict_public_groups=False, concurrency=3,
                                   allowed_groups=[3] if uid in (1, 3) else None, created_at=now())
        for uid in (2, 3):
            self.add_key(self.users[uid], 1, "原有公共密钥")
        self.add_account(1, "原有共享账号", "shared@example.invalid")

    def allowed(self, user, g):
        return (g["status"] == "active" and g["subscription_type"] == "standard" and (
            g["id"] in (user["allowed_groups"] or [])
            or (not user["restrict_public_groups"] and not g["is_exclusive"])))

    def add_key(self, user, gid, name):
        g = one(self.groups, gid)
        check(self.allowed(user, g), 403, "GROUP_NOT_ALLOWED")
        check(isinstance(name, str) and name.strip())
        kid = self.next_key
        self.next_key += 1
        key = dict(id=kid, user_id=user["id"], group_id=gid, name=name,
                   key="sk-demo-" + secrets.token_hex(20), status="active",
                   created_at=now(), updated_at=now(), group=g, quota=0, quota_used=0)
        self.keys[kid] = key
        return key

    def add_account(self, gid, name, email):
        g = one(self.groups, gid)
        check(g["platform"] == "openai")
        aid = self.next_account
        self.next_account += 1
        stamp = int(datetime.now(timezone.utc).timestamp())
        def reset(seconds):
            return datetime.fromtimestamp(stamp + seconds, timezone.utc).isoformat().replace("+00:00", "Z")
        extra = dict(email=email, codex_5h_used_percent=18, codex_7d_used_percent=41,
                     codex_5h_reset_at=reset(14400), codex_7d_reset_at=reset(360000),
                     codex_5h_window_minutes=300, codex_7d_window_minutes=10080,
                     codex_usage_updated_at=now())
        account = dict(id=aid, name=name, platform="openai", type="oauth", status="active",
                       schedulable=True, group_ids=[gid], groups=[g], extra=extra,
                       credentials=dict(email=email, plan_type="plus",
                                        access_token="demo-upstream-private-" + str(aid)),
                       created_at=now(), updated_at=now())
        self.accounts[aid] = account
        return account

    def handle(self, method, url, headers, body):
        parsed = urlsplit(url)
        q = {k: v[-1] for k, v in parse_qs(parsed.query).items()}
        def page(items):
            rows = list(items)
            n, size = int(q.get("page", 1)), int(q.get("page_size", 20))
            check(n > 0 and size > 0)
            return dict(items=rows[(n-1)*size:n*size], page=n, page_size=size,
                        total=len(rows), pages=(len(rows)+size-1)//size)

        auth = headers.get("Authorization", "")
        bearer = auth[7:] if auth.startswith("Bearer ") else ""
        management = headers.get("x-api-key") == "demo-management-key"
        uid = self.sessions.get(bearer)
        if parsed.path == "/v1/models" and method == "GET":
            token = bearer or headers.get("x-api-key")
            k = next((k for k in self.keys.values() if k["key"] == token), None)
            check(k and k["status"] == "active", 401, "INVALID_API_KEY")
            check(self.allowed(self.users[k["user_id"]], k["group"]), 403, "GROUP_NOT_ALLOWED")
            return {"object": "list", "data": [{"id": "demo-model", "object": "model"}]}

        check(parsed.path.startswith("/api/v1/"), 404, "NOT_FOUND")
        p = parsed.path[len("/api/v1"):]
        op = method + " " + p
        if op == "GET /settings/public":
            return dict(version="0.2.32", registration_enabled=True, invitation_code_enabled=True,
                        site_name="Sub2API（测试）", backend_mode_enabled=False)
        if op == "POST /auth/login":
            email = body.get("email", "").strip().lower()
            u = next((u for u in self.users.values() if u["email"] == email), None)
            check(u and u["status"] == "active" and body.get("password") == "PortalDemo42!",
                  401, "INVALID_CREDENTIALS")
            access = "demo-" + secrets.token_urlsafe(32)
            self.sessions[access] = u["id"]
            return dict(access_token=access, refresh_token="demo-refresh", token_type="Bearer",
                        expires_in=3600, user=u)
        if p.startswith("/admin/"):
            check(management or uid, 401, "UNAUTHORIZED")
            check(management or self.users[uid]["role"] == "admin", 403, "FORBIDDEN")
            return self.admin(op, p, method, q, page, body)

        check(uid and self.users[uid]["status"] == "active", 401, "UNAUTHORIZED")
        user = self.users[uid]
        if op == "GET /auth/me":
            return dict(user, run_mode="standard")
        if op == "POST /auth/logout":
            del self.sessions[bearer]
            return {"message": "Logged out"}
        if op == "GET /groups/available":
            return [g for g in self.groups.values() if self.allowed(user, g)]
        if op == "GET /subscriptions/active":
            return [s for s in self.subscriptions if s["user_id"] == uid and s["status"] == "active"]
        if op == "GET /keys":
            return page(k for k in self.keys.values() if k["user_id"] == uid
                        and ("group_id" not in q or k["group_id"] == int(q["group_id"])))
        if op == "POST /keys":
            return self.add_key(user, body["group_id"], body["name"])
        if m := re.fullmatch(r"/keys/(\d+)", p):
            kid = int(m[1])
            key = one(self.keys, kid)
            check(key["user_id"] == uid, 403, "FORBIDDEN")
            if method == "GET":
                return key
            if method == "DELETE":
                del self.keys[kid]
                return {"message": "API key deleted successfully"}
        raise Problem(404, "NOT_FOUND")

    def admin(self, op, p, method, q, page, body):
        if op == "GET /admin/settings":
            return dict(allow_ungrouped_key_scheduling=False, default_subscriptions=[],
                        backend_mode_enabled=False, subscription_enabled=True, step_up_enabled=False)
        if op == "GET /admin/compliance":
            return dict(required=False)
        if op == "GET /admin/users":
            term = q.get("search", "").lower()
            return page(u for u in self.users.values() if term in u["email"])
        if m := re.fullmatch(r"/admin/users/(\d+)(/api-keys)?", p):
            uid = int(m[1])
            user = one(self.users, uid)
            if m[2] and method == "GET":
                return page(k for k in self.keys.values() if k["user_id"] == uid)
            if not m[2] and method == "PUT":
                allowed = body.get("allowed_groups", user["allowed_groups"]) or []
                check(all(i in self.groups for i in allowed))
                for field in ("allowed_groups", "restrict_public_groups", "status", "email"):
                    if field in body:
                        user[field] = body[field]
            if not m[2] and method in ("GET", "PUT"):
                return user
        if op == "GET /admin/subscriptions":
            return page(s for s in self.subscriptions
                        if all(str(s[k]) == q[k] for k in ("status", "group_id", "user_id") if k in q))
        if op in ("GET /admin/groups/all", "GET /admin/groups"):
            rows = [g for g in self.groups.values()
                    if all(g[k] == q[k] for k in ("platform", "status") if k in q)]
            return rows if p.endswith("/all") else page(rows)
        if op == "POST /admin/groups":
            check(body.get("name") and body.get("rate_multiplier", 1) > 0)
            check(not any(g["name"] == body["name"] for g in self.groups.values()), 409, "DUPLICATE")
            gid = self.next_group
            self.next_group += 1
            g = group(gid, body["name"], body.get("platform", "anthropic"))
            g.update(body, id=gid)
            self.groups[gid] = g
            return g
        if m := re.fullmatch(r"/admin/groups/(\d+)(/api-keys)?", p):
            gid = int(m[1])
            g = one(self.groups, gid)
            if method == "GET" and m[2]:
                return page(k for k in self.keys.values() if k["group_id"] == gid)
            if method == "GET":
                return dict(g, account_count=sum(gid in a["group_ids"] for a in self.accounts.values()))
            if method == "DELETE":
                del self.groups[gid]
                return {"message": "Group deleted successfully"}
        if op == "GET /admin/accounts":
            return page(a for a in self.accounts.values()
                        if ("group" not in q or int(q["group"]) in a["group_ids"])
                        and all(a[k] == q[k] for k in ("platform", "type", "status") if k in q))
        if m := re.fullmatch(r"/admin/accounts/(\d+)(/schedulable)?", p):
            aid = int(m[1])
            account = one(self.accounts, aid)
            if m[2] and method == "POST":
                check(type(body.get("schedulable")) is bool)
                account["schedulable"] = body["schedulable"]
                return account
            if not m[2] and method == "GET":
                return account
            if not m[2] and method == "DELETE":
                del self.accounts[aid]
                return {"message": "Account deleted successfully"}
        if op == "POST /admin/openai/generate-auth-url":
            sid, state = secrets.token_urlsafe(24), secrets.token_urlsafe(24)
            self.oauth[sid] = state
            return dict(session_id=sid, auth_url="https://auth.openai.com/oauth/authorize?state="+state)
        if op in ("POST /admin/openai/create-from-oauth", "POST /admin/accounts/import/codex-session"):
            check(len(body["group_ids"]) == 1)
            gid = body["group_ids"][0]
            name = body.get("name") or "OpenAI OAuth Account"
            if p.endswith("create-from-oauth"):
                check(body.get("state") and body.get("code") and
                      self.oauth.pop(body["session_id"], None) == body["state"])
                return self.add_account(gid, name, "oauth@example.invalid")
            check(body.get("update_existing") is False, 400, "EXPECTED_CREATE_ONLY")
            data = json.loads(body["content"])
            check(isinstance(data, dict))
            if not (data.get("accessToken") or data.get("access_token") or
                    (data.get("tokens") or {}).get("access_token")):
                return dict(total=1, created=0, updated=0, skipped=0, failed=1,
                            items=[dict(index=1, action="failed", message="missing access token")])
            a = self.add_account(gid, name, "imported@example.invalid")
            return dict(total=1, created=1, updated=0, skipped=0, failed=0,
                        items=[dict(index=1, action="created", name=name, account_id=a["id"])])
        raise Problem(404, "NOT_FOUND")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def dispatch(self):
        try:
            raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            body = json.loads(raw) if raw else {}
            check(isinstance(body, dict))
            with self.server.fixture.lock:
                data = self.server.fixture.handle(self.command, self.path, self.headers, body)
                result = data if self.path.startswith("/v1/") else {"code": 0, "message": "success", "data": data}
                reply = json.dumps(result, ensure_ascii=False).encode()
                status = 200
        except Problem as e:
            status = e.status
            reply = json.dumps(dict(code=status, message=e.reason, reason=e.reason)).encode()
        except (ValueError, KeyError, TypeError, AttributeError):
            status = 400
            reply = b'{"code":400,"message":"Bad request"}'
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(reply)))
        self.end_headers()
        self.wfile.write(reply)

    do_GET = do_PUT = do_POST = do_DELETE = dispatch


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("port", nargs="?", type=int, default=25934)
    parser.add_argument("--port", type=int, dest="override")
    args = parser.parse_args()
    with ThreadingHTTPServer(("127.0.0.1", args.override or args.port), Handler) as server:
        server.fixture = Fixture()
        print("Local Sub2API fixture on http://127.0.0.1:%d" % server.server_port, flush=True)
        server.serve_forever()
