# aobako

Publish a ZIP of static files to a public subdomain. Give each pull request a stable URL or create a temporary link for a prototype directly from your terminal. One Go process handles the dashboard, API and preview traffic.

![Aobako dashboard with four previews and their expiration times](docs/dashboard.png)

## Run locally

Use Go 1.27.3 or later. These Bash commands keep the password out of shell history.

```bash
go build -o aobako .
read -rs -p 'Admin password (10–72 bytes): ' password
export LOCAL_PASSWORD_HASH="$(printf '%s' "$password" | ./aobako hash)"
unset password
export API_TOKEN="$(openssl rand -hex 32)"
./aobako
```

Open [localhost:8080](http://localhost:8080) and sign in as `admin`. The default listener binds all interfaces. Set `LISTEN=127.0.0.1:8080` for local-only use. Chromium resolves `*.localhost` to loopback. Keep the same API token in the shell that will upload files.

| Sign in | Publish a ZIP |
| --- | --- |
| ![Local login and OpenID Connect](docs/login.png) | ![Upload dialog with a seven-day expiry](docs/publish.png) |

## Publish from a terminal or CI

Package the **contents** of your build directory. Include `index.html` at the archive root. The server accepts up to 2,000 entries and 64 MiB each for the compressed and expanded content. It rejects symlinks, duplicate names and unsafe paths.

```bash
BASE_URL=http://localhost:8080
archive=$(mktemp -d)/site.zip
(cd dist && zip -qr "$archive" .)
curl --fail-with-body -H "Authorization: Bearer $API_TOKEN" \
  -H 'Content-Type: application/zip' --data-binary "@$archive" \
  -X PUT "$BASE_URL/api/sites/pr-42?ttl=168h"
```

Open [pr-42.localhost:8080](http://pr-42.localhost:8080). Repeat the PUT after each push. Delete the preview when the PR closes. Keep the token in a trusted publishing job isolated from untrusted PR code.

| Method | Path | Result |
| --- | --- | --- |
| POST | `/api/sites` | Publish with a generated name |
| PUT | `/api/sites/{name}` | Create or replace the entire site. Send `If-None-Match: *` for create-only mode |
| GET | `/api/sites` | List active sites, newest first |
| DELETE | `/api/sites/{name}` | Take a site offline and queue its files for deletion |
| GET | `/healthz` | Public process health check |

Both upload endpoints take a raw ZIP and return JSON with `Name`, `URL`, `Updated`, `Expires`, `Files`, `Bytes` and `Revision`. Names are single lowercase DNS labels of 1–63 characters. Use `?ttl=30m`, `?ttl=24h` or another nonnegative Go duration. Omit TTL or set it to zero to keep a preview indefinitely. The dashboard defaults to seven days. Expired URLs immediately return 404. Cleanup runs every minute. A concurrent upload receives 429 and can be retried.

```bash
curl -fsS -H "Authorization: Bearer $API_TOKEN" "$BASE_URL/api/sites"
curl -fsS -H "Authorization: Bearer $API_TOKEN" -X DELETE "$BASE_URL/api/sites/pr-42"
```

## Configuration

| Environment variable | Purpose |
| --- | --- |
| `BASE_URL` | External dashboard origin without trailing slash. Defaults to `http://localhost:8080` |
| `LISTEN` | HTTP address, default `:8080` |
| `LOCAL_USER`, `LOCAL_PASSWORD_HASH` | One local operator, default username `admin`. Generate the bcrypt hash with `aobako hash` on stdin |
| `API_TOKEN` | Optional shared bearer token. Use a random secret and rotate by restarting |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | OpenID Connect discovery and confidential client credentials |
| `OIDC_EMAILS` | Comma-separated allowlist of verified email addresses |
| `DATA_DIR` | Disk storage, default `data` or `/data` in the container |
| `S3_BUCKET` | Switch to a dedicated, existing, private bucket for metadata and objects |
| `S3_ENDPOINT`, `S3_REGION` | Origin without trailing slash, default `https://s3.amazonaws.com`, and optional region |
| `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `S3_SESSION_TOKEN` | S3 credentials. Session token optional |

Enable local login, OIDC or both. Register `$BASE_URL/auth/callback` with the provider and enable authorization code flow with PKCE and scopes `openid email`. The ID token must include a verified email. Browser sessions last 12 hours and end on restart. All operators share one workspace with full access to every preview.

**Preview files are public.** Use a dedicated domain separate from sensitive applications and domain-wide cookies. Publish trusted static files only. Reusing a hostname also reuses its browser storage. Service worker script requests are blocked. The server resolves directory URLs ending in a slash to `index.html`.

## Kubernetes

Build the image and push to your registry. Replace the example host, image and TLS secret below. Create DNS records for both the dashboard and the wildcard pointing to your ingress controller. The TLS certificate must cover both names. Preserve the Host header and allow ZIP request bodies up to 64 MiB at the proxy.

```bash
image=registry.example.com/aobako:0.1.0
podman build -t "$image" .
podman push "$image"
kubectl create secret generic aobako \
  --from-literal=LOCAL_PASSWORD_HASH="$LOCAL_PASSWORD_HASH" \
  --from-literal=API_TOKEN="$API_TOKEN"
helm upgrade --install aobako ./chart \
  --set image="$image" --set baseURL=https://preview.example.com \
  --set ingress.enabled=true --set ingress.className=nginx \
  --set ingress.tlsSecret=preview-wildcard
```

The [chart defaults](chart/values.yaml) use a retained 5 GiB PVC. For S3, set `storage.s3Bucket`, configure `env.S3_ENDPOINT` and `env.S3_REGION`, and put credentials in the existing Secret. Grant object read, write and delete plus permission to detect missing keys. Add OIDC variables to the same Secret. Restart the Deployment after changing secrets.

Run **one replica per storage location**. The process keeps the catalog in memory and commits it to `aobako.json` after writing each revision. Back up the entire storage location. Changing storage backends does not migrate files. An interrupted upload can leave unreferenced objects. Bucket versioning can retain deleted data according to your lifecycle policy.

## Tests

```bash
go test -race ./...
go vet ./...
helm lint chart --set ingress.enabled=true
podman build -t localhost/aobako:dev .
npm install --no-save --package-lock=false playwright@1.66.1
npx playwright install chromium
tests/kind.sh disk
tests/kind.sh s3
```

The scripts require Bash, Podman, kind, kubectl, Helm, Go, Node.js, Python 3, OpenSSL and curl with SigV4 support. Each creates and removes an isolated kind cluster. The disk test uses local login and a PVC. The S3 test runs MinIO and Dex, signs in through OIDC and uses ports 15556 and 19900 in addition to the dashboard port (18081 by default). Override `PORT`, `MINIO_IMAGE` or the Chromium executable `CHROME` as needed.

Playwright tests upload, JavaScript execution on a subdomain, replacement, search, mobile layout, deletion and logout via port forwarding. Set `SCREENSHOTS=1` on the S3 test to regenerate the README images. The fixture credentials and HTTP issuer are for disposable clusters only.
