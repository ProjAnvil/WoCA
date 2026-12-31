import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { markdownToPlain, renderMarkdown } from './markdown'
import { decorateCodeBlocks } from './codeBlocks'

// The mermaid mock lets the lazy-import path be observed: mermaidLoads counts
// dynamic imports of the chunk, renderMock stands in for the real renderer.
const { mermaidLoads, renderMock } = vi.hoisted(() => ({
  mermaidLoads: { count: 0 },
  renderMock: vi.fn(),
}))
vi.mock('mermaid', () => {
  mermaidLoads.count += 1
  return {
    default: {
      render: renderMock,
    },
  }
})

describe('markdownToPlain', () => {
  it('passes plain text through', () => {
    expect(markdownToPlain('just text')).toBe('just text')
  })
  it('drops heading and emphasis markers', () => {
    expect(markdownToPlain('## Title\n\n**bold** and *em* and ~~del~~')).toBe(
      'Title\n\nbold and em and del',
    )
  })
  it('renders links as label (href)', () => {
    expect(markdownToPlain('[docs](https://x.dev)')).toBe('docs (https://x.dev)')
  })
  it('keeps code blocks verbatim without fences', () => {
    expect(markdownToPlain('```js\nconst a = 1\n```')).toBe('const a = 1')
  })
  it('prefixes list items and indents nesting', () => {
    expect(markdownToPlain('- a\n- b')).toBe('- a\n- b')
    expect(markdownToPlain('1. a\n2. b')).toBe('1. a\n2. b')
  })
  it('joins table cells visibly', () => {
    expect(markdownToPlain('| a | b |\n| --- | --- |\n| 1 | 2 |')).toBe('a | b\n1 | 2')
  })
  it('prefixes blockquote lines', () => {
    expect(markdownToPlain('> quoted')).toBe('> quoted')
  })
  it('keeps hr and strips inline html', () => {
    expect(markdownToPlain('a\n\n---\n\n<b>bold</b>')).toBe('a\n\n---\n\nbold')
  })
  it('handles empty input', () => {
    expect(markdownToPlain('')).toBe('')
  })
  it('keeps image alts, hard breaks, and escapes', () => {
    expect(markdownToPlain('![logo](x.png)')).toBe('logo')
    expect(markdownToPlain('a  \nb')).toBe('a\nb')
    expect(markdownToPlain('\\*not em\\*')).toBe('*not em*')
  })
  it('keeps task list markers and nested indentation', () => {
    expect(markdownToPlain('- [x] done\n- [ ] todo')).toBe('- [x] done\n- [ ] todo')
    expect(markdownToPlain('- a\n  - b')).toBe('- a\n  - b')
  })
  it('renders bare autolinks without duplication', () => {
    expect(markdownToPlain('<https://x.dev>')).toBe('https://x.dev')
  })
  it('strips block-level html to its text', () => {
    expect(markdownToPlain('<div>x</div>\n\ntext')).toBe('x\n\ntext')
  })
})

const labels = { copy: 'Copy code', copied: 'Code copied' }

// Same fixture shape as codeBlocks.test.ts: a leading paragraph so the fenced
// block keeps its <pre> through DOMPurify under happy-dom. Roots are attached
// to the document because the mermaid pass drops renders on detached nodes.
const md = (source: string) => `intro\n\n${source}`

const roots: HTMLElement[] = []

function makeRoot(source: string) {
  const root = document.createElement('div')
  root.innerHTML = renderMarkdown(source)
  document.body.append(root)
  roots.push(root)
  return root
}

// The dynamic mermaid import goes through vitest's mock registry, which
// settles across several micro- AND macrotasks; interleave both.
async function flush(rounds = 8) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve()
    await new Promise((r) => setTimeout(r, 0))
  }
}

