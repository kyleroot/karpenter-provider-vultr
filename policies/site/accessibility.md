# Documentation site: accessibility

The site targets **WCAG 2.2 Level AA** in its layouts, its stylesheet and its pages.

Rules marked *(checked)* are verified by `make docs-check`. The rest need a person, and are listed under [Checks by hand](#checks-by-hand).

## Colour and contrast

- Text has a contrast ratio of at least **4.5:1** against its background *(checked, for the pairs below)*.
- Colour is never the only signal. Links are always underlined; the current page in the navigation is bold, not underlined, and marked with `»` as well as with `aria-current`.
- A new colour, or a new pairing of existing ones, is added to `CONTRAST_PAIRS` in `hack/docs-check.py` and to this table in the same change.

The palette, as computed by `hack/docs-check.py --contrast-table` from the custom properties in `site.css`:

| Role | Foreground | Background | Ratio | Needs |
|---|---|---|---|---|
| Body text on the page | `#000` | `#fff` | 21.00:1 | 4.5:1 |
| Link on the page | `#0000ee` | `#fff` | 9.40:1 | 4.5:1 |
| Visited link on the page | `#551a8b` | `#fff` | 11.01:1 | 4.5:1 |
| Hovered link on the page | `#b00000` | `#fff` | 7.38:1 | 4.5:1 |
| Body text on the navigation column | `#000` | `#eeeeee` | 18.10:1 | 4.5:1 |
| Link on the navigation column | `#0000ee` | `#eeeeee` | 8.10:1 | 4.5:1 |
| Visited link on the navigation column | `#551a8b` | `#eeeeee` | 9.49:1 | 4.5:1 |
| Hovered link on the navigation column | `#b00000` | `#eeeeee` | 6.36:1 | 4.5:1 |
| Project name on the banner | `#ffffff` | `#003366` | 12.61:1 | 4.5:1 |
| Tagline on the banner | `#cfd8e8` | `#003366` | 8.79:1 | 4.5:1 |
| H2 bar text | `#ffffff` | `#525d76` | 6.59:1 | 4.5:1 |
| H3 bar text | `#ffffff` | `#6a7592` | 4.59:1 | 4.5:1 |
| Table header text | `#000` | `#d0d8e8` | 14.67:1 | 4.5:1 |
| Link in a shaded table row | `#0000ee` | `#f7f7f7` | 8.77:1 | 4.5:1 |
| Visited link in a shaded table row | `#551a8b` | `#f7f7f7` | 10.28:1 | 4.5:1 |
| Code text on its background | `#000` | `#f4f4f4` | 19.09:1 | 4.5:1 |
| Focused element text on its highlight | `#000` | `#ffff66` | 19.75:1 | 4.5:1 |

The h3 bar has the least margin. Do not lighten it.

## Structure and semantics

- `<html>` declares the page's language *(checked)*.
- Each page has `<header>`, `<main id="main">`, `<footer>` and labelled `<nav>` elements *(checked)*.
- Each page has exactly one `<h1>`, and no heading level is skipped going down *(checked)*. Sections of a page start at `##`; the layout supplies the `<h1>` from the page's title.
- Each page has its own `<title>` *(checked)*.
- The current page is marked with `aria-current="page"` in the navigation and the breadcrumb.

## Keyboard and focus

- The first link on every page is **Skip to content**, leading to `#main` *(checked)*.
- Everything that can be used with a mouse can be reached and used with the keyboard, in reading order.
- Focus is always visible. The stylesheet's `:focus-visible` outline and highlight are not removed or weakened *(checked, for `outline: none`)*.
- A table wider than the page scrolls inside its own region, which can take focus so that the keyboard can scroll it.

## Reflow and zoom

- No horizontal scrolling of the page at a width of **320 CSS pixels**, or at **200%** zoom. Below 48rem the navigation column moves above the text.
- Only `<pre>` blocks and tables may scroll sideways, each inside itself.
- Sizes are in `rem` or `em`, so that the text follows the reader's browser setting.
- The site has no animation. If any is ever added, it respects `prefers-reduced-motion`.

## Images and tables

- An image that carries information has `alt` text that says the same thing; a decorative one has `alt=""` *(checked, that the attribute is present)*.
- Table header cells have `scope` *(checked)*. Markdown tables get it from `website/layouts/_default/_markup/render-table.html`.
- Diagrams drawn in text, as in the Architecture page, are followed by a description in prose of what they show.

## Checks by hand

After a change to a layout or to the stylesheet:

1. Tab through a page from the top: the skip link appears first, the order follows the page, and focus is visible at every stop.
2. Look at a long page with tables (Resources, Operations) at 320 pixels wide and at 200% zoom.
3. From time to time, read the home page and one long page with a screen reader (Orca, VoiceOver or NVDA), and run an automated audit (axe or Lighthouse).
