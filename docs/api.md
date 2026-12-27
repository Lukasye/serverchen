# Admin API

Authenticate with the login session cookie, or `Authorization: Bearer <password>` (handy for scripts).
`path` is relative to the content folder.

| Method | Path | Description |
|---|---|---|
| POST | `/api/login` | `{"password": "..."}` sets the session cookie |
| POST | `/api/logout` | Ends the session |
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
| GET | `/api/versions` | `{versions: [{id, time, reason, file, archiveSize, siteBytes, files, size}]}`, newest first. `reason` is what replaced the site (`upload` or `restore`), `file` the uploaded archive's name (or the restored version's id), `archiveSize` its bytes, `siteBytes` and `files` the saved site's uncompressed size and file count, `size` the stored `.tgz`. Files are `VERSIONS_DIR/<id>.tgz` with notes in `<id>.json` |
| POST | `/api/versions/restore?id=` | Replace the whole site with that version; the current site is saved as a new version first |

```sh
P=http://127.0.0.1:9090; H="Authorization: Bearer $ADMIN_PASSWORD"
curl -H "$H" -X PUT --data-binary @robots.txt "$P/api/file?path=robots.txt"
curl -H "$H" -X POST --data-binary @site.zip   "$P/api/extract?path=&strip=1"
curl -H "$H" "$P/api/files?path="
curl -H "$H" -X DELETE "$P/api/file?path=old-folder"
```

