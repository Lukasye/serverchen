# Contributing

Bug reports and pull requests are welcome. For a larger change, open an issue first.

## Setup

Needs Go 1.26 or newer, and Node 22 for the tests. See **Development** in the README.

```sh
go build -o serverchen . && (cd test && npm ci && npm test)
```

## Before opening a pull request

- `gofmt -l .` prints nothing, `go vet ./...` and the tests pass.
- New behavior has a test in `test/app.test.ts`.
- `README.md` and `docs/api.md` match any change to configuration, the API or the UI.

## Scope

serverchen stays small: one process, no database, no UI build step, no third-party Go modules.

## License

Contributions are licensed under the project's [MIT license](LICENSE).

## Maintainer notes

CI publishes the image on pushes to `main` and on `v*` tags. Release: `git tag v1.0.0 && git push origin v1.0.0`.

The first push creates the package as **private**. Either make it public (GitHub → Packages →
serverchen → Package settings → Change visibility) or log the server in once:
`echo $GH_PAT | docker login ghcr.io -u <user> --password-stdin` (token with `read:packages`).
If the package doesn't appear under the repo, link it in Package settings → *Connect repository*.
