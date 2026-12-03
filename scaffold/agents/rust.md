Run `bash setup.sh development` once: it provisions the project's tools, fetches the locked crates
and installs the hooks; rustfmt is one, by the Infra-owned `rustfmt.toml`. The Rust lane builds the
tests, runs Clippy (any warning fails it, and it denies a wildcard arm over an enum), then
`cargo test --workspace` (light: every other mode's tests are `#[ignore]`d, and the name says
which: `contract_`, `host_`, `e2e_` or `quarantine_` starts the function's name, a billable
test's holds `billable`, and any other is heavy; libtest's filters match substrings of a test's
path, so no other test's path may hold those words; `cargo test -- --ignored` runs them, and
billable ones run only where the user granted them). A light test writes nothing but its
temporary directory, which its lane refuses otherwise: make such a test heavy.

Native here: `[workspace.package]`, `[workspace.dependencies]` and `[workspace.lints]` declare once
what members inherit; enums with `match` and traits carry variants; Cargo features select optional
code; `build.rs` computes only what a build alone knows; Cargo's build directory, each
checkout's own `target/`, keeps its intermediates and final artifacts and goes with the checkout.
