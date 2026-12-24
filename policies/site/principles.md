# Documentation site: principles

The site is at <https://kyleroot.github.io/karpenter-provider-vultr/>. It is built with [Hugo](https://gohugo.io) from the Markdown pages in `docs/`, with the project's own layouts and stylesheet in `website/`.

## 1. One source, two readers

Every page in `docs/` is read in two places: on the site, and as Markdown on GitHub. Both must work. Write plain Markdown; do not use raw HTML or Hugo shortcodes in a page.

A manifest in a guide (`docs/guides/`) can be applied as written, and `test/integration/guides_test.go` applies it to a local API server. A guide that has not been followed on a real cluster says "not yet tested live" at its top.

## 2. Content first

A reader comes to install the provider, to understand it or to fix something. Layout, colour and type serve that. No decoration that competes with the text, no banners or popups.

## 3. The look of a project site of 2000 to 2005, built to today's standards

The site looks like an open source project site of 2000 to 2005, in the manner of the Apache project sites of the time: a banner, a breadcrumb strip, a navigation column on the left, section headings as bars, small sans-serif text on white, classic link colours. It is built with current semantic HTML and CSS and current accessibility practice. Decided on 2026-11-30.

Both halves are kept in every change: a change that modernises the look, or one that reaches the look by old means (layout tables, spacer images, fixed pixel sizes), is wrong.

## 4. Small, and the project's own

No theme, no CSS framework, no JavaScript, no build step other than Hugo. One stylesheet, `website/assets/css/site.css`. System fonts. Every dependency is something to maintain later.

## 5. Correct before clever

Valid markup, working links, accurate metadata. The site says only what the project's documentation says: it adds no claims of its own.

## 6. Say what is known, and when

A statement about behaviour on VKE carries its date and how it was established, and "not yet tested" is said plainly. [Compatibility and API stability](../compatibility-and-api-stability.md) has the rule.

## Related

- [Accessibility](accessibility.md)
- [Standards and correctness](standards-and-correctness.md)
- [Performance and privacy](performance-and-privacy.md)
