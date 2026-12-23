#!/usr/bin/env python3
"""Checks the documentation site against the policies in policies/site/.

Builds the site into a temporary directory and verifies what can be verified
by machine. It needs Hugo and Python 3, and nothing else.

Usage:
  hack/docs-check.py            # offline checks
  hack/docs-check.py --links    # also request every external link
"""

from __future__ import annotations

import argparse
import os
import re
import shutil
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from concurrent.futures import ThreadPoolExecutor
from html.parser import HTMLParser

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WEBSITE = os.path.join(ROOT, "website")
CSS = os.path.join(WEBSITE, "assets", "css", "site.css")

# Budgets, from policies/site/performance-and-privacy.md.
CSS_BUDGET_BYTES = 10_000
PAGE_BUDGET_BYTES = 100_000

# Contrast, from policies/site/accessibility.md: (what, foreground, background,
# least ratio). A name is a custom property in site.css; a # value is literal.
CONTRAST_PAIRS = [
    ("body text on the page", "ink", "page", 4.5),
    ("link on the page", "link", "page", 4.5),
    ("visited link on the page", "visited", "page", 4.5),
    ("hovered link on the page", "active", "page", 4.5),
    ("body text on the navigation column", "ink", "panel", 4.5),
    ("link on the navigation column", "link", "panel", 4.5),
    ("visited link on the navigation column", "visited", "panel", 4.5),
    ("hovered link on the navigation column", "active", "panel", 4.5),
    ("project name on the banner", "#ffffff", "banner", 4.5),
    ("tagline on the banner", "banner-sub", "banner", 4.5),
    ("h2 bar text", "#ffffff", "bar", 4.5),
    ("h3 bar text", "#ffffff", "bar-minor", 4.5),
    ("table header text", "ink", "th", 4.5),
    ("link in a shaded table row", "link", "#f7f7f7", 4.5),
    ("visited link in a shaded table row", "visited", "#f7f7f7", 4.5),
    ("code text on its background", "ink", "code", 4.5),
    ("focused element text on its highlight", "ink", "#ffff66", 4.5),
]

# Markdown read on GitHub as well as on the site.
MARKDOWN_GLOBS = ["README.md", "docs", "policies", "test/e2e/README.md", "test/e2e/PLAN.md", "hack/test-cluster/README.md"]

