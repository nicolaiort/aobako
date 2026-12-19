"""Publish public static previews to aobako with Python's standard library."""
import argparse
import http.client
import io
import json
import os
from pathlib import Path
import re
import sys
from urllib.parse import urlencode, urlsplit
import zipfile

API = "/api/sites"
LIMIT = 64 * 1024 * 1024
LABEL = re.compile(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?")


def origin():
    base = urlsplit(os.getenv("AOBAKO_URL", ""))
    if (not base.hostname or base.username is not None or base.path not in ("", "/")
            or base.query or base.fragment or base.port == 0
            or not re.fullmatch(r"[a-zA-Z0-9.-]+(?::[0-9]+)?", base.netloc)
            or not (base.scheme == "https" or
                    (base.scheme == "http" and base.hostname == "localhost"))):
        raise SystemExit("Set AOBAKO_URL to the HTTPS dashboard origin or http://localhost:8080")
    return base


def connection(base, timeout):
    client = http.client.HTTPSConnection if base.scheme == "https" else http.client.HTTPConnection
    return client(base.netloc, timeout=timeout)


def token():
    value = os.getenv("AOBAKO_TOKEN")
    if not value:
        raise SystemExit("Set AOBAKO_TOKEN to a workspace deployment token")
    if not re.fullmatch(r"[!-~]+", value):
        raise SystemExit("Invalid token format")
    return value


def request(method, path, body=None, create_only=False):
    headers = {"Authorization": "Bearer " + token()}
    if body is not None:
        headers["Content-Type"] = "application/zip"
    if create_only:
        headers["If-None-Match"] = "*"
    conn = connection(origin(), timeout=100)
    try:
        conn.request(method, path, body, headers)
        res = conn.getresponse()
        if res.status == 204:
            return
        if res.status != 200:
            hint = {401: "Check workspace token", 403: "Permission denied",
                    412: "Name already taken", 429: "Another upload is running"}
            raise SystemExit(f"API HTTP {res.status}: {hint.get(res.status, res.reason)}")
        return json.load(res)
    finally:
        conn.close()


def package(source):
    if source.is_symlink():
        raise SystemExit("Refusing a symbolic link")
    if source.is_file() and source.suffix.lower() in (".html", ".htm"):
        files = {"index.html": source}
    elif source.is_dir():
        files = {}
        for folder, dirs, names in os.walk(source, onerror=fail):
            for name in dirs + names:
                item = Path(folder) / name
                if (item.is_symlink() or name.startswith(".") or name == "node_modules"
                        or name.lower().endswith((".key", ".pem", ".env", ".map", ".p12"))
                        or (name in names and not item.is_file())):
                    raise SystemExit(f"Stage only public assets. Excluded path: {item}")
            for name in names:
                item = Path(folder) / name
                files[item.relative_to(source).as_posix()] = item
    else:
        raise SystemExit("Expected a static build directory or HTML file")
    if "index.html" not in files:
        raise SystemExit("Missing index.html at the root")
    if len(files) > 2000 or sum(f.stat().st_size for f in files.values()) > LIMIT:
        raise SystemExit("Site exceeds 2000 files or 64 MiB")
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, item in sorted(files.items()):
            archive.write(item, name)
    if out.tell() > LIMIT:
        raise SystemExit("ZIP exceeds 64 MiB")
    return out.getvalue(), sorted(files)


def matches_index(served, original):
    """Allow only the server's marked footer insertion in the original file."""
    if served == original:
        return True
    start = b"<!--aobako:footer--><footer data-aobako-footer"
    end = b"</footer><!--/aobako:footer-->"
    if served.count(start) != 1 or served.count(end) != 1:
        return False
    before, _, tail = served.partition(start)
    _, marker, after = tail.partition(end)
    return bool(marker) and before + after == original


def verify(site, data):
    url = urlsplit(site["URL"])
    base = origin()
    label, _, domain = url.netloc.partition(".")
    if (url.scheme != base.scheme or domain.lower() != base.netloc.lower()
            or not LABEL.fullmatch(label) or url.path not in ("", "/")
            or url.query or url.fragment):
        raise SystemExit("Unexpected preview URL")
    conn = connection(url, timeout=20)
    try:
        conn.request("GET", "/")
        response = conn.getresponse()
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            if response.status != 200 or not matches_index(
                    response.read(LIMIT + 128 * 1024), archive.read("index.html")):
                raise SystemExit("Published, but homepage verification failed")
    finally:
        conn.close()


def fail(error):
    raise SystemExit(f"Aobako request or file error: {error}") from None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    publish = commands.add_parser("publish")
    publish.add_argument("source", type=Path)
    publish.add_argument("--name")
    publish.add_argument("--ttl", default="168h")
    publish.add_argument("--replace", action="store_true")
    publish.add_argument("--dry-run", action="store_true")
    commands.add_parser("list")
    commands.add_parser("delete").add_argument("name")
    args = parser.parse_args()
    if args.command == "list":
        print(json.dumps(request("GET", API), indent=2))
        return
    if args.name is not None and not LABEL.fullmatch(args.name):
        parser.error("Use a lowercase DNS label")
    if args.command == "delete":
        request("DELETE", API + "/" + args.name)
        print("Deleted", args.name)
        return
    if args.replace and not args.name:
        parser.error("--replace requires --name")
    data, names = package(args.source)
    if args.dry_run:
        print(json.dumps({"files": names, "zipBytes": len(data), "ttl": args.ttl}, indent=2))
        return
    path = API + ("/" + args.name if args.name else "")
    site = request("PUT" if args.name else "POST", path + "?" + urlencode({"ttl": args.ttl}),
                   data, bool(args.name and not args.replace))
    print(json.dumps(site, indent=2), flush=True)
    verify(site, data)
    print("Verified public index.html", file=sys.stderr)


if __name__ == "__main__":
    try:
        main()
    except (OSError, http.client.HTTPException, ValueError) as error:
        fail(error)
