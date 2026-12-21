# Contributing

Bug reports and pull requests are welcome. For a larger change, open an issue first.

## Setup

Needs Go 1.24 or newer, and Node 22 for the tests. See **Development** in the README (it also shows how to run
everything in Docker if Go is not installed).

```sh
go build -o serverchen . && (cd test && npm ci && npm test)
```

## Before opening a pull request

- `gofmt -l .` prints nothing, `go vet ./...` and the tests pass.
- New behavior has a test in `test/app.test.ts`.
- `README.md` matches any change to configuration, the API or the UI.

## Scope

serverchen stays small: one process, no database, no UI build step, no third-party Go modules.

## Maintainer notes

CI publishes the image on pushes to `main` and on `v*` tags (see the README).

The first push creates the package as **private**. Either make it public (GitHub → Packages →
serverchen → Package settings → Change visibility) or log the server in once:
`echo $GH_PAT | docker login ghcr.io -u <user> --password-stdin` (token with `read:packages`).
If the package doesn't appear under the repo, link it in Package settings → *Connect repository*.