VOID = {"area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "source", "track", "wbr"}


class Page(HTMLParser):
    """Collects what the checks need from one built page."""

    def __init__(self) -> None:
        super().__init__(convert_charrefs=True)
        self.lang = None
        self.ids: set[str] = set()
        self.links: list[str] = []  # href and src values
        self.anchors: list[dict] = []  # every <a>, in order
        self.headings: list[int] = []
        self.tags: list[tuple[str, dict]] = []
        self.title = ""
        self._in_title = False
        self.problems: list[str] = []

    def handle_starttag(self, tag, attrs):
        d = {k: (v or "") for k, v in attrs}
        self.tags.append((tag, d))
        if tag == "html":
            self.lang = d.get("lang")
        if tag == "title":
            self._in_title = True
        if "id" in d:
            if d["id"] in self.ids:
                self.problems.append(f'id "{d["id"]}" is used twice')
            self.ids.add(d["id"])
        if re.fullmatch(r"h[1-6]", tag):
            self.headings.append(int(tag[1]))
        if tag == "a":
            self.anchors.append(d)
        for key in ("href", "src"):
            if d.get(key):
                self.links.append(d[key])
        for key in d:
            if key.startswith("on"):
                self.problems.append(f"<{tag}> has an inline event handler ({key})")

    def handle_endtag(self, tag):
        if tag == "title":
            self._in_title = False

    def handle_data(self, data):
        if self._in_title:
            self.title += data

    def first(self, tag, **want):
        for t, d in self.tags:
            if t == tag and all(d.get(k) == v for k, v in want.items()):
                return d
        return None

    def all(self, tag):
        return [d for t, d in self.tags if t == tag]


def luminance(colour: str) -> float:
    colour = colour.lstrip("#")
    if len(colour) == 3:
        colour = "".join(c * 2 for c in colour)
    channels = [int(colour[i : i + 2], 16) / 255 for i in (0, 2, 4)]
    lin = [c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4 for c in channels]
    return 0.2126 * lin[0] + 0.7152 * lin[1] + 0.0722 * lin[2]


def contrast(fg: str, bg: str) -> float:
    a, b = luminance(fg), luminance(bg)
    return (max(a, b) + 0.05) / (min(a, b) + 0.05)


def css_colours() -> dict[str, str]:
    text = open(CSS, encoding="utf-8").read()
    return {m[0]: m[1] for m in re.findall(r"--([a-z-]+):\s*(#[0-9a-fA-F]{3,6})\s*;", text)}


def contrast_table() -> list[tuple[str, str, str, float, float]]:
    colours = css_colours()
    rows = []
    for what, fg, bg, least in CONTRAST_PAIRS:
        f = fg if fg.startswith("#") else colours.get(fg)
        b = bg if bg.startswith("#") else colours.get(bg)
        if f is None or b is None:
            raise SystemExit(f"site.css no longer defines --{fg if f is None else bg}; update CONTRAST_PAIRS")
        rows.append((what, f, b, contrast(f, b), least))
    return rows


def build(out: str) -> tuple[str, list[str]]:
    """Builds the site and returns its base path and any warnings Hugo printed."""
    run = subprocess.run(
        ["hugo", "--gc", "--minify", "--destination", out],
        cwd=WEBSITE, capture_output=True, text=True,
    )
    output = run.stdout + run.stderr
    if run.returncode != 0:
        raise SystemExit("hugo failed:\n" + output)
    warnings = [line for line in output.splitlines() if re.match(r"\s*(WARN|ERROR)", line)]
    base = re.search(r"^baseURL:\s*(\S+)", open(os.path.join(WEBSITE, "hugo.yaml"), encoding="utf-8").read(), re.M)
    return base.group(1), warnings


def check_pages(out: str, base_url: str) -> tuple[list[str], dict[str, set[str]], int, int]:
    issues: list[str] = []
    external: dict[str, set[str]] = {}
    base = urllib.parse.urlsplit(base_url)
    prefix = base.path if base.path.endswith("/") else base.path + "/"
    origin = f"{base.scheme}://{base.netloc}"
    repo_url = "https://github.com/kyleroot/karpenter-provider-vultr"

    pages: dict[str, Page] = {}
    for folder, _, files in os.walk(out):
        for name in files:
            if name.endswith(".html"):
                path = os.path.join(folder, name)
                page = Page()
                page.feed(open(path, encoding="utf-8").read())
                pages[path] = page

    def resolve(path: str):
        if os.path.isdir(path):
            path = os.path.join(path, "index.html")
        return path if os.path.isfile(path) else None

    titles: dict[str, str] = {}
    internal = 0
    for path, page in sorted(pages.items()):
        rel = os.path.relpath(path, out)

        def bad(message: str) -> None:
            issues.append(f"{rel}: {message}")

        for problem in page.problems:
            bad(problem)
        size = os.path.getsize(path)
        if size > PAGE_BUDGET_BYTES:
            bad(f"page is {size} bytes; the budget is {PAGE_BUDGET_BYTES}")

        # Structure and semantics.
        if not page.lang:
            bad("<html> has no lang attribute")
        if page.headings.count(1) != 1:
            bad(f"has {page.headings.count(1)} h1 elements; exactly one is required")
        for before, after in zip(page.headings, page.headings[1:]):
            if after > before + 1:
                bad(f"heading level jumps from h{before} to h{after}")
        for landmark in ("header", "main", "footer", "nav"):
            if not page.all(landmark):
                bad(f"has no <{landmark}>")
        if not page.first("main", id="main"):
            bad('has no <main id="main">')
        for nav in page.all("nav"):
            if not (nav.get("aria-label") or nav.get("aria-labelledby")):
                bad("a <nav> has no aria-label or aria-labelledby")
        if not page.anchors or page.anchors[0].get("href") != "#main":
            bad('the first link is not the skip link to "#main"')
        for image in page.all("img"):
            if "alt" not in image:
                bad(f'image {image.get("src")} has no alt attribute')
        for th in page.all("th"):
            if not th.get("scope"):
                bad("a table header cell has no scope")
                break

        # Metadata.
        title = page.title.strip()
        if not title:
            bad("has no <title>")
        elif title in titles and name_of(rel) != "404.html":
            bad(f'has the same <title> as {titles[title]}: "{title}"')
        titles.setdefault(title, rel)
        if not page.first("meta", charset="utf-8"):
            bad('has no <meta charset="utf-8">')
        if not page.first("meta", name="viewport"):
            bad("has no viewport meta element")
        description = page.first("meta", name="description")
        if not description or not description.get("content", "").strip():
            bad("has no meta description")
        canonical = page.first("link", rel="canonical")
        if not canonical or not canonical.get("href", "").startswith(base_url):
            bad("has no canonical link under the site's base URL")

        # No scripts, nothing fetched from elsewhere.
        if page.all("script"):
            bad("contains a <script>")
        for tag, attrs in page.tags:
            fetched = attrs.get("src") if tag != "a" else None
            if tag == "link" and attrs.get("rel") in ("stylesheet", "preload", "icon", "modulepreload", "preconnect", "dns-prefetch"):
                fetched = attrs.get("href")
            if fetched and re.match(r"(https?:)?//", fetched) and not fetched.startswith(origin + prefix):
                bad(f"<{tag}> loads {fetched} from another site")
            if tag == "link" and attrs.get("rel") == "stylesheet" and not attrs.get("integrity"):
                bad("the stylesheet link has no integrity attribute")
            if tag == "a" and attrs.get("target") == "_blank" and "noopener" not in attrs.get("rel", ""):
                bad(f'link to {attrs.get("href")} opens a new tab without rel="noopener noreferrer"')

        # Links.
        for link in page.links:
            if link.startswith(("mailto:", "data:")):
                continue
            if link.startswith(origin + prefix):
                link = link[len(origin):]
            if link.startswith(repo_url):
                tail = link[len(repo_url):]
                m = re.match(r"/(?:blob|tree)/main/([^#?]+)", tail)
                if m and not os.path.exists(os.path.join(ROOT, urllib.parse.unquote(m.group(1)))):
                    bad(f"link to {link}: no such path in the repository")
                continue
            if re.match(r"https?://", link):
                external.setdefault(link, set()).add(rel)
                continue
            internal += 1
            parts = urllib.parse.urlsplit(link)
            target_path = urllib.parse.unquote(parts.path)
            if target_path.startswith("/"):
                if not target_path.startswith(prefix):
                    bad(f'link "{link}" leaves the site: it must start with {prefix}')
                    continue
                target = os.path.join(out, target_path[len(prefix):])
            elif target_path == "":
                target = path
            else:
                target = os.path.join(os.path.dirname(path), target_path)
            found = resolve(target)
            if not found:
                bad(f'link "{link}" leads to no page')
            elif parts.fragment and found.endswith(".html") and urllib.parse.unquote(parts.fragment) not in pages[found].ids:
                bad(f'link "{link}": the page has no such anchor')

    return issues, external, len(pages), internal


def name_of(rel: str) -> str:
    return os.path.basename(rel)


def check_site_files(out: str) -> list[str]:
    issues = []
    sitemap = os.path.join(out, "sitemap.xml")
    if not os.path.isfile(sitemap):
        issues.append("sitemap.xml is missing")
    else:
        try:
            ET.parse(sitemap)
        except ET.ParseError as err:
            issues.append(f"sitemap.xml does not parse: {err}")
    css = open(CSS, encoding="utf-8").read()
    if len(css.encode()) > CSS_BUDGET_BYTES:
        issues.append(f"site.css is {len(css.encode())} bytes; the budget is {CSS_BUDGET_BYTES}")
    if re.search(r"@import|url\(\s*['\"]?(https?:)?//", css):
        issues.append("site.css loads something from another site (@import or url())")
    if "outline: none" in re.sub(r"main:focus\s*\{[^}]*\}", "", css) or "outline:0" in css.replace(" ", ""):
        issues.append("site.css removes a focus outline")
    return issues


def check_markdown(external: dict[str, set[str]]) -> tuple[list[str], int]:
    issues, count, files = [], 0, []
    for entry in MARKDOWN_GLOBS:
        path = os.path.join(ROOT, entry)
        if os.path.isdir(path):
            for folder, _, names in os.walk(path):
                files += [os.path.join(folder, n) for n in names if n.endswith(".md")]
        elif os.path.isfile(path):
            files.append(path)
    docs = os.path.join(ROOT, "docs") + os.sep
    for path in sorted(files):
        rel = os.path.relpath(path, ROOT)
        text = re.sub(r"```.*?```", "", open(path, encoding="utf-8").read(), flags=re.S)
        text = re.sub(r"`[^`\n]*`", "", text)
        for link in re.findall(r"\]\(([^)\s]+)\)", text) + re.findall(r"<(https?://[^>\s]+)>", text):
            if re.match(r"https?://", link):
                external.setdefault(link, set()).add(rel)
                continue
            if link.startswith(("#", "mailto:")):
                continue
            count += 1
            target = os.path.normpath(os.path.join(os.path.dirname(path), link.split("#")[0]))
            if not os.path.exists(target):
                issues.append(f'{rel}: link "{link}" leads to no file')
            elif path.startswith(docs) and not (target + os.sep).startswith(docs) and target != docs.rstrip(os.sep):
                issues.append(f'{rel}: link "{link}" leaves docs/ and would break on the site; use the full GitHub URL')
    return issues, count


def check_e2e_inventory() -> list[str]:
    """Every live scenario is listed in the suite's README and in the plan."""
    e2e = os.path.join(ROOT, "test", "e2e")
    issues = []
    scenarios = sorted(n for n in os.listdir(e2e) if os.path.isfile(os.path.join(e2e, n, "chainsaw-test.yaml")))
    for name in ("README.md", "PLAN.md"):
        text = open(os.path.join(e2e, name), encoding="utf-8").read()
        listed = set(re.findall(r"^\|(?: S\d+ \|)? `([a-z0-9-]+)` \|", text, flags=re.M))
        for scenario in scenarios:
            if scenario not in listed:
                issues.append(f"test/e2e/{name}: scenario {scenario} has no row")
        for row in sorted(listed - set(scenarios)):
            if name == "README.md" and not os.path.isdir(os.path.join(e2e, row)):
                continue  # the README's other tables hold selectors, not folders
            issues.append(f"test/e2e/{name}: row {row} has no scenario folder")
    return issues


def check_external(external: dict[str, set[str]]) -> tuple[list[str], list[str]]:
    repo = "https://github.com/kyleroot/karpenter-provider-vultr"

    def fetch(url: str):
        request = urllib.request.Request(url.split("#")[0], headers={"User-Agent": "Mozilla/5.0 (docs link check)"})
        try:
            with urllib.request.urlopen(request, timeout=20) as response:
                return url, response.status
        except urllib.error.HTTPError as err:
            return url, err.code
        except Exception as err:  # noqa: BLE001 - any network failure is reported the same way
            return url, str(err)

    urls = sorted(u for u in external if not u.startswith(repo))
    with ThreadPoolExecutor(8) as pool:
        results = list(pool.map(fetch, urls))
    failures, notes = [], []
    for url, status in results:
        where = ", ".join(sorted(external[url]))[:100]
        if status == 200:
            continue
        # Some sites refuse scripts and serve browsers; that is not a broken link.
        (notes if status in (401, 403, 429) else failures).append(f"{status}  {url}  (in {where})")
    return failures, notes


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--links", action="store_true", help="also request every external link")
    parser.add_argument("--contrast-table", action="store_true", help="print the contrast table as Markdown and exit")
    args = parser.parse_args()

    if args.contrast_table:
        print("| Role | Foreground | Background | Ratio | Needs |\n|---|---|---|---|---|")
        for what, fg, bg, ratio, least in contrast_table():
            print(f"| {what[0].upper() + what[1:]} | `{fg}` | `{bg}` | {ratio:.2f}:1 | {least}:1 |")
        return 0

    if not shutil.which("hugo"):
        print("hugo is not installed", file=sys.stderr)
        return 2

    issues: list[str] = []
    with tempfile.TemporaryDirectory() as out:
        base_url, warnings = build(out)
        issues += [f"hugo: {w.strip()}" for w in warnings]
        page_issues, external, pages, internal = check_pages(out, base_url)
        issues += page_issues
        issues += check_site_files(out)
    md_issues, md_links = check_markdown(external)
    issues += md_issues
    issues += check_e2e_inventory()
    for what, fg, bg, ratio, least in contrast_table():
        if ratio < least:
            issues.append(f"contrast: {what} is {ratio:.2f}:1 ({fg} on {bg}); it needs {least}:1")

    print(f"{pages} pages, {internal} internal links, {md_links} relative Markdown links, {len(CONTRAST_PAIRS)} colour pairs")
    if args.links:
        failures, notes = check_external(external)
        print(f"{len(external)} external links requested")
        for note in notes:
            print(f"  note (refused a script, check by hand): {note}")
        issues += [f"external link: {f}" for f in failures]

    for issue in issues:
        print(f"  FAIL  {issue}")
    print("OK: 0 issues" if not issues else f"{len(issues)} issue(s)")
    return 1 if issues else 0


if __name__ == "__main__":
    sys.exit(main())
