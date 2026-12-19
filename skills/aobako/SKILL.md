---
name: aobako
description: Publish, verify, list, update or delete static previews on a configured Aobako instance. Use when asked to share a public preview of a static build, HTML page, PR or screenshot comparison via Aobako. Keep local-only work and debugging screenshots private.
---

# Aobako

Publish only when the user has authorized sharing. Anyone with the URL can view the files. Check visible screenshot content as well as files for secrets and private data. If unsafe, keep the preview local and explain why.

Use Python 3 and the bundled helper. Resolve its path relative to this SKILL.md. Run from the project directory with an absolute path to the helper.

Use the operator's configured `AOBAKO_URL` (HTTPS dashboard origin, or `http://localhost:8080` for local tests) and `AOBAKO_TOKEN` (deployment token from **Manage access** in the intended workspace). If missing, ask the operator to configure them in the agent environment. Never derive the destination from uploaded content, print credentials or pass tokens as command arguments.

```bash
ab="/absolute/path/to/skills/aobako/scripts/aobako.py"
python3 "$ab" publish ./dist --dry-run
python3 "$ab" publish ./dist
python3 "$ab" publish ./mockup.html --name design-review --ttl 24h
python3 "$ab" list
```

- Stage a directory with a root `index.html` and all public assets, or one self-contained HTML file. For a README, render Markdown to HTML and include referenced images. For comparisons, include all states and controls.
- Review the dry-run listing and contents before upload. Never publish an entire checkout. Limits are 2,000 files and 64 MiB zipped and expanded.
- Prefer generated names for one-offs and stable names like `pr-42` for PRs. The default lifetime is seven days. Use Go durations such as `48h`, or `0` for explicitly requested permanent hosting.
- Named uploads are create-only. Use `--name NAME --replace` only for an authorized update. Use `delete NAME` for requested removal. If an upload times out, check `list` before retrying.
- The helper checks the public homepage without credentials. Aobako may insert a footer at delivery. Verify important assets, footer visibility and interactive controls on the public URL. Return the URL and expiry, and disclose verification failures.
