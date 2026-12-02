# Security policy

[简体中文](SECURITY.md) | **English**

Lumibox holds the credentials of every storage you mount. Please report security issues **privately**, not in a public issue.

## How to report

Use GitHub's private vulnerability reporting (the repository's Security → Report a vulnerability).
Include the affected version, steps to reproduce, and the impact you believe it has.

## Response times

- Acknowledgement within 3 business days.
- An initial assessment and plan within 10 business days.
- Public credit after the fix is released (if you wish).

## Scope

We pay particular attention to:

- Reading or writing files beyond what a user, guest, share link, signed link, WebDAV app password or MCP token is allowed to.
- Credentials appearing in logs, API responses, backups without the backup passphrase, or MCP tool results.
- Weaknesses in encrypted storage, or anything that lets the storage provider learn names or contents.
- Bypassing two-step verification, authentication and session problems, cross-site request forgery, cross-site scripting (including through file names and previewed content).
- Ways to make the self-update accept a program that is not signed with the release key.

Until it has passed an external security review, we recommend running Lumibox behind HTTPS and keeping regular backups.
