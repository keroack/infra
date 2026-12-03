import pytest


@pytest.mark.heavy
def test_heavy() -> None:
    pass


@pytest.mark.billable
def test_billable() -> None:
    pass


@pytest.mark.host
def test_host() -> None:
    pass
