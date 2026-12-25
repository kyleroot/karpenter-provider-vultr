#!/usr/bin/env python3
"""Checks the example alert rules in docs/monitoring.md with promtool.

The page is the only copy of the rules. This takes them from it, runs
`promtool check rules` on them, and then `promtool test rules` with
test/alerts/tests.yaml, which plays series to the rules and says which alerts
must fire and when.

PROMTOOL is the command to run; `make alerts-check` sets it to a pinned
version. No Prometheus server and no cluster is needed.

Exit status: 0 if both pass, 1 if not.
"""
import os
import pathlib
import re
import shlex
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parent.parent
PAGE = ROOT / "docs" / "monitoring.md"
TESTS = ROOT / "test" / "alerts" / "tests.yaml"
YAML_BLOCK = re.compile(r"^```yaml\n(.*?)^```$", re.MULTILINE | re.DOTALL)
ALERT = re.compile(r"^\s*- alert: *(\w+)", re.MULTILINE)
EXPECTED = re.compile(r"\balertname: *(\w+)")


def rules(page):
    """The one YAML block of the page that holds rule groups."""
    blocks = [b for b in YAML_BLOCK.findall(page) if b.startswith("groups:")]
    if len(blocks) != 1:
        raise ValueError(f"expected one YAML block that starts with 'groups:', found {len(blocks)}")
    return blocks[0]


def untested(rules_text, tests_text):
    """The alerts that no test names."""
    return sorted(set(ALERT.findall(rules_text)) - set(EXPECTED.findall(tests_text)))


def main():
    promtool = shlex.split(os.environ.get("PROMTOOL", "promtool"))
    try:
        text = rules(PAGE.read_text())
    except ValueError as err:
        print(f"{PAGE.relative_to(ROOT)}: {err}", file=sys.stderr)
        return 1
    missing = untested(text, TESTS.read_text())
    if missing:
        print(f"{TESTS.relative_to(ROOT)} has no test for: {', '.join(missing)}", file=sys.stderr)
        return 1
    with tempfile.TemporaryDirectory() as tmp:
        # The tests name the rules file relative to themselves.
        rules_file = pathlib.Path(tmp, "rules.yaml")
        rules_file.write_text(text)
        tests_file = shutil.copy(TESTS, tmp)
        for args in (["check", "rules", "--lint=all", "--lint-fatal", str(rules_file)],
                     ["test", "rules", str(tests_file)]):
            if subprocess.run(promtool + args, cwd=ROOT).returncode:
                return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
