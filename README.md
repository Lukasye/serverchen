# serverchen

A tiny static-site host with a password-protected admin page for managing the site's files.
One small Go binary, two ports, no database. It idles at about 6 MB of RAM and the Docker image is under 10 MB,
so it fits a Raspberry Pi (images for `arm64`, 32-bit `arm/v7` and `amd64`).

```
            browser                      browser (you)
               |                              |
        :8080  v                       :9090  v   password login
     +---------------+              +------------------+
     |  site server  |              |   admin server   |
     |  GET/HEAD only|              |  UI + file API   |
     +-------+-------+              +--------+---------+
             |  read                         |  read / write / delete / extract
             v                               v
        +--------------------------------------------+
        |   content folder (host dir, bind-mounted)  |
        +--------------------------------------------+
```

- **Site** (`SITE_PORT`, default 8080): serves the content folder as-is. `/dir/` serves `dir/index.html`; a
  top-level `404.html` is used for misses. Supports `Range` requests and conditional GET. Public.
- **Admin** (`ADMIN_PORT`, default 9090): web UI and JSON API to browse, create folders,
  delete, download (single file, or any folder / the whole site as a `.zip`), upload and extract `.zip` / `.tar.gz`
  (replaces the target folder once extraction succeeds), a **Visits** tab, a **Settings** tab, and a **Preview** tab that
  shows the site in a frame (`SITE_PUBLIC_URL`, else the admin page's hostname with `SITE_PUBLIC_PORT`, else the site port).
  Needs the password.
- **Visits**: the Visits tab shows page views per hour and response counts by status class for 7 days. No IPs or cookies; bots and Preview loads
  are counted. Saved once a minute to the `stats` Docker volume (`STATS_FILE`; unset means memory only).
- **Settings** tab: *Request throttling* (on/off, N requests per minute per visitor IP on the public site; extra requests get
  HTTP 429; the admin port is never throttled; behind a reverse proxy all visitors share the proxy's IP) and *Versions*
  (keep the last N old versions, 0 = off, default 5). The whole site is saved as a `.tar.gz` before every archive upload
  and every restore (in `VERSIONS_DIR`). **Restore** next to a version replaces the site with it; the current site is
  saved first, so a restore can be undone. Single-file uploads and deletes are not versioned. Settings and versions live in the `/data` volume
  (`SETTINGS_FILE`, `VERSIONS_DIR`; unset means settings in memory only and no version history).
- **Content** lives on the host, not in the container, so it survives rebuilds and can also be edited with
  normal tools.

## Quick start (Docker)

```sh
git clone https://github.com/Lukasye/serverchen.git && cd serverchen
cp .env.example .env              # set ADMIN_PASSWORD (min 8 chars)
mkdir -p site                     # the website's folder on the host
docker compose up -d             # pulls ghcr.io/lukasye/serverchen:latest
```

Only `compose.yaml` and `.env` are needed on the server; no source checkout or local build.
Open **http://127.0.0.1:9090**, log in with the password (no username), upload your site.
The site is at **http://localhost:8080**.

On Linux, set `PUID` / `PGID` in `.env` to the owner of `./site` (`id -u`, `id -g`), otherwise the container
cannot write to it.

### Raspberry Pi

Use Raspberry Pi OS with Docker and the compose plugin. Docker picks the matching image, `arm64` on the 64-bit OS
and `arm/v7` on the 32-bit one (`uname -m` prints `aarch64` or `armv7l`). Nothing else to configure. Keep the
site folder and the `stats` volume on the same storage you trust; an SSD or a good SD card lasts longer than a cheap one.

### Ports

Inside the container the ports are constants: site **8080**, admin **9090** (set in the `Dockerfile`).
Change them on the host by editing the **left** side of `ports:` in `compose.yaml`:

```yaml
ports:
  - "127.0.0.1:9090:9090"   # admin, loopback only; "127.0.0.1:9191:9090" moves it to 9191
  - "${SITE_PORT_HOST:-8080}:8080"   # site; remove this line if only other containers (a proxy) reach it
```

Move the site's host port with `SITE_PORT_HOST` in `.env`, not by editing the line, so the Preview tab follows it.

Keep the admin port bound to `127.0.0.1` (or a private network). Reach it remotely through an SSH tunnel or
a TLS reverse proxy.

## CI and container image

`.github/workflows/ci.yml` runs on every push and pull request:

1. **test**: `gofmt`, `go vet`, build the binary, then the acceptance tests in `test/` against it.
2. **image** (after tests pass): builds `linux/amd64`, `linux/arm64` and `linux/arm/v7` and pushes to
   `ghcr.io/lukasye/serverchen` using the built-in `GITHUB_TOKEN`, no secrets to configure. Go cross-compiles, so
   the build needs no emulation. Pull requests build but do not push.

| Trigger | Tags pushed |
|---|---|
| push to `main` | `latest`, `sha-<short>` |
| tag `v1.2.3` | `1.2.3`, `1.2`, `sha-<short>` |

Release: `git tag v1.0.0 && git push origin v1.0.0`.

Update a server to the newest image:

```sh
docker compose pull && docker compose up -d
```

To try local code changes in a container, use the compose file that builds from your checkout:

```sh
docker compose -f compose.local.yaml up -d --build
```

## Deploying a site

1. Make an archive. **Zip the folder's contents or tick "strip top-level folder"**, otherwise
   `mysite.zip` extracts to `/mysite/index.html` and the site root stays empty.
2. In the admin page, go to the target folder (the root for a whole site) and choose the archive with
   *Upload archive*. Leave *strip top-level folder* ticked (the default) if the archive wraps everything in one folder,
   otherwise untick it.
3. Extraction **replaces** the target folder: the archive is unpacked into a hidden staging folder first, and only a
   complete extraction swaps out the old content. A failed upload leaves the old site untouched. Uploading to the root
   replaces the whole site, so upload to a subfolder to leave the rest alone.
4. Before the swap the whole site is saved as a version (see **Settings** above), unless versions are off.
5. **Sizes are checked.** The admin page sends the archive's name and size; if the bytes that arrive differ, nothing is unpacked. While unpacking, every file's size must match what the archive declares (a damaged or cut archive fails with 422), and the total is capped by `MAX_EXTRACT_MB`. Each upload is logged (`upload "name" (bytes) into /path`) and its name is shown in the Settings version list.
6. The swap itself only renames folders, so the site is empty for milliseconds; the old content is deleted afterwards.
   Unpacked files get the time of unpacking, not the archive's dates, so browsers always refetch changed pages.

The admin page uploads archives only. To write a single file, use `PUT /api/file` or edit `./site` on the host.

## Configuration

All configuration is environment variables.

| Variable | Default | Docker | Meaning |
|---|---|---|---|
| `ADMIN_PASSWORD` | required | `.env` | Login password, min 8 chars. The app refuses to start without it |
| `ADMIN_HOST` / `ADMIN_PORT` | `127.0.0.1` / `9090` | `0.0.0.0` / `9090` (image) | Admin listener |
| `SITE_HOST` / `SITE_PORT` | `0.0.0.0` / `8080` | `0.0.0.0` / `8080` (image) | Site listener |
| `SITE_PORT_HOST` | `8080` | `.env` | Site port on the host; compose passes it to the app as `SITE_PUBLIC_PORT` |
| `SITE_PUBLIC_URL` | | `.env` | Public site URL, used by the Preview tab |
| `LOG_REQUESTS` | | `.env` | Set to `1` to print one line per request (site and admin, with IP) to `docker compose logs -f` |
| `SITE_DIR` | `./site` | `/site` (image) | Content folder |
| `STATS_FILE` | | `/data/stats.json` (image) | Where visit counters are saved; empty keeps them in memory only |
| `SETTINGS_FILE` | | `/data/settings.json` (image) | Where Settings tab values are saved; empty keeps them in memory only |
| `VERSIONS_DIR` | | `/data/versions` (image) | Where site versions are saved; empty turns version history off |
| `MAX_UPLOAD_MB` | `200` | | Max size of one upload or archive |
| `MAX_EXTRACT_MB` | `1024` | | Max total size after extraction (zip-bomb guard) |
| `PUID` / `PGID` | `1000` | `.env` | Container user; must own the host folder |
| `SITE_DIR_HOST` | `./site` | `.env` | Host folder mounted at `/site` |

## Admin API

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

## Security model

- **Password**: single shared password, compared in constant time. Five wrong attempts from one IP
  (login or Bearer) lock that IP out for 60 s. Behind a reverse proxy every client shares the proxy's IP, so
  one attacker can lock out everyone for a minute; keep the admin port off the public internet.
- **Sessions**: random 256-bit id, kept in memory (lost on restart), 12 h lifetime, `HttpOnly` +
  `SameSite=Strict`. The cookie is **not** `Secure`; put TLS in front if the admin leaves localhost.
- **Cross-origin**: browsers share cookies across ports of one host, so state-changing requests carrying a
  foreign `Origin` header are refused. This stops script in an uploaded page on `:8080` from driving the admin.
- **Paths**: every path is resolved against the content folder, including through existing symlinks. Uploads
  and extraction cannot write outside it; the site server will not serve outside it either.
- **Archives**: absolute and `..` entries are rejected, symlinks/hardlinks are skipped, macOS
  `__MACOSX/` and `._*` files are skipped, and total expanded size is capped.
- **The admin can publish arbitrary HTML/JS on the site.** Treat the password like deploy access.
- **The container** runs as an unprivileged user from a `scratch` image: no shell, no package manager, nothing else in it.
- Not protected: dotfiles in the content folder are served (needed for `/.well-known/`), so don't put
  secrets there.

## Limitations

- No compression or TLS on the site server. Put Caddy/nginx/Traefik in front for those.
- No in-browser file editor, single-file upload, rename or move; upload an archive or edit the host folder directly.
- Versions are saved only before archive uploads and restores, and always cover the whole site. Single-file edits are not versioned. Back up the content folder if you need more history.
- Single password, in-memory sessions, one admin at a time is fine but there is no per-user audit trail.

## Development

Needs Go 1.24+ (the standard library only, no third-party modules) and, for the tests, Node 22.

```sh
set -a; . ./.env; set +a        # ADMIN_PASSWORD etc.; SITE_DIR defaults to ./site
go run .                         # or: go build -o serverchen . && ./serverchen
(cd test && npm ci && npm test)  # needs ./serverchen built first
```

The tests in `test/` are black-box: they start the compiled binary on free ports against a temp folder and talk
HTTP to it, including hostile archives, traversal and lockout. No Go installed? Run everything in Docker:

```sh
docker run --rm -v "$PWD":/src golang:1-alpine sh -c 'apk add -q nodejs npm && cp -r /src /work && cd /work \
  && CGO_ENABLED=0 go build -o serverchen . && cd test && npm ci && npm test'
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for pull requests and releases, and [SECURITY.md](SECURITY.md) to report
a vulnerability.

```
main.go          config check, start both servers, shutdown
env.go           env parsing and limits
auth.go          password check, sessions, lockout
admin.go         admin routes, Origin check, security headers
site.go          static file server (GET/HEAD, ranges, ETag, conditional GET)
throttle.go      per-IP requests-per-minute limit for the site
stats.go         visit counters
settings.go      Settings tab values: validation, save/load
versions.go      site snapshots before uploads and restores, listing, pruning
files.go         list / write / delete / download / zip
archive.go       archive extraction, the replace/restore swap
fsutil.go        resolveSafe: path containment incl. symlinks
httpx.go         status capture, access log, JSON helpers
ui.html          the single-page admin UI (plain HTML + JS, embedded in the binary)
test/            acceptance tests (vitest) against the built binary
```

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| Site returns 404 at `/` after extracting | Archive had a top-level folder. Move files up or re-extract with *strip top-level folder* |
| Uploads fail with `EACCES` (Linux) | Container user cannot write `./site`; set `PUID`/`PGID` to its owner |
| Admin unreachable from another machine | By design: published on `127.0.0.1` only. Use an SSH tunnel: `ssh -L 9090:127.0.0.1:9090 host` |
| `429 too many attempts` (admin) | Wait 60 s. Remember a failed Bearer call counts too |
| Site returns `429 Too many requests` | Request throttling is on and the visitor IP went over its per-minute limit. Raise or turn it off in Settings. Behind a reverse proxy all visitors share one IP |
| Settings or versions vanish after a restart | `SETTINGS_FILE` / `VERSIONS_DIR` are not on a volume. The Docker image sets them under `/data` |
| Container exits: `ADMIN_PASSWORD must be set` | Add it to `.env` (min 8 chars) |
| Port already in use | Change the left side of the `ports:` entry |