describe('mermaid fenced blocks', () => {
  beforeEach(() => {
    renderMock.mockReset()
  })
  afterEach(() => {
    document.documentElement.classList.remove('dark')
    for (const root of roots.splice(0)) root.remove()
  })

  // Lazy path — deliberately FIRST among the mermaid cases: the mock factory
  // runs at most once per file (the mocked chunk is cached after the first
  // dynamic import), so the absolute count can only stay 0 if NOTHING has
  // imported mermaid yet — a static top-level import would already have run
  // the factory at file-import time and fail this assertion.
  it('does not load the mermaid chunk when no mermaid block is present', async () => {
    const root = makeRoot(md('```go\nfmt.Println(1)\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    expect(mermaidLoads.count).toBe(0)
    expect(renderMock).not.toHaveBeenCalled()
    // Non-mermaid fences keep the plain decorated code block.
    expect(root.querySelector('.code-block pre code')).toBeTruthy()
    expect(root.querySelector('.mermaid-view')).toBeNull()
  })

  it('loads the mermaid chunk exactly when a diagram renders', async () => {
    // resetModules clears the mocked chunk's cache so this case observes the
    // import itself (the factory re-runs on the next dynamic import); the
    // module under test is re-imported fresh so it goes through the reset
    // registry instead of the file-level static binding.
    vi.resetModules()
    const before = mermaidLoads.count
    renderMock.mockResolvedValue({ svg: '<svg xmlns="http://www.w3.org/2000/svg"/>' })
    const { decorateCodeBlocks: decorateFresh } = await import('./codeBlocks')
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateFresh(root, labels)
    await flush()
    expect(mermaidLoads.count).toBe(before + 1)
    expect(renderMock).toHaveBeenCalledTimes(1)
  })

  it('renders a mermaid fence into a sanitized .mermaid-view', async () => {
    renderMock.mockResolvedValue({
      svg: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><g><rect width="10" height="10"/></g></svg>',
    })
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    const view = root.querySelector('.mermaid-view')
    expect(view).toBeTruthy()
    // happy-dom's DOMParser drops the SVG namespace on the root, so
    // DOMPurify's svg profile strips the <svg> wrapper here (browsers keep
    // it); the diagram body surviving sanitize is the honest assertion.
    expect(view!.innerHTML).toContain('<rect')
    expect(renderMock).toHaveBeenCalledTimes(1)
    // The header keeps the mermaid language label; the source <pre> is gone.
    expect(root.querySelector('.code-lang')?.textContent).toBe('mermaid')
    expect(root.querySelector('pre')).toBeNull()
  })

  it('strips script and event handlers from the rendered svg', async () => {
    renderMock.mockResolvedValue({
      svg: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><script>alert(1)</script>'
        + '<image href="javascript:alert(1)"/><rect width="4" height="4" onload="alert(1)"/></svg>',
    })
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    const view = root.querySelector('.mermaid-view')
    expect(view).toBeTruthy()
    const html = view!.innerHTML
    expect(html).not.toContain('<script')
    expect(html).not.toContain('onload')
    expect(html).not.toContain('javascript:')
  })

  it('keeps the fenced source visible when rendering fails', async () => {
    renderMock.mockRejectedValue(new Error('bad diagram'))
    const root = makeRoot(md('```mermaid\nnot a diagram\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    expect(root.querySelector('.mermaid-view')).toBeNull()
    expect(root.querySelector('pre code')?.textContent).toContain('not a diagram')
  })

  it('renders with the dark theme when html.dark is set', async () => {
    document.documentElement.classList.add('dark')
    renderMock.mockResolvedValue({ svg: '<svg xmlns="http://www.w3.org/2000/svg"/>' })
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    expect(renderMock).toHaveBeenCalledWith(
      expect.any(String),
      'graph TD\nA-->B\n',
      expect.objectContaining({ config: { theme: 'dark' } }),
    )
  })

  it('re-renders stale diagrams after a theme flip', async () => {
    renderMock.mockResolvedValue({ svg: '<svg xmlns="http://www.w3.org/2000/svg"/>' })
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    expect(renderMock).toHaveBeenCalledTimes(1)
    document.documentElement.classList.add('dark')
    await new Promise((r) => setTimeout(r, 0))
    await flush()
    expect(renderMock).toHaveBeenCalledTimes(2)
    expect(renderMock).toHaveBeenLastCalledWith(
      expect.any(String),
      'graph TD\nA-->B\n',
      expect.objectContaining({ config: { theme: 'dark' } }),
    )
    // Only one view exists after the re-render (no duplicate).
    expect(root.querySelectorAll('.mermaid-view')).toHaveLength(1)
  })

  it('does not start a second render while one is still in flight', async () => {
    // Deferred renders so "in flight" is observable: the pending flag lives
    // on the .code-block wrapper while a render runs, and the theme sweep
    // must skip a diagram whose wrapper is pending instead of stacking a
    // concurrent render of the same source.
    let release!: (svg: string) => void
    renderMock.mockImplementation(
      () => new Promise((resolve) => { release = (svg: string) => resolve({ svg }) }),
    )
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    release('<svg xmlns="http://www.w3.org/2000/svg"/>')
    await flush()
    expect(renderMock).toHaveBeenCalledTimes(1)
    // Flip to dark: the sweep starts re-render #2 and leaves it pending.
    document.documentElement.classList.add('dark')
    await new Promise((r) => setTimeout(r, 0))
    await flush(2)
    expect(renderMock).toHaveBeenCalledTimes(2)
    // Flip away and back while #2 is pending: the last sweep sees a stale
    // view but its wrapper is pending — no third render may start.
    document.documentElement.classList.remove('dark')
    await new Promise((r) => setTimeout(r, 0))
    document.documentElement.classList.add('dark')
    await new Promise((r) => setTimeout(r, 0))
    await flush(2)
    expect(renderMock).toHaveBeenCalledTimes(2)
    release('<svg xmlns="http://www.w3.org/2000/svg"/>')
    await flush()
    // #2 completes under dark and matches the current theme: settled at 2.
    expect(renderMock).toHaveBeenCalledTimes(2)
    expect(root.querySelectorAll('.mermaid-view')).toHaveLength(1)
  })

  it('keeps the wrapper pending across the converging re-render', async () => {
    // Re-entry window: render #1 completes after a mid-flight theme flip,
    // which hands off to a converging render #2. The handoff must keep the
    // wrapper marked pending (the re-entered call re-marks it before its
    // first await and owns the flag), so flips landing while #2 runs cannot
    // stack a third render.
    let release!: (svg: string) => void
    renderMock.mockImplementation(
      () => new Promise((resolve) => { release = (svg: string) => resolve({ svg }) }),
    )
    const root = makeRoot(md('```mermaid\ngraph TD\nA-->B\n```'))
    decorateCodeBlocks(root, labels)
    await flush()
    // Flip while #1 is in flight, then let #1 finish: its staleness re-check
    // starts the converging render #2 (theme dark), which stays pending.
    document.documentElement.classList.add('dark')
    await new Promise((r) => setTimeout(r, 0))
    release('<svg xmlns="http://www.w3.org/2000/svg"/>')
    await flush(2)
    expect(renderMock).toHaveBeenCalledTimes(2)
    // Flip away and back while #2 is pending: the view still shows #1's
    // default theme, so the dark sweep is stale — but the wrapper is
    // pending (owned by #2), so no third render may start.
    document.documentElement.classList.remove('dark')
    await new Promise((r) => setTimeout(r, 0))
    document.documentElement.classList.add('dark')
    await new Promise((r) => setTimeout(r, 0))
    await flush(2)
    expect(renderMock).toHaveBeenCalledTimes(2)
    release('<svg xmlns="http://www.w3.org/2000/svg"/>')
    await flush()
    // #2 completes under dark and matches: settled at 2, one view.
    expect(renderMock).toHaveBeenCalledTimes(2)
    expect(root.querySelectorAll('.mermaid-view')).toHaveLength(1)
    expect(root.querySelector<HTMLElement>('.mermaid-view')?.dataset.mermaidTheme).toBe('dark')
  })
})
