"""Exercise both pods directly, preserving the external Host and Origin."""
import concurrent.futures
import http.client
import io
import json
import os
import urllib.parse
import zipfile

base = os.environ["BASE_URL"]
host = urllib.parse.urlsplit(base).netloc
a, b = 19081, 19082
sites = "/api/sites"
spaces = "/api/workspaces"


def request(port, path, cookie="", method="GET", body=b"", status=200, **extra):
    conn = http.client.HTTPConnection("localhost", port, timeout=10)
    headers = {"Host": host, "Origin": base, "Cookie": cookie, "X-Aobako": "1", **extra}
    conn.request(method, path, body, headers)
    res = conn.getresponse()
    data = res.read()
    conn.close()
    assert res.status == status, (path, status, res.status, data[:150])
    if path == "/auth/login":
        return res.getheader("Set-Cookie").split(";")[0]
    return json.loads(data) if status == 200 and path.startswith("/api") else data


def login(name):
    body = urllib.parse.urlencode(dict(user=name, password=os.environ["TEST_PASSWORD"]))
    return request(a, "/auth/login", "", "POST", body, 303,
                   **{"Content-Type": "application/x-www-form-urlencoded"})


def manage(user, action, value, status=200, workspace=""):
    return request(a, spaces, user, "POST", json.dumps(dict(
        Action=action, Value=value, ID=workspace)), status)


owner, user = login("admin"), login("alex")
private = request(b, spaces, owner)[0]["ID"]
team = manage(owner, "create", "Web")["ID"]
scope = {"X-Workspace": team}
data = io.BytesIO()
with zipfile.ZipFile(data, "w") as archive:
    archive.writestr("index.html", "shared")
upload = data.getvalue()
path = sites + "/same"
for ws in (private, team):
    for method in ("PUT", "DELETE", "GET"):
        request(b, sites if method == "GET" else path, user, method, upload, 403,
                **{"X-Workspace": ws})
manage(owner, "add", "local:alex", workspace=team)
manage(user, "issue", "denied", 403, team)
manage(user, "remove", "local:admin", 403, team)
# Exactly one conditional publish can succeed across replicas.
def create(port):
    try:
        request(port, path, user, "PUT", upload, **scope, **{"If-None-Match": "*"})
        return 200
    except AssertionError as err:
        return err.args[0][2]


with concurrent.futures.ThreadPoolExecutor(2) as pool:
    assert sorted(pool.map(create, [a, b])) == [200, 412]
    def publish(port):
        return request(port, sites + "/pod-" + str(port), user, "PUT", upload, **scope)
    list(pool.map(publish, [a, b]))
assert len(request(a, sites, owner, **scope)) == 3
shared = request(b, path, user, "PUT", upload, **scope)
own = request(a, path, user, "PUT", upload)
assert own["URL"] != shared["URL"]
assert request(a, "/", Host=urllib.parse.urlsplit(shared["URL"]).netloc) == b"shared"
secret = manage(owner, "issue", "CI", workspace=team)["Secret"]
auth = {"Authorization": "Bearer " + secret}
request(b, path, "", "PUT", upload, **auth)
request(b, path, "", "DELETE", status=403, **auth, **{"X-Workspace": private})
token_id = next(x for x in request(b, spaces, owner) if x["ID"] == team)["Tokens"][0]["ID"]
manage(owner, "revoke", token_id, workspace=team)
request(b, sites, status=401, **auth)
manage(owner, "remove", "local:alex", workspace=team)
request(b, path, user, "PUT", upload, 403, **scope)
request(b, path, user, "DELETE", status=403, **scope)
request(a, "/auth/logout", user, "POST", status=303)
request(b, sites, user, status=401)
print("PASS cross-pod sessions, concurrent writes, conditional PUT, namespaces and revocation")
