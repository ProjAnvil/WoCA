---
name: interactive-apps
description: "Use when building an interactive app with the AppWrite tool: an exploratory comparison, a what-if calculator, a data table with controls, a mockup the user should click through. Carries the authoring rules that keep apps working inside the chat card."
---

# Authoring Interactive Apps

`AppWrite` delivers a self-contained HTML app the chat renders as an
interactive card. Use it when *manipulating the result* beats reading it:
exploring a range, comparing options, adjusting assumptions. When the answer
is a fixed number or a static list, a table or plain markdown is the better
delivery.

## The contract the preview imposes

The card runs the app inside an isolated frame with a strict offline content
policy and no persistent storage:

- **Single file.** `html` is the complete document — every style and script
  inline. External scripts, styles, fonts, images, `fetch`, `XHR`, and
  WebSocket are blocked at render; do not reference any URL.
- **In-memory state only.** `localStorage`, `sessionStorage`, cookies, and
  IndexedDB are unavailable (they throw). Keep state in JavaScript
  variables; a reload resets the app. Say so in the UI when it matters
  ("changes are not saved").
- **No navigation surface.** The frame is jailed (offline, no storage,
  no credentials), and an ordinary link can still navigate the frame
  itself away — so wire every interaction to in-page behavior; never rely
  on the user following a link out of the app.
- **The card auto-fits the app's height.** Let content size the page
  naturally: no fixed `body` heights, no scroll-hijacking on the document
  element. An inner scroll region (`overflow: auto` on a panel) is fine when
  a data table genuinely needs it.
- **Dark and light.** The user's theme is unknown; use system colors
  (`color-scheme: light dark` plus `prefers-color-scheme` media queries) or
  neutral colors that read on both.

## Interaction guidance

- Prefer direct manipulation over re-submitting: sliders, steppers, toggle
  chips, filter selects. Debounce only genuinely expensive recomputation.
- Label every control with its unit and range ("hours: 1–5").
- Keep controls keyboard-operable: real `<input>` elements (not click-only
  divs), visible focus, arrow keys on sliders.
- Show the derived values prominently — the point is reading the result, not
  the input chrome.
- Small data goes inline (`const DATA = [...]`); when values come from the
  conversation, cite them in the UI or a footnote so the numbers stay
  traceable.

## Workflow

1. Decide whether interactivity pays for itself; otherwise answer with a
   table.
2. Write the app, then call `AppWrite` once with `title` (the card heading),
   `slug` (a stable lowercase-dashes file name — reuse the same slug when
   iterating so the file replaces itself).
3. Verify with a known case: pick two input combinations you can compute by
   hand and check the app agrees before presenting it.
4. Present the card with one or two sentences: what it shows and which knob
   to turn first. The card renders at the tool call's position — do not
   duplicate the whole app as markdown.

Keep the whole app under a few hundred KiB: oversized writes are rejected
outright, not truncated.
