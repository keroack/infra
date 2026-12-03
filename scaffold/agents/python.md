Run `bash setup.sh development` once: it provisions the project's tools, syncs and installs the
hooks. When tests exist, `uv run --locked pytest` runs the light ones; a mark names a test's other
mode (`contract`, `heavy`, `host`, `e2e`, `billable` or `quarantine`, the pinned Infra's README,
Test modes), and `-m heavy` runs the heavy ones. Billable ones run only with
`KEROACK_BILLABLE_TESTS=1`, where the user granted them; each names the most one run of it may
spend, `@pytest.mark.billable(usd=0.05)`, which a granted run's budget holds it to. A billable test
marked `cassette` also replays, in the contract lane, the responses a billable run recorded (vcrpy
in the dev group). A light test writes no file, runs no subprocess and opens no socket, which its
lane refuses: mark such a test heavy.

Native here: `pyproject.toml` configures every tool, uv's dependency groups and `uv.lock` hold the
dependencies, and pytest's fixtures, `parametrize` and marks shape tests before any helper does.
Model variants with `enum`, dataclasses and `typing.Protocol`, cache with `functools.cache`, and
read data with `tomllib`, `json` and `importlib.resources`. mypy's `exhaustive-match` fails a
`match` that misses a variant; a `case _:` hides one from it, so name each variant.
