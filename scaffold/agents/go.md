Run `bash setup.sh development` once: it provisions the project's tools and installs the
hooks. The Go lane runs `go vet ./...` and golangci-lint's `exhaustive` (a switch over a
type's constants names each one; a `default` does not count), then the light tests; a test's
name says its other mode (`TestContract...`, `TestHeavy...`, `TestHost...`, `TestE2E...`,
`TestBillable...`, `TestQuarantine...`), `go test -count=1 -run '^TestHeavy' ./...` runs the heavy ones, and billable ones
run only where the user granted them. A light test writes nothing but its temporary directory,
which its lane refuses otherwise: make such a test heavy. gofmt runs with the other formatters in pre-commit.

Native here: `//go:embed` carries files, such as `version.txt`; `slices`, `maps`, `sync.OnceValue`
and `testing/fstest` come before a helper; table-driven tests run each row through `t.Run`; Go's
own build cache is the cache.
