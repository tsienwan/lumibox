# Lumibox

**English** | [简体中文](README.zh-CN.md)

**A self-hosted home for all your files.** Lumibox mounts local folders, object storage and online drives into one tree, so you can browse, preview, share and move files across all of them from one place — with optional rclone-compatible encryption on top of any storage.

![File list in the dark theme](docs/images/screenshots/en/files-dark.jpg)

The name is lumi (light) + box: a box that glows.

The current version is **v0.8.0** (see the [changelog](CHANGELOG.en.md)). Until the project has had an external security review, run it behind HTTPS and keep regular backups of the data directory.

## New in 0.8

**Pause an offline download and pick it up later.** Open **Tasks** and choose **Pause download** while a task is queued or downloading. A paused task frees its slot and stays paused across restarts. Choose **Resume download** to put it back in the queue. Once Lumibox starts saving the files to your drive, you can no longer pause the task.

The [HTTP API](docs/api.md) supports the same controls. Lumibox can resume the original task in aria2, qBittorrent or Transmission. The built-in HTTP downloader checks the partial file and the source before resuming.

**Remove finished records** to tidy up the list. Files already saved to your drive stay there. If the task still has temporary files, Lumibox asks before removing them. **Clear finished** leaves paused tasks alone.

## Features

| Area | What you get |
| --- | --- |
| Storage | Local folders; S3-compatible object storage with presets for Amazon S3, Cloudflare R2, Backblaze B2, Wasabi, DigitalOcean Spaces, MinIO, Alibaba Cloud OSS, Tencent Cloud COS, Qiniu Kodo and Huawei Cloud OBS; WebDAV, SFTP, FTP, SMB; OneDrive (including 21Vianet and SharePoint), Google Drive, Dropbox, Aliyun Drive (open platform), Baidu Netdisk, Quark, 115, 123 Pan, Tianyi Cloud, another OpenList / AList server; aliases that merge several folders. Credentials are stored encrypted and never shown again. Each storage can have its own icon and color, its own outbound proxy (http, https, socks5, with optional username and password), and a usage display with space and monthly-operation quotas on the storage page; Quark (cookie sign-in) is kept alive in the background and admins are told when the cookie expires |
| Encrypted storage | An encryption layer on top of any storage, compatible with rclone crypt (rclone can read and write the same folder). Names and contents are encrypted on the server before they reach the cloud; a random salt is generated for every new encrypted storage, and the form can generate a long random passphrase. The folder holding the ciphertext is hidden from file lists by default; an idle auto-lock can require unlocking in the web interface with the login password, a TOTP code or a passkey |
| Online preview | Video (HLS, subtitles, resume, quality switching, double-tap to seek, loading speed and buffer display, detailed stats, external players; transcoded qualities from Aliyun Drive, Quark, 115 and Baidu Netdisk), audio (lyrics, cover art, keeps playing when you close the preview or change pages), images (including HEIC, with thumbnails in list and grid views, and photo info such as date, camera and coordinates), photos by month (with a timeline, subfolders included), e-books and comics (EPUB, CBZ, CBR), PDF, Word / Excel, Markdown, code, text (encoding detection, online editing), archive browsing (zip, 7z, rar, tar). Videos, long audio, PDFs, books and comics remember your place. Encrypted files preview too, and encrypted videos can seek |
| File management | Quick jump (`Ctrl+K`, straight to a folder, file, page or setting), favorites, recent files (carry on where you left off, recently opened and added), list and grid views, full keyboard control, select all, right-click menu with details, folder drag-and-drop upload, resumable chunked uploads, copy and move across storages as background tasks (cut or copy and paste, or drag onto a folder or the path bar), batch rename, a trash (drives with their own trash use that; for local folders, SFTP, FTP, SMB and WebDAV Lumibox keeps deleted files itself and cleans them up after 30 days by default; optional for object storage), version history (the old copy is kept when a file is overwritten, 10 versions for 30 days by default), space usage, duplicate finder, extraction, compressing to a zip in any folder, search (filter by type, size, date and folder), offline downloads (aria2, qBittorrent, Transmission, built-in) |
| Sharing | Passwords, expiry, access limits, download and preview switches; visit history (when a share was opened, which files were downloaded) and QR codes; upload links that let people without an account add files to a folder without seeing what is in it, with size, count and type limits |
| Permissions | Users and groups, path rules (longest prefix wins, deny wins ties), storages limited to chosen groups, folder passwords, hide rules and readmes with per-field inheritance (they follow when you rename or move a folder in Lumibox, but not when you do it in the cloud drive's own app), guest access |
| Sign-in | Two-step verification (TOTP, recovery codes), passkeys, OIDC single sign-on; configurable session lifetimes, with sign-out on browser close unless **Keep me signed in** is ticked; session credentials rotate automatically; a list of signed-in devices you can sign out; re-verification for sensitive actions. WebDAV only accepts app passwords, so it can't bypass two-step verification, and only over HTTPS. |
| AI and app integration | A built-in MCP server and HTTP API: with a separate API token, AI clients, scripts and other apps can browse, search, read, write and organize files and manage shares and tasks. Tokens and app passwords can be limited to several folders (picked from a folder tree), made read-only and given an expiry |
| Downloads | Signed links (separate keys, expiring by default, revocable at once), redirect or proxy, a WebDAV server; download folders or several files as a zip; checksums (SHA-256, MD5) and ready-made curl, wget and aria2c commands; large files are fetched from online drives over several connections at once and resume where a connection drops |
| Operations | Backup and restore (credentials re-encrypted with a backup passphrase), scheduled tasks (one-way sync between storages with skip rules, preview and a pause for confirmation when too much would be deleted, backups to a storage keeping the latest few, reindexing), signed self-update (automatic or manual), an activity log (who did what, when, and through the web, an API token, an AI client or WebDAV, with filters and a configurable retention), notifications (storage down or back, failed tasks, finished offline downloads, files received through a link, repeated failed sign-ins; by webhook, Telegram, Feishu, email, or pushed straight to the browser on your phone or computer), speed limits (separate caps for downloads, uploads and background tasks, optionally by time of day), traffic statistics with a monthly allowance, custom site name and logo, custom CSS, web assets compressed at build time (Brotli over HTTPS, gzip otherwise), dark and light themes, English and Simplified Chinese; a dedicated phone layout (bottom tab bar, two-column grid) that installs to the home screen and, on Android, accepts files from the system Share menu |

## Screenshots

Screenshots are taken from a demo instance.

| **Right-click menu** | **Details** |
| --- | --- |
| ![Right-click menu on a storage](docs/images/screenshots/en/context-menu.jpg) | ![Details of an encrypted storage](docs/images/screenshots/en/details.jpg) |
| **Storage** | **Add storage: grouped by type** |
| ![Storage list](docs/images/screenshots/en/storages.jpg) | ![Storage types grouped by kind](docs/images/screenshots/en/storage-types.jpg) |
| **Photos by month** | **Quick jump** |
| ![Photos grouped by the month they were taken](docs/images/screenshots/en/photos-by-month.jpg) | ![Quick jump opened with Ctrl+K](docs/images/screenshots/en/quick-jump.jpg) |
| **Grid view with thumbnails** | **Video from an encrypted storage** |
| ![Grid view in the light theme](docs/images/screenshots/en/grid-light.jpg) | ![Playing a video stored encrypted](docs/images/screenshots/en/encrypted-video.jpg) |
| **Offline download** | **Download controls** |
| ![Adding links for offline download](docs/images/screenshots/en/offline.jpg) | ![Pause, resume or retry a download and remove finished records](docs/images/screenshots/en/tasks.jpg) |

<p align="center"><img src="docs/images/screenshots/en/mobile.jpg" alt="Lumibox on a phone" width="300"></p>

## Quick start (Docker)

Lumibox publishes images for linux/amd64 and linux/arm64 to GitHub Container Registry. To control upgrades, pin a published version using a tag such as `ghcr.io/tsienwan/lumibox:0.8.0`. The `0` and `latest` tags track the newest release.

```bash
mkdir -p ~/lumibox && cd ~/lumibox
curl -fsSLO https://raw.githubusercontent.com/tsienwan/lumibox/main/docker-compose.yml
docker compose up -d
docker compose logs lumibox
```

The log prints a one-time setup token (the line starting with `初始化令牌：`). Open the web page, enter the token and create the administrator. The token works once and expires when the service restarts — restart it to get a new one. Then add storage under **Storage**. If you installed Lumibox from the Hostower app catalog, its getting-started guide shows the token directly.

- The compose file keeps data in the `lumibox-data` volume and only listens on `127.0.0.1:8650`. On a remote server, open an SSH tunnel first: `ssh -L 8650:127.0.0.1:8650 user@your-server`.
- To serve a host directory, mount it into the container (for example `/srv/files:/mnt/files`) and add a **Local folder** storage at `/mnt/files`. You can also enter a folder directly below it that doesn't exist yet, such as `/mnt/files/movies`: Lumibox asks, then creates it. It won't create folders outside mounted locations, because data there is lost when the container is recreated.
- The image contains only the statically linked program (no shell), runs as uid 65532, keeps data in `/data` and has a health check (`lumibox healthcheck`).

### Serve it over HTTPS

Put Lumibox behind a reverse proxy that terminates TLS, set `LUMIBOX_PUBLIC_URL` in the compose file to the public address (for example `https://files.example.com`) and run `docker compose up -d` again. With Caddy, the whole site configuration is:

```
files.example.com {
    reverse_proxy 127.0.0.1:8650
}
```

Whenever there is a reverse proxy in front, set `LUMIBOX_TRUSTED_PROXIES` to its address and run `docker compose up -d` again (or restart the program if you run it directly). Without it, Lumibox only sees the proxy, so everyone counts as the same visitor: after five wrong passwords from anyone, nobody can sign in for five minutes, and the activity log cannot tell people apart. Use the address Lumibox sees the proxy at:

| Where the proxy runs | What to set |
| --- | --- |
| Lumibox in Docker (the compose file above), proxy installed on the host | The address of the Docker bridge, for example `192.0.2.1`. Look it up with `docker network inspect lumibox_default -f '{{range .IPAM.Config}}{{.Gateway}}{{end}}'` |
| Proxy in another container | The proxy container's own address on the network both share, for example `192.0.2.10`. Give it a fixed one with `ipv4_address` in the proxy's compose file so it doesn't change when the container is recreated. Don't enter the whole subnet: in some setups visitors also appear to come from the bridge address, and then anyone could fake where they come from and get around the wrong-password limit |
| Proxy and Lumibox both installed directly on the same machine | `127.0.0.1` (`::1` if the proxy connects over IPv6) |

`lumibox_default` is the network compose creates for this directory; if yours has another name, find it with `docker network ls`. When the setting is missing or wrong, the log and the top of the administrator's **Settings** page show the address Lumibox actually sees, so you can copy it from there. Only list your own reverse proxy: a program that merely forwards a port without handling HTTP must not be listed, or anyone could fake where they come from and get around the wrong-password limit.

WebDAV and API tokens (MCP and the HTTP API) only work over HTTPS: app passwords, tokens and file contents would otherwise travel in the clear, where anyone on the way could read or change them. Requests over plain HTTP are rejected; the only exception is a program on the same machine connecting to Lumibox directly. The proxy must tell Lumibox that the client used https with `X-Forwarded-Proto` (Caddy does this by default; with nginx add `proxy_set_header X-Forwarded-Proto $scheme;`).

### Back up

Back up the whole data directory: it holds the database and the master key that decrypts every stored credential. To keep the master key apart from the data, generate it yourself (`openssl rand -base64 32 > master.key`), make it readable by uid 65532, mount it as a secret and set `LUMIBOX_MASTER_KEY_FILE` (see the comments in `docker-compose.yml`). **Settings → Backup & restore** exports everything with credentials re-encrypted under a backup passphrase, so it can be restored on another machine.

Forgot the password? `docker compose exec -T lumibox lumibox admin reset-password <username>` reads the new password from standard input.

## Running the binary

Download `lumibox_<os>_<arch>` for your platform from the [releases page](https://github.com/tsienwan/lumibox/releases) (Linux and macOS on amd64 and arm64, Windows on amd64), then:

```bash
chmod +x lumibox_linux_amd64
./lumibox_linux_amd64 -listen 127.0.0.1:8650 -data ./data
```

| Flag | Environment | Description |
| --- | --- | --- |
| `-listen` | `LUMIBOX_LISTEN` | Listen address, default `127.0.0.1:8650` |
| `-data` | `LUMIBOX_DATA` | Data directory, default `data` |
| `-public-url` | `LUMIBOX_PUBLIC_URL` | Public URL such as `https://files.example.com`, used for origin checks and secure cookies |
| `-alt-urls` | `LUMIBOX_ALT_URLS` | Alternate addresses: other addresses that also open this site (for example `https://cn.files.example.com` relayed through another machine), separated by spaces or commas, up to 10. Each must use https and be the public URL's domain or a subdomain of it, so passkeys keep working on them. With single sign-on, register the callback URL of every address at the identity provider; copied share links use the address you are on |
| `-trusted-proxies` | `LUMIBOX_TRUSTED_PROXIES` | Trusted reverse proxy addresses or ranges, comma separated; only their `X-Forwarded-For` is honored. Required when there is a reverse proxy in front, see [Serve it over HTTPS](#serve-it-over-https) |
| | `LUMIBOX_MANAGED_BY` | Name of the deployment tool that manages this instance (Hostower sets `hostower`). When set, Lumibox only checks for new versions and leaves updating to that tool |
| | `LUMIBOX_MASTER_KEY_FILE` | Master key file for the credential store. If unset it is generated in the data directory; moving it elsewhere is recommended |
| | `GOMEMLIMIT` | Memory use at which Lumibox starts reclaiming memory aggressively, such as `900MiB`. Defaults to three quarters of the container's memory limit, or of the machine's memory when there is none |

`SHA256SUMS` on the releases page lists the checksums of every file. Forgot the password: `lumibox admin -data ./data reset-password <username>`.

## Updates

**Settings → Updates** shows the current version and the latest version on the releases page, with a **Check for updates** button, and lets you choose how to update:

- **Manual** (default): checks every 6 hours; a new version is only announced there, and the update starts when an administrator clicks **Update now**.
- **Automatic**: checks every 6 hours and updates as soon as a new version is found.

An update downloads the program for this platform and its signature (`.sig`) from the release, verifies the signature with the release public key compiled into the build, and checks that the program reports the version shown on the release page. Only then is it placed under `update/` in the data directory, and the service stops gracefully and switches over in place. The original program file is never modified: on every start the original program re-verifies the new version and hands over to it, so a recreated container still runs the updated version. If the new version fails to start, it is discarded on the next start and the previous version keeps running. The data directory must allow executing programs (not mounted `noexec`).

When a new version changes the database schema, it first saves a copy of the database under `snapshots/` in the data directory (the latest 3 are kept, also when you update by changing the image), and doesn't upgrade if the copy can't be written. If the new version changed the schema but never started successfully, going back to the previous version (v0.2.0 or later) restores that copy automatically, and the database that didn't work is kept as `lumibox.db.failed-…`. Once a new version has been running, going back does not restore anything automatically, because the copy lacks everything since: stop the service, delete `lumibox.db`, `lumibox.db-wal` and `lumibox.db-shm` (save them elsewhere first), copy the snapshot taken before the upgrade to `lumibox.db`, and start again.

Only official release builds update themselves (Linux and macOS). Self-built binaries, development builds and Windows can check for updates but must be replaced by hand. After an update, hard-refresh pages that are already open (`Ctrl+F5`).

## Connecting AI clients and other apps (MCP, HTTP API)

Create one token per app under **Settings → App access**; it can be limited to one or more folders, made read-only and given an expiry. You can change any of that later (the token stays the same, so nothing needs to be set up again in the app) and revoke it at any time. A token never has more access than the user who created it, and it can't touch the account, password, two-step verification, users or storages: those can only be managed in the web interface. So that tokens and file contents can't be intercepted or tampered with on the way, tokens only work over HTTPS (see **Serve it over HTTPS** above) and requests over plain connections are rejected; the only exception is a program on the same machine connecting to Lumibox directly.

The same token works in two ways:

- **MCP**: Lumibox includes an MCP server (Streamable HTTP) at `https://your-host/mcp`.
- **HTTP API**: send `Authorization: Bearer lbx_…` with each request to call the file, upload, download, search, share, task and offline-download endpoints, for scripts, automation tools and other apps. See [docs/api.md](docs/api.md) for the endpoints a token can call.

```sh
curl -H "Authorization: Bearer lbx_…" "https://files.example.com/api/v1/fs/list?path=/"
```

MCP client configuration:

```json
{
  "mcpServers": {
    "lumibox": {
      "type": "http",
      "url": "https://files.example.com/mcp",
      "headers": { "Authorization": "Bearer lbx_…" }
    }
  }
}
```

Tools: browse, get info, search, read files (up to 1 MiB) and get download links; create folders, write files (up to 32 MiB), rename, copy, move, delete and start offline downloads; manage shares and tasks. When an administrator enables **Allow changing settings** on a token, it can also read and change site, guest, link, task and search settings, enable or disable storages, rebuild the search index and revoke all signed links. No tool can touch credentials, and tokens of non-admin users cannot open password-protected folders.

## Documentation

| Document | Contents |
| --- | --- |
| [docs/api.md](docs/api.md) | HTTP API (Chinese) |
| [docs/design.md](docs/design.md) | Design (Chinese): storage drivers, downloads and signed links, encryption, permissions, tasks, previews, and known limits |
| [CHANGELOG.en.md](CHANGELOG.en.md) | Release history |
| [SECURITY.en.md](SECURITY.en.md) | How to report security issues privately |
| [AGENTS.md](AGENTS.md) | Project rules (Chinese) for people and AI coding assistants alike |

## Development

```bash
cd web && npm ci && npm run build && cd ..   # build the front end (embedded into the binary)
go run ./cmd/lumibox -dev                    # development mode, loopback only
go test ./...
go run ./tools/hygiene                       # repository hygiene: secrets, non-reserved IPs, non-example domains
go run ./tools/i18n                          # missing translations
node tools/release/check.mjs                 # version and release notes
cd web && npm run dev                        # front end with hot reload
```

Enable the pre-commit checks with `git config core.hooksPath .githooks`. Builds need only Go and Node; `CGO_ENABLED=0` works. The project rules — security invariants, compatibility, repository hygiene, i18n and versioning — are in [AGENTS.md](AGENTS.md); `CLAUDE.md` pulls in the same rules for Claude Code.

Releases are cut by pushing a `vX.Y.Z` tag: the [release workflow](.github/workflows/release.yml) builds the binaries, signs them with the release key, publishes them with `SHA256SUMS` and pushes the multi-arch image.

## Known limitations

- The online-drive drivers (OneDrive, Google Drive, Dropbox, Aliyun Drive, Baidu, Quark, 115, 123 Pan, Tianyi) have been tested against simulated servers, not real accounts.
- WebDAV locks are kept in memory and are lost on restart.
- After a pause or restart, built-in HTTP downloads can continue from a verified checkpoint if the source supports byte ranges and the file is unchanged. Without a usable checkpoint or a reliable way to identify the file version, the download starts over.
- Password-protected archives can't be browsed or extracted online; PowerPoint files are download-only.
- The server emits Chinese source strings only; the interface translates them for display.

## License

[AGPL-3.0-only](LICENSE). Features are modeled on [OpenList](https://github.com/OpenListTeam/OpenList); Lumibox is not affiliated with it.

Storage-service icons in the interface only identify each service and remain trademarks of their owners. They are redrawn to one size as SVG, based on [Simple Icons](https://simpleicons.org) (CC0), on vector logos the vendors publish (including the AWS Architecture Icons and official logos on Wikimedia Commons), or, where no vector is published, on the vendor's official app icon.
