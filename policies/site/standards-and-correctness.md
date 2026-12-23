# Documentation site: standards and correctness

Rules marked *(checked)* are verified by `make docs-check`.

## Markup and styling

- Valid, semantic HTML5: no obsolete elements, no layout tables, no wrapper elements without a purpose.
- Standard CSS, written by hand in `website/assets/css/site.css`: no framework, no preprocessor.
- Markdown is rendered without raw HTML (Goldmark's default). Do not turn `unsafe` on.
- Code blocks are plain: syntax highlighting is off, so there is no highlighter stylesheet to carry.

## Metadata

Every page has *(all checked)*:

- `<meta charset="utf-8">` and a viewport `<meta>`;
- a `<title>` of its own, and a `<meta name="description">`;
- a canonical `<link>` under the site's base URL.

The site has a `sitemap.xml` that parses *(checked)*.

## Links

The site is served from a path, `/karpenter-provider-vultr/`, not from the root of its host. A link written as `/` or `/installation/` leaves the site and fails.

- Every link inside the site stays under the base path and leads to a page that exists, and its `#fragment`, if any, names an anchor on that page *(checked)*.
- In layouts, build links from Hugo's own values (`.RelPermalink`, `site.Home.RelPermalink`), never from a literal path.
- In `docs/`, link to another page by its file name, as in `[Installation](installation.md)`. This works on GitHub and on the site.
- A link from `docs/` to a file elsewhere in the repository uses the full GitHub URL, since that file is not on the site *(checked, and that the path exists)*.
- Relative links in the READMEs and in these policies lead to files that exist *(checked)*.
- External links answer. `make docs-check-links` requests each one; run it before a release and when adding links. A site that refuses scripts is reported as a note, to be opened by hand.

Addresses of published pages do not change. If a page must move, leave a Hugo `aliases` entry at the old address.

## The build

- `hugo` builds the site with no errors and no warnings *(checked)*. A deprecation warning is fixed when it appears, not left for the release that removes the setting.
- The Hugo version CI uses is pinned in `.github/workflows/docs.yml`.
- `website/` holds no unused layouts, styles or assets.
