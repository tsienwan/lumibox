# Changelog

[简体中文](CHANGELOG.md) | **English**

Versions follow [Semantic Versioning](https://semver.org/). Each release groups the changes users will notice; the newest release is at the top.

## v0.8.0 · 2026-12-28

### Download tasks

- Pause queued or running downloads and continue them from the task list. Built-in HTTP downloads resume from a verified offset when the source supports it and the file is unchanged. External downloaders continue the original task.
- Remove finished entries while keeping files saved to the drive. Lumibox asks before cleaning up temporary files. Aleph v0.26.0 can also view and control these tasks.
- Other queued tasks can use available slots while a downloader acknowledges a pause.

### Video playback

- Short player probes and seeks now request only the relevant range from the drive, reducing unnecessary traffic.

## v0.7.0 · 2026-12-25

### Offline download receipts

- Apps that submit a single link or torrent file over HTTP can use an `Idempotency-Key` to recover the task number and creation time if the response is lost. Concurrent requests and retries after a restart create only one task when the account, key and request match.
- Lumibox checks current access to the destination on each lookup. Apps can also send the original path to verify that it still points to the same folder. Reusing a key with different download settings returns a conflict.
- Clearing a task keeps its key reserved, so repeating the request cannot start another download. To resume a failed or canceled download, choose **Retry** in **Tasks**.
- Clients can check `offline_receipt` in the response to `GET /api/v1/token` for [receipt support](docs/api.md). Requests without a key keep their previous behavior and response format.

## v0.6.0

### Offline downloads

- A default download tool is now optional. Lumibox tries your preferred tool first, then chooses an enabled tool that can handle the link or torrent. It supports qBittorrent 5.3.1 and can track hybrid v1/v2 torrents.
- After a restart, Lumibox picks up downloads in external tools. It waits up to five minutes for an unavailable tool and checks three times before restarting a missing download. Built-in HTTP downloads still start over.
- If a download finishes but some files cannot be saved to your drive, Tasks shows how much temporary space they occupy. Fix the storage issue and choose **Retry** to save the remaining files. Deleting the task frees the temporary space.
- Retrying a canceled task downloads it again and compares the files at their actual destinations. Lumibox skips identical files, restores missing ones and saves a separate copy if the contents differ. Verification requires read access and uses bandwidth on remote drives.
- Canceling or deleting a task also removes it from the download tool. If cleanup fails during cancellation, Lumibox warns you and clears the old task and any files it wrote later before retrying. Changing other settings now preserves the temporary folder. Built-in downloads always use the local path.

### Organizing files

- HTTP clients can pass `place` when submitting an offline download. Lumibox names films, series, comics and novels by title, season, episode, volume or chapter as it saves them. Omit the rule to keep the original names.
- The batch rename API accepts `inside` to rename a folder and its contents together. Share and upload links follow the new paths. Compatible S3 configurations can copy directly to the final location, including through aliases and encryption layers.
- S3 now uses server-side multipart copies for large renames, moves and copies, including files over 5 GiB. If Lumibox cannot verify an existing copy after an interruption, it keeps both files for you to review.
- When you add local storage, Lumibox can create the final folder after you confirm. It stops if the parent is missing, a storage folder has disappeared or it cannot verify the mount in a container.

### Data and permissions

- Offline downloads only save regular files from the task folder. Links pointing outside it are skipped. Lumibox checks permissions again when it needs a different name to avoid a collision.
- Deleted user, group, access rule, storage and task IDs stay retired. Restoring a backup takes the previous database’s highest known IDs into account and leaves a gap of 1,000. IDs may also jump ahead by 1,000 when an upgrade cannot recover their history.
- An interrupted backup restore continues at the next startup. Lumibox tells you when a user or group disappears while you are editing it. If a selected group no longer exists, saving the user leaves all their settings unchanged.
- Official container images use the same Linux binaries as the release page. The build checks the signature, architecture and version of each amd64 and arm64 binary before packaging it.

## v0.5.0

### New

- API tokens and app passwords can now be edited after you create them: the name, the folders they can reach, whether they are read-only, whether they may change settings, and when they expire (the last two apply to API tokens only). The token itself stays the same, so apps that use it keep working, and changes take effect right away. You confirm your identity first, and the activity log records what changed.

### Improved

- When you turn on "Read-only", "Allow changing settings" is dimmed and says why it can't be selected.

### Security

- An API token limited to certain folders no longer sees the names of neighboring files and folders when it lists a parent folder over MCP. Before, it could see names and sizes but could not open anything.
- Older tokens marked both "Read-only" and "Allow changing settings" can no longer read settings through the HTTP API either, matching MCP.
- When an encrypted or password-protected folder sits above a user's root folder, its name is no longer shown to that user.

### Fixed

- After an administrator changes a user's root folder, tokens and app passwords list only the folders they can really reach, and editing the note on an older share or file request no longer points the link at a different folder with the same name.
- If a folder name ends with a space, a new token is no longer limited to the neighboring folder without the space.
- When a user's root folder is inside an encrypted vault, music playing from it now stops once the vault is locked.
- With two windows open, revoking a token in the older one can no longer remove a token you just created in the other. The same goes for app passwords.

## v0.4.5

### Fixed

- When an upload that replaces a file is interrupted or canceled halfway, the original file is no longer lost or cut short. If the connection dropped during a WebDAV upload, the half that had arrived could be taken for the whole file and replace the original. Copying a file over WebDAV no longer leaves an incomplete copy either if reading the source stops halfway.
- Canceling at the last moment while replacing a file on FTP, SMB or WebDAV storage no longer loses both the old and the new copy. If an FTP server (or some SFTP servers) deletes the old file but then refuses to rename the new one, the new content stays in the same folder and the error tells you its name.
- When you replace a file on Quark Drive and the service doesn't confirm whether the old file was deleted, the newly uploaded copy is now kept. Before, both copies could be lost.
- Replacing a file on SMB now happens in one step instead of deleting the old file first. If it can't be replaced, the old file is still there.
- Canceling a write to WebDAV, FTP or SMB storage no longer leaves a temporary file in the folder.
- If a file has already been replaced when you cancel, this is no longer reported as a failure.
- An FTP server that disconnects during sign-in can no longer make Lumibox quit.
- Error messages that contain a colon no longer show Chinese text in the English interface.

## v0.4.4

### Improved

- Pages no longer draw one thing and then change it once the data arrives. Your favorites are in the sidebar and above the file list from the start instead of pushing everything down a second later; the toolbar keeps its buttons in place when you open another folder; storages, users, permissions, usage and settings appear complete.

### Fixed

- Resetting a password from the command line while someone was renaming or moving a folder in the browser could make either of them fail with "database is locked". They now wait for each other.

## v0.4.3

### Security

- A maliciously crafted GIF, MP4 or 7z file of only a few dozen to a couple hundred bytes no longer brings down the whole server; only that file fails to open. Anyone who can add files could trigger this, so **please upgrade soon**.
- A flood of sign-in requests no longer exhausts memory: password checks are queued, and one source gets only 5 guesses no matter how many requests it sends at once. A whole IPv6 /64 network counts as one source. Entering the old password wrong 5 times in a row when changing your password pauses attempts for 5 minutes.
- Opening HTML or SVG files from a WebDAV address directly in a browser now only downloads them, so scripts inside can't run as part of your site.
- Deny rules and folder passwords now ignore letter case, so they can't be bypassed by changing the case of a path on storages that ignore case, such as Windows, macOS, SMB, OneDrive and Dropbox. If a folder contains both Secret and secret, restricting one restricts the other as well.
- Moving files to another folder now also requires the read permission, as copying already did. Previously a file you weren't allowed to read could be moved elsewhere and opened.
- Playlists no longer hand out working download links to files in password-protected folders or locked vaults that you haven't unlocked.
- API tokens limited to certain folders can only see and change shares and tasks within those folders, in both the HTTP API and MCP. Download links and playlists they sign reach only those folders too. Links issued before the upgrade keep their old reach until they expire; you can revoke all signed links in Settings.
- Search through MCP follows the same rules as search on the web page and no longer lists names of files you can't see.
- **If a reverse proxy sits in front, register its address** (`LUMIBOX_TRUSTED_PROXIES`; the README explains how to find it). Without it everyone counts as the same source, and a few wrong passwords from one person lock everybody out for a while. The log and the admin's Settings page now warn about this and show the address to add. The visitor's address is also recognized when the proxy adds it as a separate header line or includes a port, so it can't be forged.
- Someone repeatedly submitting passwords for shares, folders or upload links can no longer keep other people from signing in.
- Single sign-on must be finished in the browser that started it. An identity already linked to another account is no longer moved over; unlink it from the original account first.

### Improved

- **A new look**: buttons, search boxes, drop-downs, the selection bar, the mini player and pop-up menus are rounded clear glass, and related buttons share one piece. On phones, the bottom bar is a capsule floating above the page.
- **Sign-in page**: the theme button is at the top right, and the language button below the form shows the current language.
- **Quick jump now says what it is**: on a computer it was a magnifier next to the logo, easy to confuse with searching the current folder. It is now a bar below the logo labeled "Quick jump Ctrl K".
- The close button in dialogs and previews is now a round glass button, and opening them with a mouse or a finger no longer leaves a blue outline on their buttons. The outline still shows when you use the keyboard.
- Hover tips now match the rest of the interface.
- Uses less memory: generating many large thumbnails, uploading several large avatars or opening very large archives at once is queued by memory use (after 30 seconds, opening an archive asks you to try again later), so a 1 GB machine is no longer killed for it, and keeping the Files page open no longer uses more and more memory. Avatars and the site logo are limited to 24 megapixels. Set `GOMEMLIMIT` to choose your own memory limit.
- Faster: scrolling the photo view on a phone is smoother; searching a large index no longer makes other people wait to open folders; folder, photo, search and share lists are sent compressed, so folders with thousands of items open faster on mobile networks; finding duplicates among many small files uses much less CPU.
- Archives with too many entries (over 100,000) or folders nested too deeply, and 7z and RAR archives that need too much memory to extract, now say so. Password-protected 7z archives are reported as such.

### Fixed

- Files inside tar, tar.gz and rar archives are no longer cut off when you open or download anything but the smallest ones, and 7z archives with an uncompressed header now open.
- Linking single sign-on from another address, such as a LAN address, now tells you which address to open and gives you a link, instead of failing afterwards with an "expired" message.
- In grid view, jumping to the same file twice no longer scrolls past it.

## v0.4.2

### Improved

- **Unlock while choosing a folder**: when the folder picker reaches a locked vault or a folder with a password, it now says you need to unlock it to look inside or add files, with an "Unlock" button right next to it. Verify it's you and keep choosing, without leaving the form you were filling in. Before, there was only a line of red text that looked like an error.
- The folder picker no longer repeats the path you already picked in the bottom left corner. The path is shown only when the chosen folder isn't visible in the list, for example because it doesn't exist yet.

## v0.4.1

### Improved

- **One search button on phones**: "Jump" is gone from the bottom bar. The magnifier at the top opens a single search page that takes you straight to files, pages and settings, or searches the current folder or all files. "Cancel" on the results page brings you back to the folder you started from.
- The search page on phones has a new layout: favorites and storages are two columns of cards, and recent files show the name and the path on separate lines. Long names wrap instead of being squeezed onto one line and cut off.

### Fixed

- On phones, the bottom of the search page was hidden, and the last few rows couldn't be scrolled into view while the keyboard was open.
- On phones, rows on the search page stayed gray after you touched them.
- A storage you had opened recently disappeared from "Storage" on the search page (quick jump, Ctrl K, on a computer).

## v0.4.0

### Added

- **Pick folders instead of typing paths**: folder settings, permission rules, the root folder of users and guests, mount locations, encryption layers, aliases and indexing all let you browse the folder tree, search it, and create a folder on the spot. You can still paste a path. Copy, move, extract, upload links and schedules use the same picker. Paths on the server's own disk are still typed in.
- Offline downloads let you choose the destination folder.
- Hide rules, files to skip in scheduled syncs, and allowed types for upload links now have common choices above the text box: click one to add it, click again to remove it.

### Improved

- Checkboxes and multi-select options look the same everywhere and are easier to tap on a phone. Clicking one with the mouse no longer leaves a focus ring.
- The dialogs for new permission rules and folder settings are laid out properly on phones.

### Fixed

- When an admin whose root folder isn't `/` saved a schedule again, previewed it, or turned it off and on, the root was added to its folders a second time, which usually ended in "not found".
- The same happened when such an admin edited other people's shares or upload links under "All": upload links failed with an error, while shares silently pointed to a folder that doesn't exist and stopped opening.
- In Settings, the dialogs for new app passwords and API tokens were cut off halfway.

### Check after upgrading

- If you have admins whose root folder isn't `/`, look through the shares they edited under "All" and the schedules they edited, and pick the folder again where it's wrong.
- If you call the API directly: when saving back a share or upload link listed with `all=1`, pass `all=1` as well. Folders in the schedules API are now always counted from the top of the drive. See `docs/api.md`.

## v0.3.2

### Fixed

- **Renames that only change upper or lower case could lose a file**: on a case-sensitive disk (most Linux servers), renaming `a.txt` to an existing `A.txt` overwrote the latter, without putting it in the trash. You now get "already exists". This affected local folders and case-sensitive SMB shares; the same check now covers other OpenList / AList servers and Google Drive too.
- When a WebDAV client changed only the case of a file name on case-insensitive storage (SMB, OneDrive, Dropbox, Windows and macOS disks), the file was deleted, going to the trash where there is one. It's now simply renamed.

## v0.3.1

### Security

- **Folder passwords survive renames and moves**: renaming or moving a password-protected folder used to leave the password on the old path, so anyone who could see the parent folder could open it without one. The password, hide rules, readme and deny rules now go with the folder, whether you rename it in the browser, in a batch, over WebDAV, through the API or an AI tool, move it to another storage, or change the mount path. If they can't be carried over, the folder isn't touched and you're told why.
- Files deleted from a password-protected folder still need the password after the folder is renamed, and so do items restored under a new name.

### Improved

- When you rename something in place, its allow rules, shares and upload links follow and keep working. They don't follow a move to another folder, so set those again.
- Restoring from the trash puts files back into the renamed folder instead of recreating one with the old name.
- If a move would merge two folders with the same name but different passwords, it stops and asks you to rename one first.

### Check after upgrading

- Folders you renamed or moved before this version don't get their password back automatically. Go through Folder settings and Permissions and correct any entry that still has the old path.
- Each browser has to enter folder passwords once more.
- Settings still can't follow changes made outside Lumibox (in the cloud drive's own app or on the server's disk); update the path by hand.

## v0.3.0

### New

**Find files faster**

- **Quick jump**: press `Ctrl+K` (`⌘K` on a Mac), click the magnifier at the top of the sidebar, or tap Jump at the bottom on a phone, then type a few letters to go straight to a folder, file, page or setting.
- **Favorites**: folders and files you star open directly from the sidebar and the home page (at the top of Files on a phone). Drag to reorder; favorites follow when an item is renamed or moved.
- **Recent**: carry on with videos, audiobooks, PDFs, e-books and comics you left halfway, and find files you opened or added recently. Only you can see it; you can clear it or turn it off.
- **Search filters**: filter by type, size, date and folder, sort by relevance, date, size or name, and rename, move, share, delete or star right from the results.
- **Keyboard only**: press Space to preview; arrow keys, Home / End and Page Up / Down all extend the selection with Shift. Press `?` on any page for the list of shortcuts.

**Photos, books and music**

- **Photos by month**: switch a folder to the Photos view to see its images and videos, subfolders included, grouped by the month they were taken. Drag the timeline on the right to jump to a month.
- **Photo info**: see when a photo was taken, the camera and lens, aperture, shutter speed, ISO, dimensions and coordinates. Share pages and guests never see coordinates.
- **E-books and comics**: EPUB, CBZ and CBR open in the browser, with a table of contents, text size, page color, paged or scrolling layout, and single-page, double-page, right-to-left and long-strip modes for comics. Your place is remembered.
- **Music keeps playing** when you close the preview, change folders or switch pages, with repeat all, repeat one, shuffle and lock-screen controls.

**Tidy up and save space**

- **Version history**: when online editing, an upload with the same name or a sync overwrites a file, the old copy is kept. Preview, download or restore it from the file's Details. By default 10 versions per file are kept for 30 days; drives with their own trash don't keep versions.
- **Space usage**: right-click a folder to see which subfolders take the most space, and select and delete from the 100 largest files.
- **Find duplicates**: files with identical content are grouped; choose which copy to keep and delete the rest in one go. Nothing is downloaded from online drives; files that can't be compared are only counted.
- **Compress to a folder**: zip the selected files and folders on the server and save the archive to any folder, with progress and cancel.

**Sharing and transfers**

- **Share visits and QR codes**: see when someone opened a share and which files they downloaded, with daily counts for the last 30 days. Shares and upload links can both show a QR code.
- **Save from your phone's Share menu**: on Android, install Lumibox to the home screen and pick it from Share in your gallery or file manager. Not available on iPhone.
- **Checksums and download commands**: compute SHA-256 and MD5 in Details; Copy download command gives you curl, wget and aria2c commands with links that expire.

**Operations**

- **Speed limits**: set separate caps for downloads, uploads and background tasks, all day or only during certain hours. Changes apply at once.
- **Traffic**: see how much data passes through the server each day, by storage, user and entry point. Set a monthly allowance to be notified when it is nearly used up and when it runs out.
- **Notifications in the browser**: turn them on on any phone or computer and that device receives them, with no extra app and even when the browser is closed. On iPhone and iPad, add Lumibox to the home screen first.
- **Safer sync**: write skip rules; preview what will be added, updated and deleted before saving; when a run would delete too much at once, it stops and notifies you to confirm first.

### Improved

- The strip of small images in a shared gallery now loads thumbnails instead of every original.
- The share page is laid out better on phones: the path sits below the title, and list actions are in a menu.
- Renamed and moved files can be found at their new location right away, without waiting for the next reindex.

### Fixed

- Audio that was already in the browser cache showed a length of 0:00 and couldn't be seeked.
- An upload to a WebDAV storage that stopped halfway left a temporary file on the other side.
- Opening one of the later settings sections on a phone didn't scroll the section bar to the selected item.
- In English, storage types in the phone list and the names of some background tasks were still in Chinese.

### Before you upgrade

- The first start upgrades the database and keeps your data. If the new version fails to start, going back to v0.2.0 restores the snapshot taken before the upgrade automatically.
- Version history is on by default. Old versions are kept in the trash folder and take some extra space; change how many and how long, or turn it off, in Settings → Version history.
- Existing sync tasks that also delete extra files now stop for confirmation when a run would delete more than half of the files in the destination.

## v0.2.0

### New

- **Trash**: deleting files on local folders, SFTP, FTP, SMB and WebDAV no longer removes them for good. They go to the trash first, where you can restore them, delete them permanently or empty everything; they are cleaned up after 30 days by default (configurable). If you delete something by mistake, undo it right from the message that follows. Object storage has to copy a file in full to move it, so its trash is off by default and can be turned on in the storage's settings; drives with their own trash keep using that. The confirmation says whether files go to the trash or can't be recovered, and if a file can't be moved to the trash you get an error and nothing is deleted.
- **Upload links**: give someone a link and they can upload to a folder you choose, no account needed. Set a password, expiry, largest file size, total count and size, and accepted types. Uploaders can't see what's in the folder; files with the same name are renamed, never overwritten. Manage them under Share → Receive, or create one from a folder's menu.
- **Schedules**: sync a folder one way to another storage, back up Lumibox to a storage (keeping the latest few), or rebuild the search index at set times, or run any of them by hand. Sync only adds and updates by default; if you also want extra files in the destination removed, they only go to the trash, a cap limits how many can be removed at once, and nothing is removed when the source is empty or offline.
- **Activity**: admins can see who did what and when, and whether it came from the web, an API token, an AI client or WebDAV (sign-ins, file changes, shares, users and permissions, storages, settings). It can be filtered and is kept for 180 days by default. Passwords, tokens and links are never recorded.
- **Notifications**: storage down or back, failed tasks, finished offline downloads, files received through a link, and repeated failed sign-ins can be sent to a webhook, Telegram, Feishu or email, each with its own switch. Set them up in Settings → Notifications.
- **Alternate addresses**: open the same site from several addresses, for example through a relay for places with a poor connection. Register up to 10 with `-alt-urls` or the `LUMIBOX_ALT_URLS` environment variable; each must be https and use the public address's domain or a subdomain of it. You sign in once per address, and passkeys work on all of them.
- **Snapshot before upgrades**: when a new version changes the database schema, a copy of the database is saved under `snapshots/` in the data directory first (the latest 3 are kept). If a future version changes the schema but fails to start, going back to this one restores the copy automatically.

### Improved

- Rebuilding the search index is about ten times faster: 20,000 files take 0.6 seconds instead of 6, or 0.1 when nothing changed. Browsing folders with many files is lighter too.
- Storages that failed to load retry on their own; you no longer need to disable and enable them.

### Security

- **Locked vaults can no longer be bypassed**: with idle auto-lock on, an admin who knew a path could still copy, rename, delete or share files inside a locked encrypted storage, and copying a parent folder as a regular user skipped the check too. All of these now require unlocking first.

### Fixed

- One failing storage (an expired drive sign-in, for example) stopped indexing, so nothing after it could be found in search. It is now skipped and listed among the task's failures while the others are indexed, and its existing search results stay.
- After deleting a folder with Chinese characters in its name, the files in it stayed in search results.
- Searching inside a folder could miss files when there were too many matches elsewhere.
- Resuming an upload after a refresh, or uploading the same file from two tabs, could crash the program; finishing twice wrote the file twice; and slow uploads of large files were cleaned up after a day.
- Admin requests did more and more repeated identity checks the longer the program ran.
- The single sign-on callback URL shown in Settings had an extra part, so sign-in failed if you registered it as shown.
- A few error messages always appeared in Chinese in the English interface.

### Before you upgrade

- The first start upgrades the database automatically and your data keeps working. v0.1.38 and earlier don't recognize the new schema and don't restore the snapshot on their own: to go back, put the copy from `snapshots/` in place by hand as described under Updates in the README.
- API change: `/api/v1/fs/remove` and the MCP `delete` tool now move files to the trash first; add `"permanent": true` to the API call to delete for good.

## v0.1.38

- **Faster to open**: the page's scripts and styles are now compressed with Brotli, so the first visit (and the first one after each upgrade) downloads about 20% less. The components for HEIC images and PDF previews are smaller too; HEIC decoding is down by about a quarter. This applies over HTTPS; plain `http://` with an IP address still uses gzip.
- These files are compressed at build time, so the server no longer does it on the fly; the program file is about 5 MB larger as a result.

## v0.1.37

- **App passwords and API tokens can be limited to several folders**: choose "Specific folders" when creating one and add as many folders as you need (up to 20). A folder includes everything inside it, so its subfolders don't need to be added: duplicates and folders already included are refused with an explanation, and adding a folder that contains chosen subfolders tells you first and then merges them into one entry. Existing app passwords and tokens keep working.
- **Pick the folders from a tree**: besides typing a path, you can expand the folder tree and click. Chosen folders are checked, included ones are marked "Included", and clicking a chosen folder removes it.
- API change: in `/api/v1/token` and the token and app-password lists, `path` is now `paths` (an array).

## v0.1.36

- **Configurable sign-in duration**: in Settings → Sign-in duration, admins choose how long a device may be idle before it is signed out and how long a sign-in may last at most; either can be set to no limit (stay signed in indefinitely). Changes apply right away to devices that are already signed in. The defaults are still 7 days idle and 30 days at most.
- **"Stay signed in" on the sign-in page**: if unchecked, you're signed out when the browser closes and after at most 12 hours of inactivity; only when checked do the settings above apply.
- **Sign-in credentials are replaced automatically**: every 12 hours. If someone uses an old one, the sign-in ends immediately on both sides. Even when staying signed in indefinitely, a stolen cookie stops working soon.
- **See and sign out devices**: Settings → Sign-in security → Signed-in devices lists each sign-in's browser and system, IP, sign-in and last-active time. Sign out any one of them, or all others at once.
- **Sensitive actions ask you to verify again**: turning on authenticator codes, adding or removing passkeys, creating app passwords and API tokens, linking single sign-on, and admin changes on the web ask you to verify (passkey, code or password) if it's been more than 10 minutes, then continue automatically. After upgrading, the first such action asks once.
- The version in the menu no longer shows as "vv0.1.35".

## v0.1.35

- On iPhone, tapping a text field (the PDF page number, search boxes, forms) no longer makes Safari zoom in: text fields on phones now use 16px text, and pinch zoom still works.

## v0.1.34

- On iPhone the page now fills the whole screen and keeps clear of the rounded corners, the status bar and the home indicator: bottom sheets no longer lose their lower corners, and the tab bar, the selection bar and the preview toolbar no longer sit on the home indicator.

## v0.1.33

- In the PDF preview toolbar, the zoom level and the page number now line up with the icons and the page count; they used to sit too high.
- On phones, an icon button you tapped no longer keeps a highlight that made it look still selected.

## v0.1.32

- **A new layout on phones**: below 860px wide there is a bottom tab bar with Files, Tasks, Shares and Me; each file row has two lines, the second showing size and modified time; New and Upload live in a floating button in the bottom-right corner; More, the row menu, view, sort, theme and language open as bottom sheets. Long-press a row to start selecting, and download, move and delete appear at the bottom. The desktop layout is unchanged.
- On phones, left and right margins are consistent, buttons and tabs are taller, segmented controls show the selected option with a background and equal-width segments, sheets no longer show the content behind them in light mode, and the users table fits without horizontal scrolling.
- iPhone and iPad no longer show "Upload folder", which they can't do; the share page hint no longer mentions only the right-click menu and toolbar.
- In English, "Same as system" and "Same as browser" are shortened to System and Auto.

## v0.1.31

- **Double-tap the video to skip**: double-tap the left side to go back 10 seconds, the right side to skip ahead 10 seconds, and the middle to pause or play; keep tapping the same side to add 10 seconds each time (+20, +30). A short hint shows on the video, also in fullscreen. A single tap still shows or hides the controls, a double tap no longer triggers a single tap first, and double-tapping no longer zooms the page on phones. iPhone native fullscreen uses the system player and its own gestures. Double-clicking no longer enters fullscreen; use the fullscreen button.
- **Video controls no longer jump around**: when the speed and buffer text changes length, the previous-episode, quality, subtitle and external-player controls stay put; the status uses tabular figures and is truncated when too long. On phones in portrait the video keeps a 16:9 frame.
- **Outbound proxies can have a username and password**: a storage's "Outbound proxy" now has "Proxy username" and "Proxy password" fields. http, https, socks5 and socks5h proxies can authenticate, and the proxy may be on a private network or the public internet. You can also put the credentials in the address (`socks5h://user:password@host:port`, with special characters URL-encoded). API calls, downloads and video playback all go through the authenticated proxy.
- The proxy password is encrypted in the credential store and not shown again after saving; leave it empty when editing to keep it, and clear the username to turn authentication off. Existing settings with only an address keep working.

## v0.1.29

- **Fully downloaded videos no longer look stalled**: once the whole video is buffered, the stats panel and bottom bar say "Fully downloaded" instead of showing "No data for", "loading 0.0×" or waiting for the drive.
- Fixed CI for v0.1.28: a data race in the multi-connection fetch tests; the feature itself was not affected.

## v0.1.28

- **Only one stats panel in the right-click menu**: the player's built-in "Video info" item is gone; it only showed the version and URL, and overlapped "Stats for nerds" when both were open.

## v0.1.27

- **Large files are fetched from the drive over several connections**: for original-quality playback, downloads and copies, the server splits the file into 2 MB pieces and fetches up to 4 at once, which is much faster on lossy links; if the drive doesn't allow parallel connections it falls back to one.
- **Downloads no longer stall halfway**: a drive connection that sends nothing for 10 seconds is dropped and the transfer resumes from where it stopped.
- **"Stats for nerds" for videos**: open it from the player's right-click menu or settings to see video and viewport size, dropped frames, bitrate, codecs, download-speed and buffer graphs, buffered ranges and playback state, with a copy button.
- **Download speed for original quality too**: when the browser plays the file directly, speed is estimated from how fast the buffer grows and the average bitrate, marked with ≈.

## v0.1.26

- **Preview top bar fits on one line on phones**: title, previous, next, download and close share one row, with download shown as an icon, instead of pushing Download and × to a second row.
- **Videos say how long they've waited for data**: when the server hasn't received anything from the drive yet, the player shows "Waiting for the server to fetch from the drive · no data for Ns" instead of a row of zeros.

## v0.1.25

- **Fixed the video notice being squeezed on phones**: the slow-loading and playback-error notice now spans the width with "Got it" below, and no longer overlaps the spinner.
- **Fixed "0s buffered" while playing**: when Safari on iOS doesn't report buffering, it's no longer shown; loading info is also hidden after a playback error.

## v0.1.24

- **Video loading speed**: the player's bottom bar shows how loading is going, and it also appears under the spinner while waiting. Transcoded videos show bytes received per second and how many seconds are buffered ahead; videos the browser plays directly show the buffered seconds and, when the buffer is low, how many seconds of video load per second (above 1× playback won't stall).

