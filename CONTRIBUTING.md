# Contributing

Thanks for helping out. Bug reports, fixes and documentation improvements are all welcome.

Found a security problem? Please don't open an issue or a pull request for it. Follow [SECURITY.md](SECURITY.md) and write to **security@gramcrew.com**.

## Set up

You need Go 1.26 or newer. No C compiler is required to build. The race detector used by the tests does need one on most platforms.

```bash
git clone https://github.com/GramCrewHQ/telegram-mcp.git
cd telegram-mcp
CGO_ENABLED=0 go build ./cmd/gramcrew
```

The tests never connect to Telegram, so you don't need an account or app credentials to run them. To try the program against a real account, first point both the data and the master key to separate test directories:

```bash
export GRAMCREW_HOME="$HOME/gramcrew-dev/data"
export GRAMCREW_KEYRING_DIR="$HOME/gramcrew-dev/keys"
```

Set both. With `GRAMCREW_HOME` alone, the test copy shares the system keychain entry with your normal one, and removing its last account signs you out of both. `GRAMCREW_KEYRING_DIR` keeps the master key in a plain file, so use it for testing only. Then create your own credentials as described in the [README](README.md#install).

## Check your change

Run these before you open a pull request. CI runs them too.

```bash
gofmt -l .                      # prints nothing when everything is formatted
go mod tidy -diff               # prints nothing when go.mod and go.sum are tidy
go vet ./...
go test -race -count=1 -timeout 20m ./...
go test -count=1 -run Cheap ./core/safety   # speed, skipped with -race
CGO_ENABLED=0 go build ./cmd/gramcrew
```

If you change `npm/`, also run `node --test npm/test/launcher.test.mjs` with Node.js 18 or newer.

The binary has to build without cgo for macOS, Linux and Windows. If you touch files, locks or processes, check another platform as well:

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/gramcrew
```

## Safety rules

People trust this program with their Telegram account. A change that weakens one of these rules won't be merged, even if it makes a feature possible.

1. **Read, or save a draft. Nothing else.** Every Telegram request this project makes passes the guard in [`core/mtproto/guard.go`](core/mtproto/guard.go), which is an allowlist. Only the connection setup inside the Telegram library happens below it, and the connection test, which is the first step of that setup. It lets through reads, the calls needed to sign in and keep the session, and `messages.saveDraft`. Don't add a way around it.
2. **Never send a message and never clear an unread badge.** That includes read receipts, view counters, typing status and reactions.
3. **Chats stay private until the user connects them.** The check is part of the SQL queries in [`core/store`](core/store). A new query that returns messages must apply it too. Filtering the results afterwards is not enough.
4. **Listen on `127.0.0.1` only.** The MCP endpoint and the daemon API must not be reachable from another machine, and both require a token. Requests that carry a local token must not use a proxy or follow redirects.
5. **No built-in Telegram credentials.** Never commit an `api_id` or `api_hash`, and never use the ones from official Telegram apps. Users bring their own.

If you need to allow another Telegram method, add only that method. Explain in the pull request which feature calls it and what it changes on the account, and add it to the tests in [`core/mtproto/guard_test.go`](core/mtproto/guard_test.go).

## Issues

Search the existing issues first. For a bug, include:

- the output of `gramcrew version` and your operating system
- what you did, what you expected and what happened
- the error message, if there was one

Remove personal data before you post. Session files, tokens, `api_hash` values, phone numbers and message text don't belong in an issue.

For a larger feature, open an issue before you write the code so we can agree on the approach.

## Pull requests

- Keep each pull request to one topic.
- Add a test for every change in behavior. For a bug fix, the test should fail without the fix.
- Use made-up names, IDs and messages in tests.
- Update the README or SECURITY.md when your change makes them inaccurate.
- Avoid new dependencies where the standard library will do. If you need one, say why.
- Describe what changed, why, and how you tested it.

## License

This project uses the [Apache License 2.0](LICENSE). Unless you state otherwise, anything you submit for inclusion is licensed under the same terms, as described in section 5 of the license. Only submit work you have the right to contribute.
