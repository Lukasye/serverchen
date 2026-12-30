# Contributing

Bug reports and pull requests are welcome. For a larger change, open an issue first.

## Setup

Needs Go 1.26 or newer, and Chrome for the browser tests. See **Development** in the README.

```sh
go test ./... && (cd e2e && go test -count=1 ./...)
```

## Where things are

| Path | Content |
|---|---|
| `main.go` | Starts the server |
| `internal/server` | The site and the admin page. `routes.go` lists every admin request and who may use it, `handle_*.go` answer them, the other files do the work |
| `internal/server/ui` | The admin page: HTML, CSS and JS, embedded into the binary |
| `internal/llm` | Claude, Gemini and Ollama behind one interface |
| `internal/diff`, `internal/qr` | Text diffs and QR codes |
| `e2e` | Browser tests |

## Before opening a pull request

- `gofmt -l .` prints nothing, `go vet ./...`, `staticcheck ./...` and the tests pass.
- New behavior has a test: next to the code (`*_test.go`), or in `e2e/` for the admin page.
- The pull request title follows [Conventional Commits](https://www.conventionalcommits.org), because it decides the next version:
  `fix: ...` makes a patch release, `feat: ...` a minor one, `feat!: ...` a major one. Others (`docs:`, `chore:`,
  `test:`, `ci:`) make no release. CI checks the title, and it becomes the commit message on a squash merge.
- `README.md` and `docs/api.md` match any change to configuration, the API or the UI.

## Scope

serverchen stays small: one process, no database, no UI build step, no third-party Go modules. `e2e/` is a separate
module, so its browser library never reaches the server.

## License

Contributions are licensed under the project's [MIT license](LICENSE).

## Maintainer notes

Releases are automatic. On a push to `main`, CI publishes the image as `latest`. If the commits since the last tag call
for a new version, it also publishes `1.2.3` and `1.2` image tags and creates the git tag and GitHub release. Don't tag by hand.

The first push creates the package as **private**. Either make it public (GitHub → Packages →
serverchen → Package settings → Change visibility) or log the server in once:
`echo $GH_PAT | docker login ghcr.io -u <user> --password-stdin` (token with `read:packages`).
If the package doesn't appear under the repo, link it in Package settings → *Connect repository*.