## v0.1.23

- **Storage settings redesigned**: the form is split into Basics, Connection, Advanced, and Access and usage; the directory cache fits on one line; "Enable this storage" now sits next to Save at the bottom and explains that disabling unmounts it but keeps its settings.

## v0.1.22

- **Per-storage outbound proxy**: drive and object-storage settings gain an "Outbound proxy" (http, https, socks5, socks5h). When set, that storage's API calls, server-relayed downloads and transcoded video all go through the proxy — useful when the panel's server has a poor route to a drive and you want it to leave from another machine. The address can't include a username or password, so use a proxy that's only reachable on your private network; local and private addresses stay blocked through the proxy too.

## v0.1.21

- **Fixed Quark's low qualities spinning forever**: when a quality the drive marks as HLS is actually a whole video file, it now plays as a video (with seeking) instead of being read as a playlist.
- **Video segments no longer hang**: when a connection to the drive stops sending data, it's dropped and retried after 12 seconds instead of waiting minutes for one segment; prefetching now looks 3 segments ahead with at most 3 connections.

## v0.1.20

- **Smoother playback of cloud-drive transcodes**: the server prefetches the next few segments in parallel, so playback keeps up even when the link to the drive is slow (for example Quark from a server abroad).
- **Fixed low qualities of long videos not opening**: playlists over 2 MB (such as a 2.5-hour 270P) are no longer rejected.
- **The player explains failures and slow loading** — such as an error from the drive or an unsupported codec — instead of spinning forever.

