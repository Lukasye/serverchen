# Admin API

Authenticate with the login session cookie, or with an API token: `Authorization: Bearer <token>`. Create tokens in the
**Users** tab. Requests marked *login only* refuse tokens with 403.
`path` is relative to the content folder.

| Method | Path | Description |
|---|---|---|
| POST | `/api/login` | `{"username": "...", "password": "...", "code": "..."}` sets the session cookie. Without `code`, a user with two-factor login gets 401 with `needCode: true` |
| POST | `/api/logout` | Ends the session |
| GET | `/api/me` | `{name, mustChange, minPassword, totp, mustSetUpTotp}`. While `mustChange` is true, the session can only set a password; while `mustSetUpTotp` is true, it can only set up two-factor login |
| POST | `/api/password` | *Login only.* `{"current": "...", "password": "..."}` changes your password and ends your other sessions. `current` is not needed while `mustChange` is true |
| GET | `/api/users` | *Login only.* `{users: [{name, created, mustChange, totp}], saved, requireTotp}`. `saved` is false when `USERS_FILE` is not set |
| POST | `/api/users` | *Login only.* `{"name": "..."}` adds a user; returns their generated `password` |
| POST | `/api/users/reset?name=` | *Login only.* Gives another user a new generated password, ends their sessions; returns the `password`. Their tokens keep working |
| POST | `/api/users/reset-totp?name=` | *Login only.* Turns off two-factor login for another user and ends their sessions |
| POST | `/api/users/require-totp` | *Login only.* `{"on": true}` makes two-factor login required for all users. You must use it yourself first |
| POST | `/api/totp/setup` | *Login only.* Starts your two-factor setup; returns `{secret, uri, qr, qrSize}`. `qr` is an SVG path, `qrSize` units wide. Needs `{"password": "..."}` if two-factor login is already on |
| POST | `/api/totp` | *Login only.* `{"code": "..."}` confirms the setup, turns it on and ends your other sessions |
| DELETE | `/api/totp` | *Login only.* `{"password": "..."}` turns off your two-factor login. Refused with 409 while it is required for all |
| DELETE | `/api/users?name=` | *Login only.* Removes another user with their sessions and tokens |
| GET | `/api/tokens` | *Login only.* `{tokens: [{id, name, created}]}`, your own |
| POST | `/api/tokens` | *Login only.* `{"name": "..."}` creates a token for you (50 at most); returns the `token` once |
| DELETE | `/api/tokens?id=` | *Login only.* Revokes one of your tokens |
| GET | `/api/info` | Site port, content dir and public URL |
| GET | `/api/files?path=` | List a folder |
| GET | `/api/file?path=` | Download a file |
| PUT | `/api/file?path=` | Write the request body to `path` (creates folders, overwrites atomically) |
| DELETE | `/api/file?path=` | Delete a file or folder (recursive). The root is refused |
| POST | `/api/mkdir?path=` | Create a folder |
| POST | `/api/extract?path=[&strip=1][&name=][&size=]` | Body is a `.zip` or `.tar.gz`; replaces the folder `path` with its content (old site saved as a version first). `strip=1` drops the top-level folder. `name` is the archive's file name, noted with the version. `size` is its byte size: if the bytes received differ, the upload is refused with 400 (the admin page always sends both) |
| GET | `/api/zip?path=[&id=]` | Download a folder as `.zip`. `id` (any unique string) enables progress polling |
| GET | `/api/zip-progress?id=` | `{done, total}` source bytes of a running zip download |
| GET | `/api/stats` | Page views and 2xx/3xx/4xx/5xx responses per hour for the last 7 days |
| GET | `/api/settings` | `{throttle: {enabled, perMinute}, keepVersions, versionsAvailable, ...}` |
| PUT | `/api/settings` | JSON with any of `throttle.enabled`, `throttle.perMinute` (1-100000), `keepVersions` (0-100); returns the new settings. Lowering `keepVersions` deletes the oldest versions |
| GET | `/api/versions` | `{versions: [{id, time, reason, file, archiveSize, siteBytes, files, user, size}]}`, newest first. `reason` is what replaced the site (`upload`, `restore` or `ai`), `file` the uploaded archive's name (or the restored version's id, or the file that the AI changed, or their number), `archiveSize` its bytes, `siteBytes` and `files` the saved site's uncompressed size and file count, `user` who uploaded, restored or accepted, `size` the stored `.tgz`. Files are `VERSIONS_DIR/<id>.tgz` with notes in `<id>.json` |
| POST | `/api/versions/restore?id=` | Replace the whole site with that version; the current site is saved as a new version first |
| GET | `/api/ai` | Changes waiting for review: `{available, changes: [{path, action, user, time, conflict}], rev, canUndo}`. `action` is `create`, `edit` or `delete`. `conflict` is true if the site's file changed since. `available` is false when `AI_DIR` is not set; all requests below then get 409 |
| GET | `/api/ai/diff?path=` | `{hunks: [{oldStart, newStart, lines: [{op, text}]}], text}` for one change. `text` is false if the site's file is not text or over 1 MB |
| GET | `/api/ai/file?path=` | A text file as it would be after accepting; unchanged files come from the site |
| POST | `/api/ai/preview` | *Login only.* `{url}`: a path on the admin port that shows the site with all changes applied. It needs no cookie, so keep it secret; it works until this login ends |
| PUT | `/api/ai/file?path=` | Propose the request body as the new content of `path`: UTF-8 text, 1 MB at most. Up to 200 files can wait at once |
| DELETE | `/api/ai/file?path=` | Propose to delete a file |
| POST | `/api/ai/reset[?path=]` | Drop the change of one file, or all changes without `path` |
| POST | `/api/ai/accept?rev=` | *Login only.* Publish all changes, after saving the site as a version. `rev` is the one from `/api/ai` that you reviewed; refused with 409 if the changes are different now, or if one has a conflict. Both `reset` and `accept` get 409 while the AI is working |
| GET | `/api/ai/settings` | *Login only.* `{provider, ready, claude: {keySet, model, defaultModel}, gemini: {...}, ollama: {url, model, context}}`. `provider` is the one in use: `claude`, `gemini` or `ollama`. `ready` is false while something is missing to use it. API keys are never returned |
| PUT | `/api/ai/settings` | *Login only.* JSON with any of `provider` and its settings: `key` (empty removes it) and `model` for Claude and Gemini; `url`, `model` and `context` (tokens) for Ollama. An empty `model` or `url` means the default. Another provider starts a new chat; 409 while the AI is working |
| GET | `/api/ai/chat` | *Login only.* `{lines: [{kind, text, user}], busy}`. `kind` is `user`, `ai`, `tool` or `error` |
| POST | `/api/ai/chat` | *Login only.* `{"message": "..."}` lets the AI work. Answers with server-sent events, each a line as above; `ai` text comes in pieces, and a last `done` has the token count. Closing the connection stops the AI. 409 if it is already working |
| POST | `/api/ai/chat/stop` | *Login only.* Stops the AI. Changes made so far stay pending |
| DELETE | `/api/ai/chat` | *Login only.* Starts a new chat |

```sh
P=http://127.0.0.1:9090; H="Authorization: Bearer $SERVERCHEN_TOKEN"
curl -H "$H" -X PUT --data-binary @robots.txt "$P/api/file?path=robots.txt"
curl -H "$H" -X POST --data-binary @site.zip   "$P/api/extract?path=&strip=1"
curl -H "$H" "$P/api/files?path="
curl -H "$H" -X DELETE "$P/api/file?path=old-folder"
```

