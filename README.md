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
| `make run` | Runs the agent locally with `dev/config.json`, logs to the terminal, file API on without auth |

For `make run`, create `dev/config.json` (git-ignored) from
[config.example.json](config.example.json). Shares are added there by hand until the
shared-folder manager page arrives in M8. The agent refuses to serve a share whose folder breaks
the add-folder policy, and logs why.

### Trying the file API locally

Until M2 adds token and signed-URL checks, the file API is only mounted with `-dev-no-auth`
(`make run` sets it). Without that flag only `/api/v1/health` answers. Examples:

```sh
curl -s 'http://127.0.0.1:8787/api/v1/files?path=/photos'
curl -s -X POST -H 'Content-Type: application/json' -d '{"path":"/photos/New"}' http://127.0.0.1:8787/api/v1/folders
curl -s -H 'Range: bytes=0-99' 'http://127.0.0.1:8787/api/v1/dl?path=/photos/a.jpg'
```

POST bodies must be `application/json`. Requests with a foreign `Origin` or an unexpected `Host`
header are refused.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/homecloud` | Entry point: config, logging, HTTP server, graceful shutdown |
| `internal/pathguard` | Maps client paths to disk paths and blocks any escape from a share root |
| `internal/shares` | Share list, add-folder policy, live registry |
| `internal/config` | `config.json` load, validate, atomic save |
| `internal/files` | List, stat, mkdir, move (never overwrites), trash/restore/purge, download |
| `internal/server` | HTTP routes, Host/Origin guards, error codes, auth hook |
| `internal/logging` | Rotating JSON log in `%LOCALAPPDATA%\HomeCloud\logs` |

## Where the agent keeps files

| What | Windows | macOS (dev) |
| --- | --- | --- |
| Config | `%APPDATA%\HomeCloud\config.json` | `~/Library/Application Support/HomeCloud/config.json` |
| Logs | `%LOCALAPPDATA%\HomeCloud\logs\agent.log` | `~/Library/Caches/HomeCloud/logs/agent.log` |
