# Pository in Go

A port of the server (`src/`), the MCP tool (`mcp-action-workflow/`) and
`scripts/backfill-metadata.mjs`. The goal of this first step is parity: the same
responses and the same bytes on disk, old bugs included. The TypeScript stays,
and the Debian packages still ship it.

| Command | Replaces |
|---------|----------|
| `pository [config.yaml]` | `node --import=tsx src/index.ts [config.yaml]` |
| `pository-mcp` | `mcp-action-workflow/src/index.ts` |
| `pository-backfill [dataRoot]` | `node scripts/backfill-metadata.mjs [dataRoot]` |

It reads the same `config.yaml`, environment variables, data root, `api-keys.json`
(existing argon2 hashes keep working) and `oidc-overrides.json`, so it can be
pointed at an existing installation, and Node can take over again afterwards.
`dpkg-deb` is still needed at run time. Dependencies: `golang.org/x/crypto`
(argon2) and `go.yaml.in/yaml/v3`.

## Build

```bash
go/build.sh            # linux amd64, arm64 and armv7, static, into go/dist/
```

## Serving the dashboard (opt-in)

```bash
cd frontend && POSITORY_STATIC_EXPORT=1 npm run build     # writes frontend/out/
```

Then set `frontendDir: /path/to/out` in `config.yaml`, or `POSITORY_FRONTEND_DIR`.
The dashboard and the API share one origin, so no CORS setup is needed. Without
the setting nothing changes, and `npm run build` without the variable builds what
`pository-frontend` has always run on its own port.

## Tests

```bash
cd go && go test ./...

# From the repository root, after `npm ci` (and in mcp-action-workflow/):
node go/parity/parity.mjs                  # Node against Go, same requests
PARITY_GOARCH=arm64 node go/parity/parity.mjs   # or arm; needs qemu-user-static
node go/parity/apt.mjs                     # real apt-get against both; needs root

# The existing HTTP tests against the Go binary:
cd go && go build -o dist/pository ./cmd/pository && cd ..
POSITORY_SERVER_BIN=$PWD/go/dist/pository \
  node --import=tsx --test tests/integration.test.ts tests/features.test.ts
```

## Where Go differs on purpose, or cannot match

1. Uploads, deletes and prunes are serialised. Node runs them concurrently, so it
   can decide the overwrite policy on stale data.
2. Backfill runs `dpkg` directly, not through a shell.
3. Some malformed packages that Node handles badly are rejected, and
   `control.tar` may expand to at most 128 MiB.
4. A malformed percent escape (`%zz`) gets Go's plain-text 400, not Fastify's
   JSON 400, and is not logged or counted.
5. Non-ASCII bytes in an apt pool filename: Node garbles `é` in
   `Content-Disposition`, answers `HEAD` with 500 and drops the connection for
   characters above U+00FF or NUL. Go echoes `é`, and answers the rest with a
   JSON 500.
6. `Packages.gz` compresses to different bytes; the content is identical.
7. A 204 preflight has no `Content-Length: 0`; `Keep-Alive` headers are not sent.
8. Error text for filesystem failures, corrupt JSON files and unreachable JWKS
   comes from Go.
9. A hand-written `argon2d` hash in `api-keys.json` would not verify (Pository
   only writes argon2id).
10. The version in `/api/v1/info` is compiled in; a test compares it with
    `package.json`.

## Old bugs, copied as they are

Bugs with security consequences are left out on purpose: this repository is
public and the Node server is in use. They were given to the owner directly.

Each was reproduced against the Node server unless marked otherwise.

1. `DELETE /api/v1/packages/…/%2e/%2e` (admin) removes a whole directory tree:
   dot segments sanitise to nothing and drop out of the path.
2. `Release` lists only architectures that have their own packages, plus `amd64`.
   An armhf host using a repository with no armhf build cannot even install its
   `all` packages (confirmed with `apt-get`).
3. Pool filenames over 100 characters are a 404 (Fastify's parameter limit), so
   apt cannot download packages with long names or versions.
4. `package.deb` is rewritten in place: a download during a re-upload of the same
   version is cut short. `index.json` and `api-keys.json` are not written
   atomically either (from reading the code).
5. If `api-keys.json` cannot be written, every stored key is rejected with 401,
   because saving `lastUsed` fails (from reading the code).
6. CORS preflight allows only `GET,HEAD,POST`, so a dashboard on another origin
   (the `pository-frontend` port) cannot delete or edit.
7. SSO names with non-ASCII characters are mis-decoded.
8. The backfill script copies the fields that follow `Description` into the
   description.
9. MCP `tools/call` without `arguments` is an error.
10. Node can lose its last log lines at shutdown.
11. Uploads over the size limit, and requests that are not multipart, answer 500
    rather than 413 or 415.

## Not covered

- No run on real ARM hardware: the ARM builds were tested under QEMU only. Go's
  argon2 has no ARM assembly, and every request with a stored API key pays for one
  verification, so measure that on the target device. On amd64 it is 66 ms
  against 54 ms in Node.
- No production data, real GitHub OIDC tokens (a local fake JWKS stood in), nginx
  or Authelia.
- TLS is only checked with `/healthz`.
- No long-running or load test.
- Debian packaging, the systemd units and CI are unchanged; CI does not build or
  test the Go code.
