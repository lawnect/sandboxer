<p align="center"><b>English</b> · <a href="CONTRIBUTING.ko.md">한국어</a></p>

# Contributing

Contributions are accepted under the MIT license. The same terms apply to
incoming contributions and outgoing distributions. Sign off each contribution
with a `Signed-off-by: Full Name <email>` trailer to certify the
[Developer Certificate of Origin](https://developercertificate.org/).
Use `git commit -s` to add the trailer.

## Local checks

Run `gofmt -l cmd internal web`, `go vet ./...` and `go test ./...` with Go 1.26. Install the locked frontend dependencies with `npm ci` on Node.js 24, then run `npm run check` and `npm run build`. Admin console changes also run `npm run test:admin`. The [local start instructions](README.md#local-start) cover image, guest and browser checks.

## Comments and documentation

Code comments are written in Korean.

Runtime messages use English. Keep each Markdown document's default English `X.md` and Korean `X.ko.md` together, with a language switch on the first line and internal links to the same language. Update both versions in the same change. LICENSE has one English version.

## Commit messages

- Subject: `type(scope): summary`, no trailing period.
  - Types: `feat`, `fix`, `perf`, `test`, `docs`, `build`, `chore`.
  - Scopes: `web`, `server`, `guest-agent`, `proxy`, `image`, `protocol`,
    `sdk`, `examples`, `docs`, `ci`, `repo`.
- Body: one `- ` bullet per change. The last bullet lists the checks that ran.
- Maintainers write commit messages in Korean, in short noun-phrase bullets
  (the last bullet starts with `시험:`). English messages in the same shape are
  welcome.
