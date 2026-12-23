"""Read-only checks of the public routes after a Sub2API upgrade."""
import argparse
import concurrent.futures
import hashlib
import json
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import Request, build_opener, HTTPRedirectHandler

class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None

def fetch(host, path, expected=200):
    request = Request(host + path, headers={"X-Self-Service":"1","Origin":host})
    try:
        response = build_opener(NoRedirect).open(request,timeout=20)
    except HTTPError as error:
        response = error
    with response:
        if response.status != expected or response.url != host+path:
            raise ValueError(f"{path} received {response.status}, expected {expected} without redirects")
        return response.read()

def check(host):
    def compare(path,name):
        remote = fetch(host,path)
        content = Path(__file__).with_name(name).read_bytes()
        if remote != content:
            raise ValueError(f"{path} does not match the current checkout")
        return hashlib.sha256(remote).hexdigest()[:12]
    try:
        assets=[compare("/self/","index.html")]
        for name in ("portal.css","portal.js","sidebar.css","sidebar.js"):
            assets.append(compare("/self/"+name,name))
        for path in ("/", "/login", "/custom/sub2-personal"):
            html=fetch(host,path)
            if html.count(b"/self/sidebar.js")!=1 or b'"page_slug":"sub2-personal"' not in html:
                raise ValueError("missing injected menu on "+path)
        if json.loads(fetch(host,"/self/healthz")).get("status")!="ok":raise ValueError("personal health")
        if json.loads(fetch(host,"/health")).get("status")!="ok":raise ValueError("Sub2API health")
        if "error" not in json.loads(fetch(host,"/self/api/me",401)):raise ValueError("session auth")
        fetch(host,"/self/api/entry",401)
        fetch(host,"/api/v1/pages/sub2-personal",401)
        json.loads(fetch(host,"/v1/models",401))
        config=json.loads(fetch(host,"/api/v1/settings/public"))["data"]
        items=[i for i in config.get("custom_menu_items",[]) if i.get("id")=="sub2-personal"]
        if len(items)!=1 or items[0].get("url")!="md:sub2-personal":
            raise ValueError("missing custom menu in public settings")
        version=config["version"]
        if config.get("backend_mode_enabled"):raise ValueError("user access disabled by backend mode")
        print(host,"HTTP routes OK, Sub2API",version,"UI hashes",*assets)
        if version!="0.2.32":
            print("Version changed. Recheck sign-in, permission preview, grants and key routing.")
        return True
    except Exception as exc:
        print(host,"check failed",str(exc)[:200])
        return False

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("origins",nargs="+",help="https://sub2.example.org with optional port")
    args=parser.parse_args()
    nodes=[s.rstrip("/") for s in args.origins]
    for node in nodes:
        parsed=urlsplit(node)
        if parsed.path or parsed.query or parsed.fragment or parsed.username or not parsed.hostname or not (
          parsed.scheme=="https" or (parsed.scheme=="http" and parsed.hostname=="127.0.0.1")):
            parser.error("supply a site origin, without credentials, query, path or fragment")
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        results=list(pool.map(check,nodes))
    raise SystemExit(0 if all(results) else 1)
