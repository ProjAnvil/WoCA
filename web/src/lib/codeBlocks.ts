import DOMPurify from 'dompurify'
import { highlightCode } from './highlight'

export interface CodeCopyLabels {
  copy: string
  copied: string
}

const ICONS = `<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg><svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>`

/**
 * Post-render DOM decoration for fenced code blocks: wraps each <pre> in a
 * .code-block with a language header and a copy button. Runs AFTER
 * sanitization on the live DOM (never inside the sanitized HTML string —
 * v-html replaces it every tick) and binds one delegated click listener per
 * container. Idempotent; call again after content swaps.
 */
export function decorateCodeBlocks(root: HTMLElement, labels: CodeCopyLabels): void {
  if (!root.dataset.codeCopyBound) {
    root.dataset.codeCopyBound = '1'
    root.addEventListener('click', (e) => {
      const btn = (e.target as HTMLElement).closest<HTMLButtonElement>('.code-copy')
      if (!btn) return
      const block = btn.closest<HTMLElement>('.code-block')
      // A rendered mermaid diagram keeps its source in a data attribute (the
      // <pre> it copied from is gone); plain code blocks copy the <code>.
      const text =
        block?.querySelector('pre code')?.textContent ?? block?.dataset.mermaidSource ?? ''
      if (!text) return
      void navigator.clipboard.writeText(text).then(() => {
        btn.classList.add('copied')
        btn.setAttribute('aria-label', labels.copied)
        window.setTimeout(() => {
          btn.classList.remove('copied')
          btn.setAttribute('aria-label', labels.copy)
        }, 1800)
      })
    })
  }
  for (const pre of Array.from(root.querySelectorAll('pre'))) {
    if (pre.parentElement?.classList.contains('code-block')) continue
    const code = pre.querySelector('code')
    const lang =
      Array.from(code?.classList ?? [])
        .find((c) => c.startsWith('language-'))
        ?.slice('language-'.length) ?? ''
    const wrap = document.createElement('div')
    wrap.className = 'code-block'
    const head = document.createElement('div')
    head.className = 'code-head'
    const label = document.createElement('span')
    label.className = 'code-lang'
    label.textContent = lang || 'text'
    const btn = document.createElement('button')
    btn.type = 'button'
    btn.className = 'code-copy'
    btn.setAttribute('aria-label', labels.copy)
    btn.innerHTML = ICONS
    head.append(label, btn)
    pre.replaceWith(wrap)
    wrap.append(head, pre)
    if (lang === 'mermaid') {
      // Keep the source reachable for the copy button once the <pre> is
      // replaced by the rendered view.
      wrap.dataset.mermaidSource = code?.textContent ?? ''
      void renderMermaidInto(wrap, wrap.dataset.mermaidSource)
    }
  }
}

// ---- mermaid diagrams (fenced ```mermaid blocks) ----

/** Sanitizer profile for rendered diagram SVG: the diagram is model-authored
 * (untrusted) markup rendered into the host DOM, and mermaid v13 does not
 * sanitize its own output (v12's securityLevel/DOMPurify pass is gone), so
 * this pass is the isolation boundary. foreignObject stays because some
 * diagram types (block/usecase/venn) lay labels out with it; DOMPurify
 * sanitizes its HTML content under the html profile. */
const MERMAID_SANITIZE: Parameters<typeof DOMPurify.sanitize>[1] = {
  USE_PROFILES: { svg: true, svgFilters: true, html: true },
  ADD_TAGS: ['foreignObject'],
}

let mermaidSeq = 0

/** Mermaid theme following the light/dark toggle (html.dark), the same mode
 * signal the shiki dual themes key off. */
function currentMermaidTheme(): 'default' | 'dark' {
  return document.documentElement.classList.contains('dark') ? 'dark' : 'default'
}

let themeObserver: MutationObserver | null = null

/** Re-render diagrams whose baked theme fallbacks went stale after a theme
 * flip. The --mermaid-* token overrides in chat.css follow html.dark without
 * a re-render; per-diagram accent palettes do not, so those are refreshed.
 * One document-level observer, created only after the first diagram renders.
 * A render in flight marks its .code-block wrapper pending, and the sweep
 * skips pending wrappers so rapid toggles cannot stack concurrent renders of
 * the same diagram. */
