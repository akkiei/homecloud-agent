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
| `make run` | Runs the agent locally with `dev/config.json` and logs to the terminal |

For `make run`, create `dev/config.json` (git-ignored) from
[config.example.json](config.example.json). A minimal local config is `{}`.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/homecloud` | Entry point: config, logging, HTTP server, graceful shutdown |
| `internal/pathguard` | Maps client paths to disk paths and blocks any escape from a share root |
| `internal/shares` | Share list, add-folder policy, live registry |
| `internal/config` | `config.json` load, validate, atomic save |
| `internal/server` | HTTP routes (`/api/v1/health` so far) |
| `internal/logging` | Rotating JSON log in `%LOCALAPPDATA%\HomeCloud\logs` |

## Where the agent keeps files

| What | Windows | macOS (dev) |
| --- | --- | --- |
| Config | `%APPDATA%\HomeCloud\config.json` | `~/Library/Application Support/HomeCloud/config.json` |
| Logs | `%LOCALAPPDATA%\HomeCloud\logs\agent.log` | `~/Library/Caches/HomeCloud/logs/agent.log` |
