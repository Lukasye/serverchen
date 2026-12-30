# serverchen

A tiny static-site host with an admin page for one or more users. One Go binary, no database, about 8 MB of RAM at idle,
Docker image of about 11 MB. Runs on a Raspberry Pi (`arm64`, `arm/v7`) and on `amd64`.

![The admin page, showing the Preview tab](docs/screenshot.png)

- **Upload** a `.zip` or `.tar.gz` to replace the site or one folder. A failed upload leaves the old site untouched.
- **Restore** an earlier version of the site with one click.
- **Preview** the site, **download** it as a `.zip`, and see **visits** without storing IPs or cookies.
- **Share the work**: everyone gets their own login, and versions show who made each change.
- **Edit with AI**: tell Claude, Gemini or a local Ollama model what to change, review the diff, then accept or drop it. Optional.
- **Two-factor login** with any authenticator app, optional or required for everyone.
- **Throttle** requests per visitor IP.

## Quick start

```sh
git clone https://github.com/Lukasye/serverchen.git && cd serverchen
cp .env.example .env     # then set your own ADMIN_PASSWORD (min 8 chars)
mkdir -p site            # your website's files live here
docker compose up -d
```

- Admin: **http://127.0.0.1:9090** (user `admin`, with your `ADMIN_PASSWORD`)
- Site: **http://localhost:8080**

On Linux, set `PUID` / `PGID` in `.env` to the owner of `./site` (`id -u`, `id -g`).

Update: `docker compose pull && docker compose up -d`

## Uploading a site

Open the target folder in the **Files** tab and choose *Upload archive*. The archive **replaces everything in that folder**.
Keep *strip top-level folder* ticked if the archive wraps the site in one folder; untick it if `index.html` is at the top.

You can also edit `./site` directly, or use the [admin API](docs/api.md) from scripts.

## Editing with AI

Choose an AI in **Settings**, then tell it in the **AI** tab what to change:

| | You need | Files that the AI reads go to |
|---|---|---|
| Claude | An [API key](https://platform.claude.com/) | Anthropic |
| Gemini | An [API key](https://aistudio.google.com/) | Google, which may use them to improve its products if the key is on the free tier |
| Ollama | The address of an [Ollama](https://ollama.com/) server and a model that supports tools | Your own computer |

The AI can list, read, edit, create and delete text files (up to 1 MB each), and nothing else. Its changes are kept outside
the site until you decide:

- **Preview** shows the site with the changes applied.
- **Accept** publishes all of them at once, as one version you can restore.
- **Discard** drops one change, **Reset** drops all of them.

If someone changes the same file on the site in the meantime, *Accept* refuses until you discard that change.

Good to know:

- All users share the AI settings, the chat and the pending changes. With a paid API key, every message costs money; set
  a spend limit on its account. *New chat* keeps messages cheap, because the whole chat is sent each time.
- Switching to another AI starts a new chat.
- Ollama needs a strong computer, and small models often make mistakes. serverchen asks for a context of 32768 tokens; a
  larger one fits longer files and chats, but needs more memory. Ollama has no password, so do not open its port to the
  internet. On another computer it must listen on the network: start it there with `OLLAMA_HOST=0.0.0.0`.
- The preview is sandboxed, so scripts written by the AI cannot reach the admin page. They also cannot use cookies or
  local storage, and links that a script puts together may not work. Its address is secret and works until you log out.
- Text in a file can mislead an AI. Read the diff before you accept it.
- The chat is lost at a restart. Pending changes are not.

Other AI agents and scripts can propose changes with an API token, through the [admin API](docs/api.md). A token cannot
use the chat or accept changes, but it can still write to the site directly.

## Users

Add people in the **Users** tab. Each one gets a generated password and must choose their own at the first login.
All users have the same rights, including adding and removing users.

Scripts use an API token, which you create in the same tab. A token cannot manage users, passwords or tokens.

**Two-factor login:** each user can set it up in the **Users** tab by scanning a QR code with an authenticator app. Tick
*require two-factor login for all users* and nobody
gets further without it, including people who are logged in now. API tokens work without a code.

`ADMIN_PASSWORD` only creates the user `admin` at the first start. Changing it later has no effect.

### Lost access

There are no recovery codes or emails. Access comes back in one of two ways:

- **Someone else can still log in:** they choose *Reset password* next to your name and send you the new generated
  password. If you lost your phone, they choose *Reset two-factor*. Your API tokens keep working. Removing and adding you again also works, but deletes your tokens.
- **Nobody can log in:** whoever runs the server resets `admin`.
  1. Set `ADMIN_PASSWORD` to a new password and `RESET_ADMIN=1` in `.env`, then run `docker compose up -d`.
  2. Log in as `admin`, without a code: this also turns off two-factor login for `admin`. The user is created again if someone had removed it. Other users stay as they are.
  3. Remove `RESET_ADMIN` from `.env` and run `docker compose up -d` again. Otherwise every start resets `admin`.

**Upgrading from 1.x:** log in as `admin` with your old password. Scripts that sent the password as a Bearer token need
an API token now.

## Configuration

Set these in `.env`:

| Variable | Default | Meaning |
|---|---|---|
| `ADMIN_PASSWORD` | required | First password of the user `admin`, min 8 chars |
| `RESET_ADMIN` | | `1` gives `admin` the password from `ADMIN_PASSWORD` again and turns off their two-factor login, at every start |
| `SITE_PORT_HOST` | `8080` | Site port on the host |
| `SITE_DIR_HOST` | `./site` | Host folder with the website |
| `SITE_PUBLIC_URL` | | Public site URL, used by the Preview tab |
| `PUID` / `PGID` | `1000` | Container user; must own the site folder |
| `MAX_UPLOAD_MB` | `200` | Max size of one upload |
| `MAX_EXTRACT_MB` | `1024` | Max size of an archive after extraction. It may also hold at most 100,000 files and folders |
| `LOG_REQUESTS` | | `1` logs every request, with IP |

Throttling and the number of versions to keep (default 5, counted separately for AI changes) are in the **Settings** tab.

<details>
<summary>Running the binary without Docker</summary>

The variables above work too, except `SITE_PORT_HOST`, `SITE_DIR_HOST`, `PUID` and `PGID`. Use these instead:

| Variable | Default | Meaning |
|---|---|---|
| `SITE_DIR` | `./site` | Website folder |
| `SITE_HOST` / `SITE_PORT` | `0.0.0.0` / `8080` | Site listener |
| `ADMIN_HOST` / `ADMIN_PORT` | `127.0.0.1` / `9090` | Admin listener |
| `SITE_PUBLIC_PORT` | `SITE_PORT` | Site port the browser uses, for the Preview tab |
| `STATS_FILE` | | Visit counters; empty keeps them in memory |
| `SETTINGS_FILE` | | Settings; empty keeps them in memory |
| `USERS_FILE` | | Users; empty keeps them in memory, so every restart goes back to `ADMIN_PASSWORD` |
| `VERSIONS_DIR` | | Saved versions; empty turns them off |
| `AI_DIR` | | AI settings and changes waiting for review; empty turns the AI tab off. Must not be in `SITE_DIR` |
| `ANTHROPIC_BASE_URL` | `https://api.anthropic.com` | Another address for the Claude API, for example of a gateway |
| `GEMINI_BASE_URL` | `https://generativelanguage.googleapis.com/v1beta/openai` | The same for Gemini |
| `OLLAMA_URL` | `http://localhost:11434` | Address of Ollama until you enter another in Settings. In Docker the default is `http://host.docker.internal:11434`, the computer that runs the container |

</details>

## Security model

- **Keep the admin port private.** It listens on `127.0.0.1` only and has no TLS. For remote access use an SSH tunnel
  (`ssh -L 9090:127.0.0.1:9090 host`) or a TLS reverse proxy.
- Any user can publish any HTML or JS on your site, and can remove the other users.
- `users.json` in the data volume holds salted password hashes (PBKDF2), token hashes and the two-factor secrets, which
  cannot be hashed. Keep it private.
- `ai/settings.json` in the data volume holds the AI keys in plain text. The admin page never shows them again.
- Five wrong two-factor codes lock that user's login for 15 minutes. Each code works once.
- Five wrong passwords lock an IP out for 60 seconds. Behind a proxy, all clients share one IP for this and for throttling.
- Everything in the site folder is public, including dotfiles. Don't put secrets there.
- Uploads cannot write outside the site folder, and the container runs as an unprivileged user.

The site has no TLS either; put Caddy, nginx or Traefik in front for that. Text files of up to 2 MB are sent with gzip.
Versions are saved only before archive uploads, restores and accepted AI changes, so they don't replace backups.

## Troubleshooting

| Symptom | Fix |
|---|---|
| Site shows 404 after an upload | Upload again with *strip top-level folder* ticked |
| The Preview tab says "refused to connect" | Set `SITE_PUBLIC_URL` to the address of your site. Without it, the tab uses the host of the admin page with the site's port, which a proxy or tunnel does not pass on |
| Uploads fail on Linux | Set `PUID` / `PGID` to the owner of `./site` |
| Container exits at start | Set your own `ADMIN_PASSWORD`; the example value is refused. A damaged `users.json` also stops it. See `docker compose logs` |
| Two-factor codes are always wrong | Set the clocks of the server and the phone; they may differ by 30 seconds. A Raspberry Pi has no battery clock and needs network time |
| Nobody can log in | See [Lost access](#lost-access) |
| `429` in the admin page | Too many wrong passwords. Wait 60 seconds |
| `429` on the site | Raise or turn off throttling in **Settings** |

## Development

Needs Go 1.26+. No third-party modules.

```sh
set -a; . ./.env; set +a
go build -o serverchen . && ./serverchen
go test ./...
(cd e2e && go test -count=1 ./...)   # admin page in a headless browser; needs Chrome
```

Or build and run your checkout in Docker: `docker compose -f compose.local.yaml up -d --build`

See [CONTRIBUTING.md](CONTRIBUTING.md) for pull requests and [SECURITY.md](SECURITY.md) to report a vulnerability.

## License

[MIT](LICENSE). The Docker image also contains the Go standard library (BSD-3-Clause); both license texts are in
`/licenses` in the image.
