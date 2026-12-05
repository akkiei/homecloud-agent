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
| `make build-windows` | Builds `dist/HomeCloud.exe` (no console window, no icon; CI embeds the icon) |
| `make run` | Runs the agent locally with `dev/config.json`, logs to the terminal, without access-token checks or tunnel |

For `make run`, create `dev/config.json` (git-ignored) from
[config.example.json](config.example.json). Shares are added there by hand until the
shared-folder manager page arrives in M8. The agent refuses to serve a share whose folder breaks
the add-folder policy, and logs why.

### Running it end to end locally

1. In `homecloud-web`, fill `.env.local` (see its README) and run `pnpm dev`. Without Upstash
   credentials it keeps state in memory.
2. Sign in at http://localhost:3000, then create a pairing code (Settings → Pair laptop, or
   `POST /api/devices/pair-code`).
3. Pair and start the agent:

```sh
go run ./cmd/homecloud -config dev/config.json -pair-url http://localhost:3000 -pair-code ABCD2345
go run ./cmd/homecloud -config dev/config.json -console
```

The agent starts `cloudflared` (from `bin\cloudflared.exe` next to the exe, `-cloudflared <path>`,
or `PATH`) and sends a heartbeat every 60 s with the tunnel URL. On quit it reports offline.
`-dev-no-auth` turns access-token checks off and never starts the tunnel. `-local-only` skips
`cloudflared` and advertises `http://127.0.0.1:8787` instead, so a local site in a browser on the
same computer can use the agent (development builds of the site accept that address).

API calls need an access token from the web app (`pnpm -s dev-token` prints one). Downloads use
the signed `downloadUrl` from listings. POST bodies must be `application/json`. Requests with a
foreign `Origin` or an unexpected `Host` header are refused, and CORS allows only `webBaseUrl`.

## First run and the setup page

On first start the agent creates `config.json`, then opens `http://127.0.0.1:8787/setup/`
in the browser. That page pairs the laptop with the site and manages shared folders. Later it opens
from the tray icon (**Manage shared folders…**). It answers only on the loopback address, checks
`Origin`, and needs a one-time token that the tray puts in the URL fragment. For local work,
`-print-setup-url` prints that address instead of opening a browser, and `-no-browser` skips it.

Pairing from the page restarts the agent in-process with the new keys. Shared folders change live.

## Releases

Pushing a tag such as `v1.0.0` runs `.github/workflows/release.yml` on `windows-latest`. It embeds
the icon and version (`go-winres`) and builds the exe. It downloads `cloudflared` and an LGPL
`ffmpeg` pinned by SHA-256 in [installer/deps.json](installer/deps.json), compiles
`HomeCloud-Setup-<version>.exe` with Inno Setup and attaches it to a GitHub Release.
`installer-check.yml` builds the same installer without publishing it whenever packaging files
change. If a pinned download disappears upstream, update its URL and SHA-256 in `deps.json`.

The installer is per-user (`%LOCALAPPDATA%\Programs\HomeCloud`, no admin rights) and unsigned, so
SmartScreen warns on first run (*More info → Run anyway*).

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
| `internal/thumbs` | Thumbnail and preview JPEGs (pure Go; HEIC via `ffmpeg`), 2 GB disk cache |
| `internal/upload` | tus uploads (tusd v2), one handler per share, temp files on the share's drive |
| `internal/setup` | Local setup and shared-folder page (`/setup`, loopback only, token required) |
| `internal/tray` | Windows tray icon and menu |
| `internal/power` | Keep-awake during transfers, sleep and resume events |
| `internal/desktop` | Open links and folders, folder picker, start at sign-in, single instance |
| `internal/tunnel` | Runs `cloudflared`, reads the public URL, restarts with backoff |
| `internal/webapi` | Pairing, heartbeat and offline calls to the web app |
| `internal/server` | HTTP routes, Host/Origin guards, error codes, auth hook |
| `internal/audit` | `audit.log`: who changed what, with token id and client IP |
| `internal/logging` | Rotating JSON log in `%LOCALAPPDATA%\HomeCloud\logs` |

## Where the agent keeps files

| What | Windows | macOS (dev) |
| --- | --- | --- |
| Config | `%APPDATA%\HomeCloud\config.json` | `~/Library/Application Support/HomeCloud/config.json` |
| Secrets | `%APPDATA%\HomeCloud\secrets.dat` (DPAPI) | next to the config file, not encrypted |
| Logs | `%LOCALAPPDATA%\HomeCloud\logs\agent.log` | `~/Library/Caches/HomeCloud/logs/agent.log` |
| Thumbnails | `%LOCALAPPDATA%\HomeCloud\thumbs\` | `~/Library/Caches/HomeCloud/thumbs/` |
