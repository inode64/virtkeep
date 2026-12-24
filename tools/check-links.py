"""Check that the links between the documents lead to a file and to a heading that exist."""

import re
import subprocess
import sys
from pathlib import Path

FENCE = re.compile(r"^(```|~~~).*?^\1\s*$", re.MULTILINE | re.DOTALL)
HEADING = re.compile(r"^#+ +(.+?) *$", re.MULTILINE)
LINK = re.compile(r"\]\(([^()\s]+)\)")


def anchors(path: Path) -> set[str]:
    """Name the headings as GitHub does, except that it numbers the repeated ones, which markdownlint rejects."""
    headings = HEADING.findall(FENCE.sub("", path.read_text(encoding="utf-8")))
    return {re.sub(r"[^\w\- ]", "", heading.lower()).replace(" ", "-") for heading in headings}


def problems(path: Path) -> list[str]:
    found = []
    for link in LINK.findall(FENCE.sub("", path.read_text(encoding="utf-8"))):
        if re.match(r"[a-z]+:", link):
            continue
        name, _, anchor = link.partition("#")
        target = path.parent / name if name else path
        if not target.exists():
            found.append(f"{path}: {link}: there is no such file")
        elif anchor and anchor not in anchors(target):
            found.append(f"{path}: {link}: there is no such heading")
    return found


def main() -> int:
    # The new documents count before they are added to Git, as they do for markdownlint.
    command = ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.md"]
    listed = subprocess.run(command, capture_output=True, check=True, text=True)
    failures = [problem for name in filter(None, listed.stdout.split("\0")) for problem in problems(Path(name))]
    print("\n".join(failures), end="\n" if failures else "", file=sys.stderr)
    return int(bool(failures))


sys.exit(main())
