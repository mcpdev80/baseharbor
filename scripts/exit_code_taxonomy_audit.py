#!/usr/bin/env python3
"""0428-321 contract: the documented CLI exit-code set matches behavior.

The stable documented set is exactly {0, 1, 2, 130, 143} plus the child-status
passthrough range 1-255 (what internal/cli.WithExitCode can carry and what
ExitCode returns). Both CLI reference pages and both errors overviews must
document the base mappings and child-status range. A negative assertion rejects
any numeric process status above 255 while source-line anchors are not mistaken
for exit codes.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Standalone integer inside a code span, excluding source-line anchors
# (path:N-M) that merely point at the implementation.
CODE_SPAN = re.compile(r"(?<![\w:-])`(-?\d+)`(?![\w:-])")
PASSTHROUGH_UPPER_BOUND = 255


def pages():
    files = [
        ROOT / "docs/reference/cli.md",
        ROOT / "docs/reference/errors.md",
        ROOT / "docs/de/reference/cli.md",
        ROOT / "docs/de/reference/errors.md",
    ]
    present = [f for f in files if f.is_file()]
    missing = [f for f in files if not f.is_file()]
    if missing:
        print(f"exit-code taxonomy audit: missing required page: {missing[0].relative_to(ROOT)}")
        sys.exit(1)
    return present


def audit():
    cli, errors, cli_de, errors_de = pages()
    cli_text = cli.read_text(encoding="utf-8")
    cli_de_text = cli_de.read_text(encoding="utf-8")
    errors_text = errors.read_text(encoding="utf-8")
    errors_de_text = errors_de.read_text(encoding="utf-8")

    def taxonomy_section(page_name: str, page_text: str) -> str:
        match = re.search(r"^## Process exit codes\s*$", page_text, re.M)
        if not match:
            print(f"exit-code taxonomy audit: {page_name} is missing the Process exit codes section")
            sys.exit(1)
        next_section = re.search(r"^## ", page_text[match.end():], re.M)
        end = match.end() + next_section.start() if next_section else len(page_text)
        return page_text[match.end():end]

    documented = set()
    for page_name, page_text in (("docs/reference/cli.md", cli_text), ("docs/de/reference/cli.md", cli_de_text)):
        section = taxonomy_section(page_name, page_text)
        for code in ("0", "1", "2", "130", "143"):
            if f"`{code}`" not in section:
                print(f"exit-code taxonomy audit: {page_name} must document exit code {code}")
                sys.exit(1)
        if not re.search(r"`1\s*-\s*255`", section):
            print(f"exit-code taxonomy audit: {page_name} must document child-status passthrough 1-255")
            sys.exit(1)
        documented.update(int(m.group(1)) for m in CODE_SPAN.finditer(section))

    # The errors overviews repeat the stable taxonomy as a short summary. Keep
    # both localized copies within the same supported process-status range.
    for page_name, page_text in (("docs/reference/errors.md", errors_text), ("docs/de/reference/errors.md", errors_de_text)):
        for code in ("0", "1", "2", "130", "143"):
            if f"`{code}`" not in page_text:
                print(f"exit-code taxonomy audit: {page_name} must reference exit code {code}")
                sys.exit(1)
        if not re.search(r"`1\s*-\s*255`", page_text):
            print(f"exit-code taxonomy audit: {page_name} must reference child-status passthrough 1-255")
            sys.exit(1)
        documented.update(int(m.group(1)) for m in CODE_SPAN.finditer(page_text))

    # ExitCode can return base codes 0/1/2 and every carried child status
    # 1-255. The Go contract test exercises that implementation range; reject
    # any specific documented process status outside it in either language.
    out_of_range = sorted(code for code in documented if code < 0 or code > PASSTHROUGH_UPPER_BOUND)
    if out_of_range:
        print(f"exit-code taxonomy audit: documented process status outside 0-255: {out_of_range} (0428-321)")
        sys.exit(1)

    print("exit-code taxonomy audit: documented set matches the stable contract (0428-321)")


if __name__ == "__main__":
    audit()
