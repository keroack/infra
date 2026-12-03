import json
from pathlib import Path
from typing import Any

from conftest import REPOSITORY_ROOT


def load_catalog(path: Path | None = None) -> dict[str, Any]:
    catalog_path = path or (REPOSITORY_ROOT / "provision" / "catalog.json")
    return json.loads(catalog_path.read_text(encoding="ascii"))


def package(catalog: dict[str, Any], package_id: str) -> dict[str, Any]:
    return next(item for item in catalog["packages"] if item["id"] == package_id)


def artifact(catalog: dict[str, Any], artifact_id: str) -> dict[str, Any]:
    return next(item for item in catalog["artifacts"] if item["id"] == artifact_id)


def probe_expected(pkg: dict[str, Any]) -> dict[str, str]:
    return {item["name"]: item["value"] for item in pkg["probe"]["expected"]}


def identities(catalog: dict[str, Any]) -> dict[str, list[str]]:
    return {
        "package": [item["id"] for item in catalog["packages"]],
        "capability": [item["id"] for item in catalog["capabilities"]],
        "root_unit": [item["id"] for item in catalog["root_units"]],
        "artifact": [item["id"] for item in catalog["artifacts"]],
        "agreement": [item["id"] for item in catalog.get("agreements", [])],
    }
