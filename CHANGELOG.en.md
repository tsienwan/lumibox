# Changelog

[简体中文](CHANGELOG.md) | **English**

Versions follow [Semantic Versioning](https://semver.org/). Each release groups the changes users will notice; the newest release is at the top.

## v0.1.8

- **Security update**: built with Go 1.26.12, with golang.org/x/net and go-jose (used to verify single sign-on) upgraded to fix their newly disclosed vulnerabilities (GO-2026-7049, GO-2026-7051, GO-2026-7052, GO-2026-6810, GO-2026-6812, GO-2026-6813). Please update soon.

## v0.1.7

- **Connect other apps with API tokens**: **MCP tokens** in settings are now **API tokens**. The same token works for AI clients over MCP and for the HTTP API with `Authorization: Bearer`: browse, upload and download (including chunked uploads), search and organize files, and manage shares, tasks and offline downloads; an administrator's token with **Allow changing settings** can also change settings. Tokens can still be limited to a folder, made read-only, given an expiry and revoked at any time; the account, password, two-step verification, users and storages can only be managed in the web interface. A new token comes with a curl example; see `docs/api.md` for the endpoints it can call.
- **API tokens and WebDAV only work over HTTPS**: on a plain connection, tokens, app passwords and file contents can be intercepted and tampered with, so requests over plain HTTP are now rejected (except direct connections from the same machine). **If you mount WebDAV or connect MCP with an `http://` address, switch to the https address after updating**; a reverse proxy must send `X-Forwarded-Proto` (Caddy does by default; with nginx add `proxy_set_header X-Forwarded-Proto $scheme;`). The settings page warns when opened over plain HTTP.

## v0.1.6

- The Baidu Netdisk storage icon now matches the official Netdisk logo (the Baidu search logo was used by mistake).
- When no storage is mounted yet, the hint on the Files page sits in the middle of the file box instead of at the top.
- Tables inside cards, such as on the Users page, no longer show square corners; the header follows the card's rounded corners.

## v0.1.5

- **Instances managed by a deployment tool no longer update themselves**: when the `LUMIBOX_MANAGED_BY` environment variable is set (instances installed by Hostower get it automatically), Lumibox only checks for new versions, offers neither “Update now” nor automatic updates, and the update page points to where it was deployed; a version it downloaded earlier is discarded on start. The version Hostower shows now always matches the one running, and updates no longer happen twice.

## v0.1.4

- **Browser tab shows the name and icon**: pages before sign-in (including the create-administrator page) now show Lumibox and its icon in the browser tab instead of a blank one. A site name and logo, when set, are still used instead.

## v0.1.3

- **Setup uses a token**: on first start the log prints only a setup token (the line starting with `初始化令牌：`) instead of a link with an address. Open the web page and enter the token, a username and a password in the create-administrator form; the address no longer matters. The setup page no longer carries instructions.

## v0.1.2

- **Easier first setup**: opening the setup page without a token now explains where to find the setup link (with Hostower, Docker Compose, docker run or the binary), and you can paste the whole link from the log straight in, even if it starts with localhost. The create-administrator form lets you switch to a different link.
- **Fixed**: pasting the setup link into a tab that already had the setup page open (so only the part after # changed) left the page without the token, still asking for the link from the log.

## v0.1.1

- **Security**: upgraded three dependencies with known vulnerabilities. The SMB driver now uses the maintained go-smb2 fork (the old library could read out of bounds and crash on a malicious directory listing); brotli (excessive memory use when decompressing brotli data in 7z archives) and klauspost/compress (crafted data could cause a crash) are on their fixed versions. Usage and configuration are unchanged.

## v0.1.0

The first release.

- **Storage**: local folders; S3-compatible object storage with presets for ten providers; WebDAV, SFTP, FTP, SMB; OneDrive, Google Drive, Dropbox, Aliyun Drive, Baidu Netdisk, Quark, 115, 123 Pan, Tianyi Cloud, another OpenList / AList server; aliases. Credentials are stored encrypted. Storage types are grouped when adding one, and each storage can have its own icon and color.
- **Encrypted storage** compatible with rclone crypt. New encrypted storages get a random salt, and the form can generate a random passphrase.
- **Online preview** of video (HLS, subtitles, quality switching), audio, images (including HEIC), PDF, Word / Excel, Markdown, code and text, and browsing archives — encrypted files included.
- **File management**: list and grid views with select all, a right-click menu with details, edit storage and change icon in place, double-click to open, resumable uploads, copy and move across storages, batch rename, extraction, search and offline downloads.
- **Sharing, permissions and sign-in**: shares with passwords and expiry; users, groups, path rules, folder passwords, guest access; two-step verification, passkeys and OIDC. The sign-in page shows neither the program's name nor its logo.
- **Site name and logo**: administrators can set the site name and upload a logo, used in the sidebar and as the browser tab icon.
- **AI clients**: a built-in MCP server with separate, revocable tokens.
- **Operations**: backup and restore, signed self-update (manual or automatic), gzip-compressed assets, dark and light themes, English and Simplified Chinese.
- Official binaries for Linux, macOS and Windows, and a multi-arch image at `ghcr.io/tsienwan/lumibox`.
