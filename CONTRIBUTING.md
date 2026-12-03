# Contributing

Thank you for helping with laravel-auditing-go! Pull requests from other developers are welcome, whether you use the package in your own application or just want to bring more of [owen-it/laravel-auditing](https://github.com/owen-it/laravel-auditing) to Go.

## What helps most

- **Features that aren't ported yet.** The README lists them under ["Differences from the Laravel package"](README.md#differences-from-the-laravel-package). Pick one and send a pull request.
- **Bugs.** Open an issue with a short way to reproduce it, or send a fix with a test.
- **Tests and documentation**, such as a case the tests miss or a README section that could be clearer.

For a bigger change, such as a new feature or a change to the public API, please open an issue first, so we can agree on the API before you write the code.

## Getting started

You need the Go version in `go.mod`. With `GOTOOLCHAIN=auto`, the `go` command downloads it for you.

```shell
git clone https://github.com/orhan17/laravel-auditing-go.git
cd laravel-auditing-go
go test ./...
```

The tests run on SQLite. PostgreSQL and MySQL enforce column lengths and types that SQLite doesn't, and the CI runs the tests on them too. To run them on a server of your own, name it in `AUDITING_TEST_DATABASE_URL`:

```shell
AUDITING_TEST_DATABASE_URL='postgres://postgres:secret@localhost:5432/postgres?sslmode=disable' go test ./...
AUDITING_TEST_DATABASE_URL='mysql://root:secret@localhost:3306/app' go test ./...
```

## Before you send a pull request

Run the checks the CI runs:

```shell
gofmt -l .
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
go test -race -count=1 ./...
go mod tidy -diff
```

- Add a test that fails without your change.
- Keep the API close to the Laravel package where Go allows it, and list any difference in the README.
- Update the README when the change is visible to users.
- Keep a pull request to one change, and write commit messages in English.

## Security issues

Please don't open a public issue for a vulnerability. Report it privately with "Report a vulnerability" on the repository's Security tab.

## License

By contributing, you agree that your contributions are licensed under the [MIT license](LICENSE.md) of the package.