## v0.1.19

- **Quark Drive (cookie) storages stay signed in**: Quark is contacted in the background every half hour so the cookie keeps being renewed, even when the storage isn't used for a long time.
- **You're told when the Quark cookie stops working**: the storage shows as failed with the reason, and admins see a count on Storages in the sidebar plus a one-time notice. It goes back to normal once a working cookie is saved.

## v0.1.18

- **Accounts with an authenticator app must unlock vaults with a code or a passkey**; the sign-in password is no longer accepted for them. Accounts without an authenticator app still use their password (or a passkey, if they have one).

## v0.1.17

- **Unlock vaults with a passkey or authenticator code**: accounts with a passkey can unlock with it (only that account's own passkeys work), and accounts with an authenticator app can enter a code (each code works only once). The sign-in password still works, and failed attempts count toward the same rate limit as sign-in.

## v0.1.16

- **Crypt ciphertext folders are hidden by default**: when a crypt layer is mounted on a folder inside another storage, that ciphertext folder no longer shows up in file lists, search, WebDAV, MCP, shares or zip downloads, so it can't be deleted or changed by accident. It can still be opened directly by its path. To show it, tick "Show the ciphertext folder in file lists" in the crypt layer's settings.

## v0.1.15

- **Redesigned Storage page**: each storage is its own card, with the status next to the mount path, the type, remark and access limits below, and errors in a separate notice.
- **Clearer usage display**: space and this month's Class A and Class B operations each get their own block showing the name and percentage, the amount used and the limit, and a progress bar; on phones each block takes a full row. Counts over ten thousand are abbreviated (1M), and very small percentages show as "<0.1%".

## v0.1.14

- **Redesigned upload panel**: on phones it sits right above the bottom navigation bar at full width, no longer overlapping the file list's border; on desktop it's an opaque card in the bottom-right corner. The header has a status icon, a line with the file count and size (progress and speed while uploading) and an overall progress bar. When everything finishes without errors, it closes after 5 seconds.
- Clicking a blank area of the file list clears the selection.

## v0.1.13

- **Vault auto-lock when idle**: encrypted storage can now set "Auto-lock when idle (minutes)". When set, viewing it on the web requires unlocking with your login password; after that long without activity it locks itself, hiding the contents behind an unlock form. You can also lock it right away with the lock button on the Files page. Unlocking applies only to the current browser's login. Uploads and downloads already in progress, background tasks, API tokens and MCP (AI operations) and WebDAV are not affected.
- **Storage usage and quotas**: when editing a storage you can turn on "Show usage on the Storage page" and set limits for capacity and monthly operations; the Storage page shows progress bars that turn yellow and then red as you approach them. For Cloudflare R2, add a usage token with only the "Account Analytics: Read" permission to see the whole account's space used and this month's operations; the limits are pre-filled with the free tier. Cloud drives show space used and total capacity.
- On phones, the upload menu no longer opens off-screen (on iPhone Safari only a blank edge was visible).
- Button icons in empty states are no longer enlarged (this also affected the folder password unlock form).

## v0.1.12

- In grid view, image thumbnails no longer cover the checkbox in the top-left corner.
- List view now shows image thumbnails too (icon-sized), loaded only when they scroll into view.

## v0.1.11

- **Image thumbnails**: images in grid view now show thumbnails, and the strip at the bottom of the image viewer uses them too instead of loading the originals. Thumbnails are generated by the server and cached (320 px on the long side, stored in `cache/thumbs` in the data directory, up to 512 MB); cloud drives that provide their own thumbnails are used directly. Photos taken in portrait on a phone are rotated upright. Supports JPEG, PNG, GIF, WebP and BMP; HEIC and videos still show an icon for now.
- **Smooth scrolling**: thumbnails load only for images that are actually on screen, not for ones that flash past while you scroll quickly. The first visit to a folder with many images takes a moment while they're generated; after that they come from the cache. Opening an image shows the thumbnail first and sharpens once the original arrives.

## v0.1.10

- **Download as zip**: download a whole folder as a zip, or select several items and download them together (from the context menu or the bottom action bar). Only what you're allowed to download is included; hidden files, files you can't read and locked password folders are left out, and the page tells you how many items were skipped. Up to 10,000 files and 20 GiB at a time.
- **Fuller context menu**: right-click an empty area of the file list to create a folder, upload files or a folder, start an offline download, paste, select all, switch views, refresh, or copy or share the current folder. Right-clicking one of several selected items now applies to all of them, and when they're all files you can download them at once.
- **Fixed in-browser previews of files on object storage and cloud drives**: when a storage had "Redirect downloads to presigned URLs" on (Cloudflare R2, for example), the browser blocked previews of images, videos and text, showing "The browser can't display this image". In-page previews now go through the server; downloads and opening in a new tab still redirect directly.
- The preview's "Open with" menu no longer repeats "Download".

## v0.1.9

**Security** (please update soon)

- **Copy, move, extract and share now check subfolder passwords**: previously only the top folder was checked, so a password-protected subfolder could be copied, moved, extracted or shared as part of its parent. Now every password-protected folder in the tree must be unlocked first (admins are exempt).
- **Shares follow the creator's permissions at every level**: subfolders and files the creator can't see (denied by rules or hidden) are not visible or downloadable through the share either.
- **WebDAV respects folder passwords and hide rules**: WebDAV has no way to enter a folder password, so non-admins no longer see password-protected folders there, and hidden files are no longer listed. Overwriting an existing file with PUT requires delete permission.
- **Folders with separately restricted subfolders can't be renamed, moved or deleted as a whole**: when a subfolder is denied by a rule or a mount is limited to some groups, renaming or deleting the parent would also change content others can't see, so it's now refused with an explanation. Copy and move are checked item by item.
- **Share access counts cover every public endpoint** (open, list, preview, download), counted once per IP per 30 minutes, so the access limit can no longer be bypassed.
- **A successful login no longer resets the failure count**: someone with an account can no longer use their own logins to keep guessing other people's passwords.
- Session cookies are marked Secure behind an HTTPS reverse proxy too, and the backup-restore passphrase is now sent in a request header instead of the URL, so it no longer shows up in addresses and logs.

**Stability**

- The built-in HTTP offline download aborts with an error after 2 minutes without data instead of hanging and holding a download slot.
- Search-index updates after writes go through a bounded queue, so bulk operations no longer start thousands of background jobs at once.
- A failed chunked upload now closes the chunk file it was reading.

**Usability**

- **Sign out**: click your avatar or name at the bottom of the sidebar to open the menu; Settings → Account also has "Sign out".
- **Uploads** keep running when you leave the Files page (to view tasks, shares or settings), and the progress panel stays. When a file with the same name exists you can choose Replace / Keep both / Skip; Keep both saves it as "name (1).ext".
- **On phones and tablets a single tap opens** folders and files; in the image viewer you can pinch to zoom and swipe left or right for the previous or next image.
- **Keyboard**: arrow keys move the selection (Shift extends it), Enter opens, Backspace goes up a level, / jumps to the search box, ? lists all shortcuts; Tab no longer escapes from dialogs to the page behind them.
- The file list refreshes by itself when copy, move, extract and other background tasks finish, and switching folders quickly no longer shows the previous folder's contents.
- The grid view only renders what's visible, so folders with thousands of files stay smooth.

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
