# aobako

Publish a ZIP of static files to a public subdomain. Give each pull request a stable URL or create a temporary link for a prototype directly from your terminal. One Go process handles the dashboard, API and preview traffic.

![Aobako dashboard with four previews and their expiration times](docs/dashboard.png)

**Why aobako?** The name combines Aoi Miyamori from *SHIROBAKO* with the idea of a preview copy shared before release.

**And as a general disclosure:** This project was implemented using AI (GPT 6.3 Astra to be precise) based on a human created draft by me (i implemented the first backend and created UI sketches).
I created this because I needed something like it for sharing drafts and previews, if anyone else needs something simmilar: Have fun using it and I am open to improvement ideas/PRs.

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

## Workspaces and access

Each account starts in a personal workspace. Select **New team** to create a shared workspace, then **Manage access** to add existing accounts by ID (for example `local:alex` or `oidc:alex@example.org`). The creator owns the team. Members can list, upload, replace and delete team previews. Only the owner can change membership and manage deployment tokens.

Give a preview an optional **Display name** when publishing or use the pencil beside its title later. Search matches both the display name and the subdomain. Clearing the name restores the subdomain as the title. Display names are workspace metadata and do not change the public URL. Uploads preserve the name unless you pass `?displayName=...`.

Choose **Move to workspace** on a preview to transfer it to another workspace you belong to. The button appears when you have at least two workspaces. Check the new public URL before confirming. The old link stops working and the destination workspace gains control of the preview. Files, expiration and footer are preserved. If the subdomain is taken, choose a different one in the dialog.

![Team membership and deployment tokens](docs/team.png)

Generate a token in the intended workspace and copy it immediately. Only its hash is stored. Each token operates on one workspace, including when you omit the workspace header. Removing a member revokes their session access to that workspace on the next request. Revoke any shared CI credentials separately. Preview **links remain public**.

The initial operator retains the original URLs such as `pr-42.preview.example.com`. Other workspaces receive a unique prefix within the same DNS label, for example `t…--pr-42.preview.example.com`. Use the URL returned by the API. Names can be reused across workspaces. The prefix counts toward the 63-character DNS limit. Labels matching `^[ut][a-z0-9]+--` are reserved for namespaces.

Browser sessions use `GET /api/workspaces` to discover accessible IDs and `X-Workspace` to select one for site operations. The default is personal. Session writes require `X-Aobako: 1`. The dashboard uses `POST /api/workspaces` with JSON fields `Action`, `ID` and `Value`. Actions are `create` (team name, omit ID), `add` or `remove` (account ID), `issue` (token name) and `revoke` (token ID). These operations require a signed-in user.

## Agent skill

The [Aobako skill](skills/aobako/SKILL.md) lets agents publish and verify previews, list sites, replace builds and remove previews. It includes a Python 3 helper with no third-party dependencies.

Install the [complete skill directory](skills/aobako) in your agent’s skills folder. For example, from this checkout:

```bash
mkdir -p ~/.agents/skills
cp -R -n skills/aobako ~/.agents/skills/
```

