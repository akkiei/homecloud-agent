# Personal Cloud Storage — V1 Implementation Plan

Dec 4, 2026 · Akash Shukla. Revised Dec 5, 2026 (see [Revision log](#revision-log)).

This file is kept in sync in both repos (`homecloud-agent` and `homecloud-web`).

## Overview

V1 of **HomeCloud** is a mobile-friendly website on Vercel that lets you, once you log in, browse, upload and download files in the folders you choose to share on your Windows ThinkPad whenever the laptop is on. When the laptop is off, the site still loads and says so. On the laptop side there is one tray app you double-click. There is no Docker and no open ports, and the base version costs nothing.

**V1 goals**

- Public web UI on Vercel, protected by login, usable on phone and desktop
- Online / Offline status that is accurate within about a minute, and instant on a normal quit
- Several shared folders, each added by its full path in the agent, each optionally read-only
- Browse folders, view photo thumbnails, preview images and PDFs
- Resumable uploads of any size from phone or desktop
- Downloads with resume support, including a whole folder as a zip
- Create folders, rename, move, and delete to a trash folder
- Laptop side: one installer, one tray icon, a guided first-run setup

**Not in V1:** media streaming and transcoding (V2), multiple users, public share links, sync clients, search across file contents, managing shared folders from the website, moving files between shares.

**Key choices**

| Decision | Choice | Why |
| --- | --- | --- |
| Laptop runtime | Native Go exe with a tray icon | Starts in under a second, uses little RAM, no Docker Desktop |
| Reaching the laptop | Cloudflare Tunnel, started by the agent | Works behind CGNAT; nothing exposed on your router |
| Stable address | Agent reports its tunnel URL to Vercel | Free quick tunnels change URL on every start |
| UI hosting | Next.js on Vercel Hobby | The UI stays up when the laptop is off |
| Status store | Upstash Redis (free tier) | A key with a time limit expires on its own, which marks the laptop offline |
| File traffic | Browser ↔ tunnel ↔ laptop, never through Vercel | Keeps you far below Vercel's 100 GB/month and 1M-invocation limits |
| Uploads | tus resumable protocol, 8 MB chunks | Stays under Cloudflare's roughly 100 MB per-request limit and survives flaky mobile networks |
| Shared folders | A list of full paths, managed only on the laptop | A stolen web token can never widen what is shared |
| Repos | Two separate git repos: `homecloud-agent`, `homecloud-web` | Independent build, CI and release for each deployable |

## Architecture and request flows

There are three parts: the web app on Vercel (UI, login, status), Upstash Redis (online status and rate limits), and the agent on the laptop (files, thumbnails, tunnel). Vercel never carries file bytes. It only tells the browser whether the laptop is online and where to find it.

The browser ↔ tunnel ↔ agent path carries every file byte. Everything else is small control traffic: login, tokens and the heartbeat that tells the UI where the laptop is.

**Login**

1. The user submits a username and password (plus an optional TOTP code) to `POST /api/auth/login` on Vercel.
2. Vercel checks the bcrypt hash, applies a rate limit (5 attempts per 15 minutes per IP), and sets an `httpOnly` session cookie lasting 30 days.
3. The browser calls `GET /api/agent/token` to get a 15-minute **access token**: a JWT signed with Vercel's Ed25519 private key, with `aud = homecloud-agent`. The UI refreshes it in the background before it expires.

**Online status**

1. While running, the agent calls `POST /api/agent/heartbeat` every 60 seconds with its agent key, its current tunnel URL, version and free disk space.
2. Vercel writes this to Redis key `hc:agent` with a 150-second expiry and updates `hc:agent:lastSeen`.
3. The UI polls `GET /api/status` every 20 seconds while the tab is visible. The key exists → **Online**. It has expired → **Offline · last seen …**.
4. When it gets **Online**, the UI also calls `GET {tunnelUrl}/api/v1/health` directly, so a slow or broken tunnel shows as "Connecting…" instead of a false Online.
5. On Quit, shutdown or sleep, the agent calls `POST /api/agent/offline`, which deletes the key so the status flips at once.

**Browse and download**

1. The UI calls `GET {tunnelUrl}/api/v1/files?path=/photos/2026` with `Authorization: Bearer <access token>`. The first path segment is the share ID; `path=/` lists the shares.
2. The agent verifies the token against the public key it received at pairing, reads the folder, and returns entries with **pre-signed** `thumbUrl`, `previewUrl` and `downloadUrl` values. These are HMAC-signed, valid for 10 minutes, and tied to one path and one operation.
3. `<img>` tags and download links use those signed URLs, because browsers can't attach auth headers to them. Downloads support HTTP `Range`, so they can resume and seek.

**Upload**

1. The UI starts a tus upload at `POST {tunnelUrl}/api/v1/uploads` with metadata (target folder, file name, size, modified time).
2. The agent checks the token, the path, that the share is not read-only, and free space (it keeps at least 5 GB free), then accepts the file in 8 MB `PATCH` chunks into a temp folder on the share's drive.
3. If the network drops or the laptop sleeps, the tus client resumes from the last chunk the agent confirmed. The upload's ID is kept in `localStorage`.
4. When the file is complete, the agent moves it into the target folder, renames it on a name clash (`IMG_001 (1).jpg`), keeps the original modified time, and queues a thumbnail.

## Repo structure and tech stack

Two separate git repos sit side by side. Vercel builds `homecloud-web`. A GitHub Actions job on `windows-latest` builds the agent and installer from `homecloud-agent`.

```
local-storage-sol/
  homecloud-agent/              # git repo — Go 1.26+, Windows exe
    cmd/homecloud/main.go       # entry: load config, start server, tray
    internal/
      config/                   # config.json (+ DPAPI-encrypted secrets, M2/M4)
      shares/                   # share list, add-folder policy, live registry
      pathguard/                # safe path resolution under a share root
      server/                   # chi router, CORS, middleware
      logging/                  # rotating JSON log
      auth/                     # JWT (EdDSA) verify, signed-URL HMAC
      files/                    # list, stat, mkdir, move, trash, zip
      upload/                   # tusd v2 handler + finalize hook
      thumbs/                   # thumbnail worker pool + disk cache
      tunnel/                   # cloudflared process + URL parsing
      registry/                 # heartbeat / offline / pairing calls
      power/                    # keep-awake, sleep/resume events
      tray/                     # systray menu
      setup/                    # first-run wizard + shared-folder manager (embedded HTML)
      audit/                    # audit.log writer
    assets/                     # icons, winres manifest
    bin/                        # cloudflared.exe, ffmpeg.exe (fetched at build)
    installer/homecloud.iss     # Inno Setup script
    .github/workflows/          # test, build, release
  homecloud-web/                # git repo — Next.js 16 App Router
    app/(auth)/login/
    app/(app)/files/[[...path]]/
    app/(app)/trash/
    app/(app)/settings/
    app/api/auth/{login,logout,logout-all,me}/
    app/api/agent/{token,heartbeat,offline,pair}/
    app/api/status/
    app/api/devices/pair-code/
    lib/{auth,session,redis,jwt,agent-client,ratelimit}.ts
    components/{file-grid,file-list,viewer,upload-sheet,status-pill}/
    proxy.ts                    # Next.js 16 name for middleware
    .github/workflows/          # lint, typecheck, test, build
```

| Layer | Libraries |
| --- | --- |
| Agent HTTP | `go-chi/chi/v5`, `rs/cors`, `log/slog` + `natefinch/lumberjack` (rotating logs) |
| Agent auth | `golang-jwt/jwt/v5` (EdDSA), `crypto/hmac` |
| Uploads | `tus/tusd/v2` (server), `tus-js-client` (browser) |
| Thumbnails | `disintegration/imaging`, `golang.org/x/image/webp`, `rwcarlsen/goexif`; `ffmpeg.exe` for HEIC |
| Windows APIs | `golang.org/x/sys/windows` (DPAPI, `SetThreadExecutionState`, registry Run key, `GetFinalPathNameByHandle`) |
| Tray | `fyne.io/systray` |
| Web app | Next.js 16, TypeScript, Tailwind 4, shadcn/ui, TanStack Query |
| Web auth | `jose` (JWT), `bcryptjs`, `otpauth` (optional TOTP) |
| Web data | `@upstash/redis`, `@upstash/ratelimit` |
| Viewers | `yet-another-react-lightbox` (photos, swipe + pinch), `react-pdf` (pdf.js) |
| Tests | Go `testing` (table tests), Vitest, Playwright for mobile smoke tests |
| Runtimes | Go toolchain pinned in `go.mod`; Node 22 (`.nvmrc`); pnpm |

## Windows agent (HomeCloud.exe)

The agent is one Go binary built with `-ldflags "-H=windowsgui -s -w"`, so no console window appears. It listens only on `127.0.0.1:8787`. The only route in from outside is the Cloudflare tunnel it starts itself.

### Startup sequence

1. Load `%APPDATA%\HomeCloud\config.json`. Missing or not yet paired → open the setup wizard (see Packaging).
2. Take a single-instance lock (a named mutex `Global\HomeCloudAgent`). If one is already running, bring its tray menu forward and exit.
3. Start the HTTP server on `127.0.0.1:8787`.
4. Start `cloudflared.exe`, wait for its public URL (timeout 30 s, then retry with backoff).
5. Send the first heartbeat, then one every 60 s. The tray icon turns green.
6. On Quit, Windows shutdown or sleep: call `/api/agent/offline`, stop accepting new uploads, let in-flight chunks finish (5 s grace), stop `cloudflared`.

### Config

```json
{
  "shares": [
    { "id": "photos", "name": "Photos", "path": "D:\\Pictures", "readOnly": false },
    { "id": "documents", "name": "Documents", "path": "C:\\Users\\akash\\Documents", "readOnly": true }
  ],
  "port": 8787,
  "webBaseUrl": "https://homecloud-akash.vercel.app",
  "tunnel": { "mode": "quick" },
  "keepAwake": "during-transfers",
  "minFreeSpaceGB": 5,
  "maxUploadGB": 50,
  "trashRetentionDays": 30
}
```

- `id` is a short slug fixed when the share is created. It appears in API paths, so renaming the display `name` does not break links or cached thumbnails.
- `path` is stored as the resolved real path (junctions followed, on-disk letter case).
- `readOnly` blocks upload, create folder, rename, move and delete in that share.
- Secrets (`agentKey`, `webPublicKey`, `urlSigningKey`, later `tunnelToken`) live in a separate `secrets.dat` next to `config.json`. Windows DPAPI (`CryptProtectData`, current-user scope) encrypts it, so copying the file to another machine or user account makes it useless.
- `tunnel.mode` can be `quick` (free, URL changes) or `named` (needs a domain on Cloudflare; its token lives in `secrets.dat`).
- The config is written atomically (temp file, then rename), so a crash never leaves it half-written.

### Shared folders

Shares are managed **only on the laptop**, never from the website. The agent serves a local page at `http://127.0.0.1:8787/setup/shares`, opened from the tray menu (**Manage shared folders…**). It lets you add a share by pasting a full path or by using the native folder picker, rename it, toggle read-only, or remove it. Changes apply at once, with no restart. Removing a share only stops sharing; it never deletes files.

When you add a path, the agent refuses it if:

- it does not exist or is not a folder;
- it is a whole drive (`C:\`, `D:\`);
- it is, is inside, or contains a system or app folder: `C:\Windows`, `Program Files`, `Program Files (x86)`, `ProgramData`, `%APPDATA%`, `%LOCALAPPDATA%`, or the agent's own install, config and data folders;
- it is, or contains, the user profile root (subfolders such as `Documents` are allowed);
- it is a UNC path (`\\server\share`) or a mapped network drive;
- it is inside another share, or contains one;
- its name duplicates another share's name (case-insensitive).

All comparisons use resolved real paths, so a junction or short name (`PROGRA~1`) cannot slip past them.

If a share's drive is missing (an unplugged USB disk), the share stays configured and shows as **Unavailable**.

**Protecting the local page.** Only the laptop can open `127.0.0.1:8787/setup`, but any website open in the browser can still send requests there. So the page checks that `Host` is `127.0.0.1:8787` (blocks DNS rebinding), checks `Origin` on every write, and requires a random token that the agent creates each time the page is opened from the tray. The tunnel never routes `/setup`.

### File API (all under `/api/v1`)

Paths have the form `/<share id>/<path inside the share>`.

| Method + path | Purpose | Auth |
| --- | --- | --- |
| `GET /health` | `{ ok, version, startedAt }`, used for the reachability check | None |
| `GET /shares` | Each share: id, name, read-only, available, free and total bytes of its drive | Bearer |
| `GET /files?path=` | List a folder: name, kind, size, modified, mime, signed URLs. `path=/` lists shares | Bearer |
| `GET /files/stat?path=` | One entry, same shape | Bearer |
| `POST /folders` | `{ path }` create a folder | Bearer |
| `POST /files/move` | `{ from, to }` rename or move inside one share; refuses to overwrite | Bearer |
| `POST /files/trash` | `{ paths[] }` move to the share's trash with metadata | Bearer |
| `GET /trash` / `POST /trash/restore` / `POST /trash/empty` | Manage trash across shares | Bearer |
| `GET /search?q=&path=` | Recursive file-name search, capped at 500 results; from `/` it searches all shares | Bearer |
| `GET /dl?p=&exp=&sig=` | Download with `Range` support; `?inline=1` for previews | Signed URL |
| `GET /thumb?p=&s=256&exp=&sig=` | JPEG thumbnail, 256 or 1024 px | Signed URL |
| `GET /preview?p=&exp=&sig=` | Browser-safe image (HEIC → 2048 px JPEG) | Signed URL |
| `POST /zip/sign` → `GET /zip?id=&sig=` | Streamed zip of a folder or selection, no temp file | Bearer, then signed URL |
| `POST, HEAD, PATCH, DELETE /uploads/*` | tus resumable uploads | Bearer |

- Write operations on a read-only share return `403 share_read_only`.
- A share's root folder itself can never be moved, renamed or trashed.
- The agent caps listings at 2,000 entries per page (`?cursor=`) and sorts folders first. It skips hidden and system files (`desktop.ini`, `Thumbs.db`, `$RECYCLE.BIN`) and the `.homecloud` folder in each share.

### Path guard (the most important code in the agent)

Every client path goes through `shares.Registry.Resolve(userPath)`, which takes the share ID from the first segment, looks up that share's root, and calls `pathguard.Resolve(root, rest)`:

1. Reject anything containing `\x00`, control characters, `:` (which blocks drive letters and NTFS alternate data streams), a backslash, or `< > " | ? *`. The API only accepts forward-slash paths relative to the share.
2. Reject `.` and `..` segments outright, reserved Windows names in any segment (`CON`, `PRN`, `AUX`, `NUL`, `CONIN$`, `CONOUT$`, `COM1-9`, `LPT1-9`, including superscript digits, with or without an extension), and trailing dots or spaces.
3. `filepath.Join(root, filepath.FromSlash(rest))`, which also cleans the path.
4. Resolve the real path of the deepest existing parent and of the share root. The parent must still be inside the root, compared case-insensitively. On Windows this uses `GetFinalPathNameByHandle`, because since Go 1.23 `filepath.EvalSymlinks` no longer follows junctions. This blocks escapes through junctions and symlinks.
5. Paths over 260 characters work because Go's `os` package adds the `\\?\` long-path prefix itself. The guard does not add it manually.

A path can never move from one share into another, or outside all shares. Table-driven unit tests cover every rule, including `../`, `..\\`, literal `%2e%2e`, mixed case, ADS, symlink escapes and (in Windows CI) junction escapes to `C:\Windows`.

### Auth on the agent

- **Bearer tokens:** EdDSA JWT verified with the Vercel public key. Required claims: `aud = homecloud-agent`, `iss` = the web base URL, an `exp` under 15 minutes away, and up to 30 s clock skew allowed.
- **Signed URLs:** `sig = HMAC-SHA256(urlSigningKey, op | path | exp)`, base64url-encoded and valid for 10 minutes. `path` includes the share ID. The signing key is created randomly at pairing and never leaves the laptop.
- **CORS:** allow only the configured `webBaseUrl` origin; methods `GET, POST, PATCH, HEAD, DELETE`; expose the tus headers (`Upload-Offset`, `Location`, `Tus-Resumable`).

### Uploads (tusd)

- Mount the `tusd` handler at `/api/v1/uploads/`. Each share keeps its temp files in `<share>\.homecloud\uploads-tmp`, on the **same drive** as the share, so the final move is instant.
- A `PreUploadCreateCallback` validates the token, the target path, that the share is writable, the size against `maxUploadGB`, and free space on the share's drive minus `minFreeSpaceGB`.
- A `PreFinishResponseCallback` moves the file into place, applies the name-clash suffix, sets the modified time from metadata, and queues a thumbnail.
- A janitor removes unfinished uploads older than 48 hours.

### Tunnel manager

- Run `bin\cloudflared.exe tunnel --no-autoupdate --url http://127.0.0.1:8787` hidden (`CREATE_NO_WINDOW`), and attach it to a Windows Job Object so it dies with the agent.
- Read its stderr for the regex `https://[a-z0-9-]+\.trycloudflare\.com`. As soon as it matches, send a heartbeat with the new URL.
- If the process exits, restart it with backoff (1, 2, 4 … 60 s) and report the new URL. Until then the tray shows "Reconnecting".
- **Named mode:** `cloudflared tunnel run --token <token>`. The URL is fixed (for example `files.yourdomain.in`), and everything else stays the same.
- Quick tunnels are meant for testing and come with no uptime guarantee. If they prove unreliable, move to named mode; it's just a config change.

### Heartbeat and pairing client

- `POST {webBaseUrl}/api/agent/heartbeat` with `Authorization: Bearer <agentKey>` and body `{ url, version, freeBytes, totalBytes }`, every 60 s, with a 10 s timeout. Free and total bytes are summed across the drives that hold shares.
- Failures are logged and retried on the next tick. After 3 failures in a row the tray shows "Can't reach HomeCloud web".
- Listen for `WM_POWERBROADCAST`: on suspend, send offline; on resume, restart the tunnel if needed and send a heartbeat right away.

### Thumbnails

- Generated on demand when `/thumb` is requested, by a worker pool of 3. Results are cached in `%LOCALAPPDATA%\HomeCloud\thumbs\<sha1(shareId|path|size|mtime)>-<s>.jpg`.
- JPEG, PNG, GIF and WebP use pure Go, with EXIF orientation applied. HEIC/HEIF goes through `ffmpeg.exe` (also reused in V2 for video).
- PDFs and other types show an icon in V1.
- The cache is capped at 2 GB, oldest files removed first.

### Power and tray

- **Keep awake:** while any upload, download or zip is active, call `SetThreadExecutionState(ES_CONTINUOUS | ES_SYSTEM_REQUIRED)`, and clear it 2 minutes after the last transfer. Option `always-while-online` keeps the laptop awake the whole time the agent runs; `never` disables it.
- **Tray menu:**
  - Status line (Online · 3 transfers / Reconnecting / Paused)
  - Open HomeCloud
  - Manage shared folders…
  - Open a shared folder ▸ (one entry per share)
  - Pause sharing (sends offline, keeps running)
  - Start with Windows (`HKCU\...\Run` key)
  - Keep laptop awake while online
  - View logs
  - Quit
- **Lid closed:** Windows sleeps by default. The setup wizard links to the power settings ("When I close the lid: Do nothing" while plugged in) for people who want that.

### Logs and audit

- `%LOCALAPPDATA%\HomeCloud\logs\agent.log` (JSON) rotates at 10 MB, 5 files kept.
- A separate `audit.log` records uploads, deletes, moves, share changes and logins by token ID and IP (the `CF-Connecting-IP` header).

## Vercel backend

The backend is a handful of Next.js route handlers on the Node runtime. Each does a little work and a few Redis calls. None of them touches file data.

### Environment variables

| Variable | Value |
| --- | --- |
| `OWNER_USERNAME` | Your login name |
| `OWNER_PASSWORD_HASH` | bcrypt hash (cost 12), produced by `pnpm hash-password` |
| `OWNER_TOTP_SECRET` | Optional base32 secret; when it is set, login asks for a 6-digit code |
| `APP_BASE_URL` | Public origin of the site, for example `https://homecloud-akash.vercel.app`; the `iss` claim of agent tokens |
| `SESSION_SECRET` | 32+ random bytes for signing the session cookie |
| `AGENT_SIGNING_KEY` | Ed25519 private key (JWK) for access tokens |
| `UPSTASH_REDIS_REST_URL`, `UPSTASH_REDIS_REST_TOKEN` | Set automatically by the Vercel ↔ Upstash integration |
| `NEXT_PUBLIC_APP_NAME` | `HomeCloud` |

### Routes

| Route | Caller | Does |
| --- | --- | --- |
| `POST /api/auth/login` | Browser | Rate-limit, check password (+ TOTP), set `hc_session` cookie (`httpOnly; Secure; SameSite=Lax; 30d`) |
| `POST /api/auth/logout` | Browser | Clear the cookie |
| `POST /api/auth/logout-all` | Browser | Increment `hc:sessionVersion`, which invalidates every session |
| `GET /api/auth/me` | Browser | `{ user }` or 401 |
| `GET /api/agent/token` | Browser (session) | 15-minute EdDSA JWT: `sub`, `aud = homecloud-agent`, `iss`, `jti`, `exp` |
| `GET /api/status` | Browser (session) | `{ online, url, lastSeen, version, freeBytes, totalBytes }` |
| `POST /api/devices/pair-code` | Browser (session) | Create an 8-character code, stored for 10 minutes |
| `POST /api/agent/pair` | Agent | Swap the code for `{ agentKey, publicKey, webBaseUrl }` |
| `POST /api/agent/heartbeat` | Agent (agent key) | Write the status key with its 150 s expiry |
| `POST /api/agent/offline` | Agent (agent key) | Delete the status key |

`proxy.ts` (the Next.js 16 name for middleware) sends unauthenticated requests for `/files`, `/trash` and `/settings` to `/login`. `/api/agent/*` checks the agent key with a constant-time compare against the stored SHA-256 hash.

### Redis keys

| Key | Type | Expiry | Contents |
| --- | --- | --- | --- |
| `hc:agent` | hash | 150 s, refreshed by each heartbeat | `url, version, freeBytes, totalBytes, startedAt` |
| `hc:agent:lastSeen` | string | none | Unix ms of the last heartbeat or offline call |
| `hc:agentKeyHash` | string | none | SHA-256 of the current agent key; pairing again replaces it |
| `hc:pair:<code>` | string | 600 s | `1`; deleted when used |
| `hc:sessionVersion` | integer | none | Embedded in the session; a mismatch logs you out |
| `hc:rl:login:*` | managed by `@upstash/ratelimit` | sliding 15 min | Login attempts per IP |

### Usage estimate against the free tiers

- A heartbeat every 60 s, around the clock, is about 43,000 function calls and about 130,000 Redis commands a month (3 per heartbeat, pipelined).
- Status polling at 20 s, for 2 hours a day of open tabs, is about 11,000 calls a month.
- Token refresh every ~14 minutes while in use is about 300 calls a month.
- That totals roughly 55,000 Vercel invocations a month against the 1,000,000 limit, and well under 1 GB of data transfer.
- Check Upstash's current free-tier command allowance. If it's tight, slow the heartbeat to 90 s and set the key's expiry to 210 s.

## Web UI (mobile-first)

The UI is designed for a 375 px phone first and widened for desktop. It is also an installable PWA, so on your phone it opens full-screen from the home screen like an app.

### Screens

| Screen | Phone | Desktop |
| --- | --- | --- |
| **Login** | Single column: username, password, "Remember me", TOTP step if enabled | Same card, centred |
| **Home** | Shares as large folder tiles; read-only shares show a lock; unavailable shares are greyed out | Same, in a wider grid |
| **Files** | Top bar: back arrow + current folder name, status pill, menu. 3-column photo grid or list. Floating **+** button bottom-right (hidden in read-only shares) | Breadcrumb starting at the share, toolbar (Upload, New folder, Sort, Grid/List), 6–8 column grid, drag-and-drop anywhere |
| **Photo viewer** | Full-screen, swipe left/right, pinch-zoom, swipe down to close, bottom bar: Download, Info, Delete | Arrow keys, Esc, zoom with the wheel |
| **PDF viewer** | `react-pdf`, one column, pinch-zoom, page counter | Same, wider, with a page sidebar |
| **Other files** | Bottom sheet: icon, name, size, modified, Download | Side panel |
| **Uploads** | Bottom sheet over everything: per-file progress, speed, pause/resume/retry, "Keep this screen open" note | Collapsible panel, bottom-right |
| **Trash** | List with Restore / Delete forever, grouped by share | Same |
| **Settings** | Pair laptop (shows the code), change password guide, sign out everywhere, storage bar per drive | Same |

### Status pill (always visible)

- **Online** (green): shows free space, for example "Online · 412 GB free". All actions are enabled.
- **Connecting…** (amber): heartbeat is fresh but the health check failed. Retries every 5 s.
- **Offline** (grey): "Offline · last seen today 2:14 PM". The file area shows the last folder you opened, greyed out from the TanStack Query cache, with the note "Your laptop is off. Turn it on and start HomeCloud." Upload, delete and download are disabled.
- On each change between states, a toast appears ("Laptop is back online"), and queued uploads resume.

### Interactions

- **Upload on phone:** **+** → *Upload photos* (`accept="image/*,video/*" multiple`) or *Upload files*. On Android, *Take photo* uses `capture`.
- **Selection:** long-press a tile to start selecting, then tap others. A bottom action bar offers Download (one file, or a zip for several), Move, Rename (single item), Delete. In read-only shares only Download is offered. On desktop: checkbox on hover, Shift-click a range, Ctrl/Cmd+A.
- **Move:** a folder-picker sheet that reuses the same list component, limited to the current share.
- **Pull-to-refresh** on phones, and an automatic refresh after any change. Lists update optimistically and roll back on error.
- **Sort:** name, date modified, size. Folders always come first. The choice is remembered per device in `localStorage`.
- **Search:** a search icon in the top bar runs a file-name search under the current folder (or across all shares from Home).

### Upload queue details

- `tus-js-client` with `chunkSize: 8 MB`, `retryDelays: [0, 1s, 3s, 5s, 10s, 30s]`, `storeFingerprintForResuming: true`, and 3 files in parallel.
- The endpoint comes from the latest `/api/status`. If the tunnel URL changes mid-upload, the client starts again at the new URL with the same upload ID, and tus picks up at the last confirmed offset.
- The page requests a **Screen Wake Lock** while uploads run, because phone browsers pause background tabs and an upload stops when the screen locks. The sheet says so.
- When an upload finishes, its thumbnail appears in the grid without a page reload.

### Mobile quality checklist

- Touch targets at least 44 px; `env(safe-area-inset-*)` padding for the notch and home bar
- Nothing that depends on hover; bottom sheets instead of modals; `100dvh` instead of `100vh`
- Thumbnails load lazily (`loading="lazy"`), with a virtualized grid (`@tanstack/react-virtual`) for folders over 300 items
- `srcset` serves the 256 px thumbnail in the grid and the 1024 px version in the viewer before the full image loads
- Dark mode follows the system setting
- PWA manifest with icons and `display: standalone`; a service worker caches the app shell only, never file data

## Security model

The tunnel URL is treated as public. Security rests on four things: the access token, signed URLs, the path guard, and keeping share management on the laptop. Anyone who finds the URL without a token gets 401s and nothing else.

| Threat | Mitigation |
| --- | --- |
| Password guessing | bcrypt cost 12, 5 attempts per 15 min per IP, optional TOTP, generic error messages |
| Stolen session cookie | `httpOnly; Secure; SameSite=Lax`, a strict CSP on Vercel, sign out everywhere through `sessionVersion` |
| Stolen access token | 15-minute lifetime, usable only by the agent (`aud`), can only reach folders already shared |
| Leaked signed URL (shared screenshot, browser history) | 10-minute expiry, bound to one path and one operation |
| Path traversal or junction escape | `pathguard.Resolve` plus its test suite; reads, writes and zips all go through it |
| Exposing system folders by mistake | Add-folder policy blocks drive roots, system/app folders, the profile root, network paths and overlapping shares |
| Malicious website changing shares through `127.0.0.1` | Host and Origin checks, a per-open token, and `/setup` is never reachable through the tunnel |
| Writes to folders meant for viewing | Per-share `readOnly`, enforced on the agent for every write route |
| Uploaded HTML or SVG running script | `/dl` serves `text/html`, `image/svg+xml` and unknown types with `Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`; the agent origin holds no cookies |
| Disk filled by uploads | Per-file cap, `minFreeSpaceGB` check before and during upload, 48-hour cleanup of unfinished uploads |
| Accidental delete | Trash with 30-day retention and restore |
| Someone on your Wi-Fi | The agent binds `127.0.0.1` only, so it isn't reachable from the LAN |
| Fake agent posting a heartbeat | Agent key (SHA-256 stored), constant-time compare, replaced on each pairing |
| Copied config file | Secrets are DPAPI-encrypted for your Windows user |
| Forged access tokens | Only Vercel holds the Ed25519 private key; the agent has only the public key |
| Unpatched runtime | The agent's Go toolchain is pinned to a supported release in `go.mod`; the web app runs on Node 22 |

**Before going live:** generate all secrets with a CSPRNG, keep `.env*` out of git, enable Vercel's deployment protection for **preview** deployments only, and rehearse "lost phone": sign out everywhere, then change the password.

## Packaging, install and first run

After setup, starting storage takes one action: double-click the **HomeCloud** desktop icon, or let it start with Windows.

### Build

- `go-winres` embeds the icon, version info and an `asInvoker` manifest (no admin prompt).
- `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H=windowsgui -s -w -X main.version=$TAG"` produces the exe.
- The CI job downloads pinned versions of `cloudflared.exe` (about 60 MB) and a trimmed LGPL `ffmpeg.exe`, and checks their SHA-256 against values in the repo.
- Inno Setup compiles `HomeCloud-Setup-<version>.exe` and attaches it to a GitHub Release.

### Installer (`installer/homecloud.iss`)

- Installs per-user to `%LOCALAPPDATA%\Programs\HomeCloud`, with no admin rights needed.
- Creates Start Menu and desktop shortcuts, plus an optional **Start HomeCloud when I sign in** checkbox (the Run key).
- Launches the agent at the end of setup.
- Uninstall removes the program files but keeps your files and `%APPDATA%\HomeCloud` unless you tick "also remove settings".
- The installer is unsigned, so SmartScreen will warn on first run: *More info → Run anyway*. Code signing can wait.

### First-run wizard

The agent serves this at `http://127.0.0.1:8787/setup` and opens your browser to it.

1. **Add your first shared folder:** paste a full path or use the native folder picker (`IFileOpenDialog`), give it a name, and choose read-only or not. The wizard shows free space and explains any refusal. You can add more folders now or later.
2. **Connect to your site:** paste your Vercel URL, then the 8-character code from *Settings → Pair laptop* on the site (you log in there once first). The agent calls `/api/agent/pair`, saves the returned key and public key with DPAPI, and creates its own URL-signing key.
3. **Test:** starts the tunnel, sends a heartbeat, calls its own health check through the public URL, and shows ✔ for each step. Then it says "Open HomeCloud on your phone" with a QR code of your site URL.
4. **Options:** start with Windows, keep the laptop awake while online, and a link to the lid-close power setting.

Pairing again later (new laptop, rotated keys) is the same steps 2–3, run from the tray: *Settings → Re-pair*.

### One-time Vercel setup

1. Import `homecloud-web` in Vercel and pick a free subdomain such as `homecloud-akash.vercel.app`.
2. Add the Upstash Redis integration from the Vercel Marketplace (free plan), which fills in the Redis variables.
3. Run `pnpm setup-secrets` locally. It prints the password hash, session secret and Ed25519 key, and you paste them into Vercel's environment variables.
4. Redeploy, log in, open *Settings → Pair laptop*, then run the installer on the ThinkPad.

## Milestones, testing and V2 hooks

V1 is about 19–24 focused days. That's a rough estimate, roughly 5–7 weeks of evenings and weekends. Each milestone ends with something you can try.

- [x] **M0 · Scaffold (0.5 d):** two repos, Next.js app, Go module, CI that tests on Linux and Windows and builds the exe
- [x] **M1 · Agent core (4–4.5 d):** config, shares registry and add-folder policy, path guard + tests, file API (shares, list, stat, mkdir, move, trash, download with Range, read-only enforcement) on localhost. *Until M2 the file API is mounted only with `-dev-no-auth`, and `/dl` takes `?path=` instead of a signed `p/exp/sig`.*
- [x] **M2 · Auth link (2 d):** Ed25519 keys, `/api/agent/token`, JWT verify and signed URLs on the agent, CORS. *Until pairing (M4), the agent takes the public key with `-import-web-public-key`, and `pnpm dev-token` mints tokens for testing.*
- [x] **M3 · Tunnel + status (2 d):** cloudflared manager, heartbeat/offline, Redis keys, `/api/status`, status pill. *The status pill UI lands with the app shell in M5.*
- [x] **M4 · Login + pairing (1.5 d):** login with rate limit, optional TOTP, pair-code flow. *Until the setup wizard (M8) the agent pairs with `-pair-url` and `-pair-code`.*
- [x] **M5 · File browser UI (3–4 d):** shares home, grid/list, breadcrumbs, selection, move/rename/delete, trash, read-only UI, mobile layout, PWA. *Added the agent's `/search`. Image thumbnails, viewers and multi-file zip downloads arrive in M7.*
- [x] **M6 · Uploads (2 d):** tusd + tus-js-client, per-share temp folders, upload sheet, wake lock, resuming after the tunnel URL changes. *Thumbnails for new uploads arrive with M7.*
- [x] **M7 · Thumbnails + viewers (2 d):** thumbnail pool and cache, HEIC through ffmpeg, photo lightbox, PDF viewer, zip download. *A basic video/audio player came along, because Range downloads already allow seeking.*
- [x] **M8 · Windows polish (2.5–3.5 d):** tray, single instance, power events, setup wizard, shared-folder manager page, Inno Setup installer. *The setup page shows the site address as text instead of a QR code.*
- [x] **M9 · Hardening (2 d):** run the test plan below, security checklist, logs and audit. *Status of every test-plan item, including those that still need the laptop and a phone: [test-plan.md](test-plan.md).*

### Test plan

| Area | Test |
| --- | --- |
| Path guard | Table tests: traversal, encoded dots, reserved names, ADS (`a.txt:secret`), junction to `C:\Windows`, long paths |
| Shares | Drive roots, system folders, profile root, UNC and mapped drives, nested and overlapping shares, junction into a blocked folder, cross-share escape attempts, unplugged drive shows Unavailable |
| Read-only | Every write route returns 403 on a read-only share; downloads still work |
| Setup page | Requests with a foreign `Origin`, a wrong `Host`, or no token are refused; `/setup` through the tunnel returns 404 |
| Auth | Expired, wrong-`aud` and tampered tokens are rejected; signed URL reused after expiry or for another path is rejected |
| Uploads | 5 GB file from desktop; 200 photos from the phone; kill Wi-Fi mid-upload and resume; quit the agent mid-upload, restart, and the upload resumes at the new tunnel URL |
| Status | Graceful quit → Offline in under 20 s; pull the power or network → Offline in under 3 min; sleep/resume → Online again within 1 min |
| Mobile | iOS Safari and Android Chrome: upload, viewer gestures, PWA install, safe areas, dark mode |
| Load | A folder of 5,000 photos scrolls smoothly, and thumbnails fill in without freezing the laptop |
| Disk | An upload that would leave less than `minFreeSpaceGB` is refused with a clear message |

### Built into V1 for V2

- `Range` downloads already let MP4/MP3 play and seek in the browser. V2 adds a proper player screen.
- `ffmpeg.exe` already ships for HEIC. V2 reuses it for HLS transcoding (`/api/v1/media/hls/...`) and video thumbnails.
- The viewer picks a component by mime type, so a video or audio viewer can be added without touching the grid.
- The tunnel can switch to named mode, which V2 may need for steadier streaming. Review Cloudflare's terms on video through tunnels before V2, and keep Jellyfin as the alternative.

**Open questions:** whether to buy a domain now for a fixed URL, and whether TOTP should be on from day one.

## Revision log

**Dec 5, 2026**

- Replaced the single `rootFolder` with a list of shares, each added by full path in the agent, with an optional `readOnly` flag. Shares are managed only on the laptop.
- Split the monorepo into two git repos, `homecloud-agent` (agent, installer) and `homecloud-web`.
- Go 1.26+ (toolchain pinned in `go.mod`) instead of 1.23+, because Go 1.23 no longer receives security fixes and current `x/sys` requires 1.26.
- Path guard uses `GetFinalPathNameByHandle` on Windows, because `filepath.EvalSymlinks` stopped following junctions in Go 1.23. The `\\?\` prefix is left to Go's `os` package.
- Next.js 16 instead of 15; `middleware.ts` becomes `proxy.ts`. Node 22 for the web app.
- Added a Trash page and an `audit` package to the structure, and `logout-all` to the route folders.
- M9: `audit.log` (next to `agent.log`) records uploads, new folders, moves, trash, restores, permanent deletes, share changes and pairing, with the token id and the `CF-Connecting-IP` client address. The site logs login attempts with the client IP to the Vercel function log. CI scans the agent binary with `govulncheck` and the site's production packages with `pnpm audit`.
- M8: the setup wizard and the shared-folder manager are one page at `/setup/`. Its token is in the URL fragment (never sent to the server in a URL), and it is refused on the tunnel host. On first run the agent writes a default `config.json` and opens that page; pairing from it restarts the agent in-process. One config store serialises every write to `config.json`. Sleep and resume come from `PowerRegisterSuspendResumeNotification`; keep-awake calls `SetThreadExecutionState` from one locked OS thread, because the setting is per thread. The folder picker uses PowerShell's FolderBrowserDialog (no cgo). `cloudflared` 2026.12.0 and LGPL `ffmpeg` n8.1.4 are pinned by SHA-256 in `installer/deps.json`.
- M7: `/thumb?p=&s=&exp=&sig=` serves 256, 1024 and 2048 px JPEGs; images use the 2048 px version as `previewUrl` (this also covers HEIC, so a separate `/preview` route was not needed). Thumbnails are generated on demand by 3 workers, concurrent requests for the same image share one generation, and the cache key includes size and modified time. Zips are streamed with the Store method (no compression). The site serves pdf.js's worker from its own origin.
- M6: uploads go to `/api/v1/uploads/<share id>/` (one tusd handler per share). The finished file's final path is returned in `Upload-Final-Path`, which differs from the requested name after a name clash. The upload fingerprint leaves out the tunnel URL, and the stored upload URL is pointed at the current tunnel address on resume, so uploads continue after a restart. New chunks are refused with 507 when the drive falls below `minFreeSpaceGB`.
- M5: long folders use CSS `content-visibility` plus 2,000-entry pages with "Load more" instead of `@tanstack/react-virtual`. Pull-to-refresh is replaced by a refresh button and refetch on focus. The PWA has a manifest and icons but no service worker (current browsers install without one, and it avoids serving a stale app). The site sends a CSP that allows file traffic to any `https:` origin, because the tunnel host changes on every start. The agent gained `-local-only` for local development.
- M3/M4: the agent never starts the tunnel while `-dev-no-auth` is on. The tunnel host is added to the agent's `Host` allow-list at runtime. Without Upstash credentials the web app keeps state in memory in development and answers 503 in production. `proxy.ts` checks only the session cookie's signature; API routes also check `hc:sessionVersion`. In `.env.local`, every `$` in `OWNER_PASSWORD_HASH` must be written as `\$`, because Next.js expands `$` even inside quotes. Pairing again also clears the old agent's online status. Pair attempts are limited to 10 per IP per 15 minutes.
- M2: agent secrets moved from a blob inside `config.json` to a separate DPAPI-encrypted `secrets.dat`, so saving shares never rewrites secrets. Added `APP_BASE_URL` for the token issuer. `/api/agent/token` requires a session cookie; until login exists (M4) no one can obtain a token from the site. `-dev-no-auth` now skips only the token check; signed URLs are always verified.
- M1: stored shares that break the add-folder policy (for example after a hand edit of `config.json`) are kept in the config but never served. Every request passes a `Host` allow-list (blocks DNS rebinding) and an `Origin` check; POST bodies must be JSON. A trash batch is validated in full before anything moves.
