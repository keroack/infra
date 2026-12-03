# Native gap: Python has no built-in validator for the /goal command's required terminal markers.
import json
import re
import sys

MAX_INPUT_BYTES = 65_536
PREFIX = "/goal "
TERMINAL_MARKERS = ("(A) Completion:", "(B) Blocked:", "(C) Override:")


def result_for(command: str) -> dict[str, object]:
    character_count = len(command)
    errors: list[str] = []

    if not command.startswith(PREFIX):
        errors.append("invalid_prefix")
    if any(line.strip().startswith("```") for line in command.splitlines()):
        errors.append("markdown_fence")

    positions: list[int] = []
    for marker in TERMINAL_MARKERS:
        matches = list(re.finditer(rf"(?m)^{re.escape(marker)}", command))
        if len(matches) != 1:
            errors.append(f"terminal_count_{marker[1].lower()}")
        else:
            positions.append(matches[0].start())
    if len(positions) == len(TERMINAL_MARKERS) and positions != sorted(positions):
        errors.append("terminal_order")

    return {"character_count": character_count, "errors": errors, "valid": not errors}


def main() -> int:
    raw = sys.stdin.buffer.read(MAX_INPUT_BYTES + 1)
    if len(raw) > MAX_INPUT_BYTES:
        result: dict[str, object] = {
            "character_count": None,
            "errors": ["input_too_large"],
            "valid": False,
        }
    else:
        try:
            command = raw.decode("utf-8", errors="strict")
        except UnicodeDecodeError:
            result = {"character_count": None, "errors": ["invalid_utf8"], "valid": False}
        else:
            result = result_for(command)

    output = json.dumps(result, ensure_ascii=True, separators=(",", ":"), sort_keys=True)
    sys.stdout.buffer.write(output.encode("ascii") + b"\n")
    return 0 if result["valid"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
