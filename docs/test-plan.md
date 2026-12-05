# HomeCloud V1 — test plan status

Status as of Dec 5, 2026. "Automated" means a test in CI (Linux and Windows for the agent,
Linux for the web app). "Local run" means it was checked end to end on a development Mac with the
agent and site running together. "Pending" items need the real ThinkPad, a phone, or a deployed
site, and have not been run yet.

| Area | Test | How it is covered | Status |
| --- | --- | --- | --- |
| Path guard | Traversal, encoded dots, reserved names, ADS (`a.txt:secret`), control and forbidden characters | `internal/pathguard` table tests | Automated |
| Path guard | Symlink escape, dangling link, root behind a link | `internal/pathguard` | Automated (symlink tests skip on Windows without Developer Mode) |
| Path guard | Junction to a folder outside the share and to `C:\Windows`, case-insensitive paths, paths over 260 characters | `pathguard_windows_test.go` | Automated on `windows-latest` |
| Shares | Drive roots, system folders, profile root, UNC paths, nested and overlapping shares, link into a blocked folder, stored shares that break the policy | `internal/shares` | Automated |
| Shares | Mapped network drive refused; unplugged USB drive shows Unavailable | `GetDriveType` and stat checks | Pending (needs the laptop) |
| Read-only | Every write route returns 403; downloads still work | `internal/server`, `internal/files`, `internal/upload` | Automated |
| Setup page | Foreign `Origin`, wrong `Host` (including the tunnel host), no or wrong token, form posts | `internal/setup` | Automated |
| Setup page | First run opens the page; pairing from it restarts the agent; adding and refusing folders | Browser on the dev Mac | Local run |
| Auth | Expired, wrong-`aud`, wrong-`iss`, tampered, `alg: none`, HMAC-swapped and over-long tokens rejected | `internal/auth` | Automated |
| Auth | Signed URL reused after expiry, for another path, or for another operation | `internal/auth`, `internal/server` | Automated |
| Auth | Token signed by the site (jose) accepted by the agent (Go) | Local run with `pnpm dev-token` | Local run |
| Web auth | Login, wrong user/password (same error), TOTP, 5-per-15-min limit per IP, sign out everywhere, CSRF origin checks | `lib/routes.test.ts` | Automated |
| Pairing | One-time codes, re-pairing revokes the old key, heartbeat validation, status expiry after 150 s | `lib/routes.test.ts`, `cmd/homecloud/pair_test.go` | Automated |
| Uploads | Resume from the confirmed offset, name clash suffix, modified time kept, size and space limits, wrong share, stale cleanup | `internal/upload` | Automated |
| Uploads | Upload through the running agent with a site token | Local run (curl, tus protocol) | Local run |
| Uploads | 5 GB file from desktop; 200 photos from the phone; Wi-Fi drop and resume; quit the agent mid-upload and resume at the new tunnel URL | Upload queue code (`lib/client/uploads.ts` tested for URL rewrite and fingerprint) | Pending (needs laptop and phone) |
| Status | Graceful quit → Offline at once | Local run (offline call on quit) | Local run |
| Status | Pull the power or network → Offline within 3 min; sleep/resume → Online within 1 min | Status TTL test (150 s); power events code | Pending (needs the laptop) |
| Thumbnails | Sizes, EXIF orientation path, cache reuse and refresh, merged concurrent requests, pruning, HEIC via ffmpeg | `internal/thumbs` (HEIC test runs where ffmpeg is installed) | Automated |
| Viewers | Photo viewer, PDF viewer, offline greyed state, phone layout | Browser at 375 px and 1280 px on the dev Mac | Local run |
| Mobile | iOS Safari and Android Chrome: upload, viewer gestures, PWA install, safe areas, dark mode | — | Pending (needs phones) |
| Load | 5,000-file folder lists in pages of 2,000 | `TestLargeFolder` (36 ms locally) | Automated |
| Load | 5,000 photos scroll smoothly while thumbnails fill in | — | Pending (needs the laptop and a real photo folder) |
| Disk | Upload refused when it would leave less than `minFreeSpaceGB` | `internal/upload` | Automated |
| Packaging | Installer builds; pinned downloads match their SHA-256 | `installer-check` workflow | Automated |
| Packaging | Install, tray menu, start with Windows, uninstall keeps settings unless asked | — | Pending (needs the laptop) |
| Dependencies | Known vulnerabilities in Go modules (binary scan) and production npm packages | `govulncheck -mode=binary`, `pnpm audit --prod` in CI | Automated (none found on Dec 5, 2026) |

## Running the pending checks

1. Push a tag (`v0.1.0`) to build the installer, or download the `installer-check` artifact.
2. On the ThinkPad: install, pair from the setup page, add a folder, and confirm the tray turns
   blue.
3. On the phone: open the site, add it to the home screen, upload a burst of photos, lock the
   phone briefly, and confirm the uploads resume.
4. Close the lid (with "Do nothing" off) and confirm the site shows Offline, then Online after
   waking.