function watchMermaidTheme(): void {
  if (themeObserver) return
  themeObserver = new MutationObserver(() => {
    const theme = currentMermaidTheme()
    for (const view of Array.from(document.querySelectorAll<HTMLElement>('.mermaid-view'))) {
      const host = view.closest<HTMLElement>('.code-block') ?? view
      if (view.dataset.mermaidTheme === theme || host.dataset.mermaidPending === '1') continue
      void renderMermaidInto(host, view.dataset.mermaidSource ?? '')
    }
  })
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
}

/**
 * Lazy-render a mermaid diagram inside its .code-block wrapper: dynamic
 * import (the mermaid chunk loads only when a diagram is on the page),
 * render to an SVG string, sanitize, and swap the <pre> for a .mermaid-view
 * div. On failure the fenced source simply stays visible in the <pre>. A
 * render landing on a node v-html has since replaced is inert (same
 * convention as the shiki pass). While a render is in flight the wrapper
 * carries data-mermaid-pending, which the theme sweep respects — including
 * across the converging re-render, which re-marks the wrapper before its
 * first await and owns the flag from there (the outer call's cleanup skips
 * it, so no window exists where an in-flight render is unmarked).
 */
async function renderMermaidInto(wrap: HTMLElement, source: string): Promise<void> {
  if (!source) return
  wrap.dataset.mermaidPending = '1'
  const theme = currentMermaidTheme()
  // Set when the completion-time staleness re-check hands off to a fresh
  // render: the flag then belongs to the re-entered call, and this call's
  // finally must NOT clear it.
  let handedOff = false
  try {
    const mermaid = (await import('mermaid')).default
    const { svg } = await mermaid.render(`woca-mermaid-${++mermaidSeq}`, source, {
      config: { theme },
    })
    if (!wrap.isConnected) return
    const view = document.createElement('div')
    view.className = 'mermaid-view'
    view.dataset.mermaidTheme = theme
    view.dataset.mermaidSource = wrap.dataset.mermaidSource ?? source
    view.innerHTML = DOMPurify.sanitize(svg, MERMAID_SANITIZE)
    for (const old of Array.from(wrap.querySelectorAll('pre, .mermaid-view'))) old.remove()
    wrap.append(view)
    watchMermaidTheme()
    delete wrap.dataset.mermaidPending
    // A flip during the render leaves the baked fallbacks one theme behind;
    // one converging re-render, which re-marks the wrapper pending itself.
    if (theme !== currentMermaidTheme()) {
      handedOff = true
      void renderMermaidInto(wrap, source)
    }
  } catch {
    // Parse or render failure: the source <pre> is the honest fallback.
  } finally {
    if (!handedOff) delete wrap.dataset.mermaidPending
  }
}

/** Fuses: single blocks over this many lines, or whole containers past this
 * many bytes, stay unhighlighted (re-parse cost outweighs the value). */
const HL_MAX_LINES = 200
const HL_MAX_TOTAL_BYTES = 64_000

/**
 * Syntax-highlight already-decorated chat code blocks (same lazy shiki
 * engine + dual github themes as the file preview). Spans are injected on
 * the live DOM after sanitization; the .shiki-host class scopes the
 * dark-mode color swap from panels.css. Idempotent; async per block — a
 * write landing on a node that v-html has since replaced is inert.
 */
export function highlightCodeBlocks(root: HTMLElement): void {
  const codes = Array.from(root.querySelectorAll<HTMLElement>('.code-block pre code'))
  let budget = HL_MAX_TOTAL_BYTES
  for (const code of codes) {
    if (code.dataset.hlDone === '1') continue
    code.dataset.hlDone = '1'
    const text = code.textContent ?? ''
    budget -= text.length
    const lang =
      Array.from(code.classList)
        .find((c) => c.startsWith('language-'))
        ?.slice('language-'.length) ?? ''
    const lines = text.split('\n').length
    if (!lang || lang === 'text' || lines > HL_MAX_LINES || budget < 0) continue
    void highlightCode(text, lang).then((html) => {
      if (!html) return
      const tpl = document.createElement('template')
      tpl.innerHTML = html
      const inner = tpl.content.querySelector('code')
      if (inner) {
        code.innerHTML = inner.innerHTML
        code.classList.add('shiki-host')
      }
    })
  }
}