Set `AOBAKO_URL` to your dashboard origin (for example `https://preview.example.com`) and supply `AOBAKO_TOKEN` through your agent’s secret environment. Create the deployment token under **Manage access** in the target workspace. Restart your agent and try “Use $aobako to publish ./dist for 24 hours and verify the link.” Preview URLs are public.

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
| POST | `/api/sites/{name}/move` | Session only. Send JSON with destination `Workspace`, new `Name` and current `Revision`. Returns the moved site, 409 for a name conflict or 412 for a changed revision |
| PUT | `/api/sites/{name}/display-name` | Send a single line of UTF-8 text (up to 80 characters) or an empty body to clear the display name |
| PUT | `/api/sites/{name}/expiry?ttl=24h` | Reset expiration from now for an active preview. Set `ttl=0` to remove expiration |
| PUT | `/api/sites/{name}/footer` | Send raw Markdown to replace the project footer or an empty body to restore the default |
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
| `FOOTER_MARKDOWN` | Optional [shared footer](#footers) for the login page, dashboard and previews |
| `LISTEN` | HTTP address, default `:8080` |
| `LOCAL_USER`, `LOCAL_PASSWORD_HASH` | Local operator, default username `admin`. Generate the bcrypt hash with `aobako hash` on stdin |
| `API_TOKEN` | Optional bootstrap token scoped to the initial owner’s personal workspace. Prefer revocable workspace tokens |
| `LOCAL_USERS` | Additional local accounts as a JSON object mapping usernames to bcrypt hashes |
| `INITIAL_OWNER` | Initial owner of existing previews, defaults to `local:<LOCAL_USER>`. Set explicitly for OIDC-only setups before first use |
| `DATABASE_URL` | PostgreSQL DSN for shared metadata, required with multiple replicas |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | OpenID Connect discovery and confidential client credentials |
| `OIDC_EMAILS` | Comma-separated allowlist of verified email addresses |
| `DATA_DIR` | Disk storage, default `data` or `/data` in the container |
| `S3_BUCKET` | Switch to a dedicated, existing, private bucket for metadata and objects |
| `S3_ENDPOINT`, `S3_REGION` | Origin without trailing slash, default `https://s3.amazonaws.com`, and optional region |
| `S3_ACCESS_KEY`, `S3_SECRET_KEY`, `S3_SESSION_TOKEN` | S3 credentials. Session token optional |

Enable local login, OIDC or both. Register `$BASE_URL/auth/callback` with the provider and enable authorization code flow with PKCE and scopes `openid email`. The ID token must include a verified email. Browser sessions last 12 hours and are shared across replicas. Account IDs use the local username or lowercased verified OIDC email. Reassigning an identifier transfers its workspace access. Keep the trusted issuer and account assignments stable.

**Preview files are public.** Use a dedicated domain separate from sensitive applications and domain-wide cookies. Publish trusted static files only. Reusing a hostname also reuses its browser storage. Service worker script requests are blocked. The server resolves directory URLs ending in a slash to `index.html`.

## Footers

Set `FOOTER_MARKDOWN` on all replicas. For example, use these Helm values:

```yaml
env:
  FOOTER_MARKDOWN: "[Imprint](https://example.org/imprint/) · [Privacy](https://example.org/privacy/)"
```

The footer is inserted when serving each `.html` or `.htm` file, including existing previews. Stored files stay unchanged. Without a configured footer, pages are served as uploaded. Check the result on sites that replace the page body or constrain scrolling. You can style the injected element with `footer[data-aobako-footer]`.

Choose **Edit footer** on a project to replace the entire default, including its links. The override survives uploads to the active site. Choose **Use default** and save to inherit future changes again. The API accepts UTF-8 text up to 4096 bytes with emphasis, inline code and absolute HTTP(S) or mailto links. Raw HTML and images are rejected.

```bash
curl -fsS -X PUT -H "Authorization: Bearer $API_TOKEN" \
  --data-binary '[Project information](https://example.org/about/)' \
  "$BASE_URL/api/sites/pr-42/footer"
```

## Pull request checks

[PR checks](.github/workflows/checks.yml) run Go formatting checks, tests and vet, lint the Helm chart, render two-replica deployments with RWX and S3 storage, and check shell, JavaScript and Python syntax. The full [kind tests](#tests) remain separate.

## Dependency updates

[Renovate](renovate.json) opens pull requests for Go modules, container images, GitHub Actions and the Playwright version in the test instructions. Renovate pins GitHub Actions and Dockerfile images by digest. It automatically rebases and merges digest pins, digest refreshes and patch updates on a subsequent run after checks pass. Minor and major updates require manual review. The [workflow](.github/workflows/renovate.yml) runs at 04:00 UTC every weekday and can also be started manually.

To run it in a fork, install a GitHub App with write access to contents, issues, pull requests and workflows. Configure the Actions secrets `RENOVATE_APP_CLIENT_ID` and `RENOVATE_APP_PRIVATE_KEY`. The app token is scoped to the current repository.

## Releases

A stable Git tag such as `v1.2.3` or `1.2.3` triggers the [release workflow](.github/workflows/release.yml). Published GitHub Releases also trigger it, including prerelease versions such as `v1.2.3-rc.1`. Existing artifacts are skipped. The workflow uses the repository token with package write permission.

- Container for Linux amd64 and arm64: `ghcr.io/<owner>/aobako:1.2.3`
- Helm OCI chart with the matching image: `oci://ghcr.io/<owner>/charts/aobako`

Replace `<owner>` with the lowercase GitHub owner. Create the Secret as described below, then install the packaged chart with `helm upgrade --install aobako oci://ghcr.io/<owner>/charts/aobako --version 1.2.3 -f values.yaml`.

## Kubernetes

Build the image and push to your registry. Replace the example host, image and TLS secret below. Create DNS records for both the dashboard and the wildcard pointing to your ingress controller. The TLS certificate must cover both names. Preserve the Host header and allow ZIP request bodies up to 64 MiB at the proxy.

```bash
image=registry.example.com/aobako:0.5.0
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

### Multiple replicas

Set `replicaCount: 2` or higher and add `DATABASE_URL` to the existing Secret. Use a dedicated PostgreSQL database with permission to create the catalog table. Use identical configuration and the same object storage on every pod. Choose a shared S3 bucket or a shared PVC with `storage.accessMode: ReadWriteMany`. The chart rejects multiple replicas on a ReadWriteOnce volume. No sticky sessions are needed.

```yaml
replicaCount: 2
baseURL: https://preview.example.com
storage:
  s3Bucket: aobako-previews
env:
  S3_REGION: eu-central-1
```

Without PostgreSQL, run a single process. It saves the catalog as `aobako.json` alongside the objects. With PostgreSQL, reads use current committed state and updates serialize on one catalog row. This favors small installations. Blob uploads happen outside the transaction and the server checks permissions again at publication.

**Upgrade from the original shared workspace** by backing up the store and stopping all old pods first. Set `INITIAL_OWNER` before the first start. The initial operator receives all old sites. Rotate any previously shared `API_TOKEN`. When PostgreSQL starts with an empty catalog it imports the existing index once. Verify the migration before scaling up. PostgreSQL then owns the metadata. Never fall back to the stale file or run both modes against the same objects. Back up the database together with the object store. Interrupted uploads can leave unreferenced objects. Bucket versioning can retain deleted data according to your lifecycle policy.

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

The scripts require Bash, Podman, kind, kubectl, Helm, Go, Node.js, Python 3, OpenSSL and curl with SigV4 support. Each creates and removes an isolated kind cluster. The disk test uses local login and a PVC. The S3 test runs two replicas with PostgreSQL, RustFS and Dex, signs in through OIDC and checks concurrent writes, access controls and revocation across both pods. It uses ports 15556, 19081, 19082 and 19900 in addition to the dashboard port (18081 by default). Override `PORT`, `RUSTFS_IMAGE` or the Chromium executable `CHROME` as needed.

Playwright tests upload, JavaScript execution on a subdomain, replacement, search, mobile layout, deletion and logout via port forwarding. Set `SCREENSHOTS=1` on the S3 test to regenerate the README images. The fixture credentials and HTTP issuer are for disposable clusters only.

## License

Aobako is licensed under the [Apache License, Version 2.0](LICENSE). Copyright © 2026 Nicolai Ort.
