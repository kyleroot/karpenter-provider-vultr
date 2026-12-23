# Documentation site: performance and privacy

Rules marked *(checked)* are verified by `make docs-check`.

## Small

- **No JavaScript.** No `<script>` element and no inline event handler *(checked)*. Every page is complete as HTML and CSS.
- **Nothing is loaded from another site**: no web fonts, no CDN, no embedded media, no remote images *(checked)*. The fonts are the reader's own system fonts.
- One stylesheet.

Budgets, to catch growth by accident:

| What | Budget | On 2026-12-23 |
|---|---|---|
| `site.css` | 10 KB *(checked)* | 6.3 KB |
| One page of HTML | 100 KB *(checked)* | 23 KB at most (Design notes) |
| JavaScript | none *(checked)* | none |
| Web fonts | none *(checked)* | none |

## Private

- No analytics, tracking pixels, cookies, advertising or social widgets.
- A reader's browser talks only to the host that serves the site. That host is GitHub Pages, which keeps its own server logs; the project does not see them.

## Safe

- The site is static files: no forms, no server-side code.
- The stylesheet is fingerprinted and loaded with a Subresource Integrity hash *(checked)*.
- A link that opens a new tab (`target="_blank"`) carries `rel="noopener noreferrer"` *(checked)*. The site has none at present, and should not need any.
- The site is published only by the `docs` workflow, from the `main` branch.
