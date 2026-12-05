# homecloud-agent

The HomeCloud laptop agent: one Windows exe that serves the folders you choose to share on
`127.0.0.1:8787`. A Cloudflare tunnel (added in M3) is the only way in from outside. The web app
lives in the separate `homecloud-web` repo. The full design is in [docs/plan.md](docs/plan.md).

## Requirements

- Go: the toolchain is pinned in `go.mod` (Go 1.26 language, toolchain 1.27.4). Homebrew's Go
  defaults to `GOTOOLCHAIN=local`. The `Makefile` sets `GOTOOLCHAIN=auto`, so Go downloads the
  pinned toolchain into its module cache. For plain `go` commands, run
  `export GOTOOLCHAIN=auto` or upgrade Go.
- Windows-only behaviour (junctions, DPAPI, tray, power events) is tested in CI on
  `windows-latest` and on the laptop.

## Commands

| Command | Does |
| --- | --- |
| `make check` | gofmt check, `go vet` for the host and Windows, all tests |
| `make test` | Tests only |
| `make build-windows` | Builds `dist/HomeCloud.exe` (no console window) |
| `make run` | Runs the agent locally with `dev/config.json`, logs to the terminal, without access-token checks |

For `make run`, create `dev/config.json` (git-ignored) from
[config.example.json](config.example.json). Shares are added there by hand until the
shared-folder manager page arrives in M8. The agent refuses to serve a share whose folder breaks
the add-folder policy, and logs why.

### Trying the file API locally

API calls need an access token from the web app. Downloads use the signed `downloadUrl` that
listings return. The file API is mounted only when the agent can check tokens, or when
`-dev-no-auth` turns token checks off (`make run` does). Without either, only `/api/v1/health`
answers.

**With real tokens** (same flow as production, until pairing lands in M4):

1. In `homecloud-web`, run `pnpm setup-secrets`. Put `AGENT_SIGNING_KEY`, `SESSION_SECRET` and
   `APP_BASE_URL=http://localhost:3000` in `.env.local`.
2. Here, run `go run ./cmd/homecloud -config dev/config.json -import-web-public-key <AGENT_PUBLIC_KEY>`.
   Set `"webBaseUrl": "http://localhost:3000"` in `dev/config.json`.
3. Start the agent without `-dev-no-auth` and call it with a token from `pnpm -s dev-token`:

```sh
TOKEN=$(cd ../homecloud-web && pnpm -s dev-token)
curl -s -H "Authorization: Bearer $TOKEN" 'http://127.0.0.1:8787/api/v1/files?path=/photos'
curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"path":"/photos/New"}' http://127.0.0.1:8787/api/v1/folders
curl -s "http://127.0.0.1:8787<downloadUrl from the listing>"
```

POST bodies must be `application/json`. Requests with a foreign `Origin` or an unexpected `Host`
header are refused. CORS allows only `webBaseUrl`.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/homecloud` | Entry point: config, logging, HTTP server, graceful shutdown |
| `internal/pathguard` | Maps client paths to disk paths and blocks any escape from a share root |
| `internal/shares` | Share list, add-folder policy, live registry |
| `internal/config` | `config.json` load, validate, atomic save |
| `internal/files` | List, stat, mkdir, move (never overwrites), trash/restore/purge, download |
| `internal/auth` | EdDSA access-token check, HMAC signed URLs, middleware |
| `internal/secrets` | `secrets.dat`, encrypted with DPAPI on Windows |
| `internal/server` | HTTP routes, Host/Origin guards, error codes, auth hook |
| `internal/logging` | Rotating JSON log in `%LOCALAPPDATA%\HomeCloud\logs` |

## Where the agent keeps files

| What | Windows | macOS (dev) |
| --- | --- | --- |
| Config | `%APPDATA%\HomeCloud\config.json` | `~/Library/Application Support/HomeCloud/config.json` |
| Secrets | `%APPDATA%\HomeCloud\secrets.dat` (DPAPI) | next to the config file, not encrypted |
| Logs | `%LOCALAPPDATA%\HomeCloud\logs\agent.log` | `~/Library/Caches/HomeCloud/logs/agent.log` |
