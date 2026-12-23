// Folder-icon resolution for the lazy tree's directory rows (the vscode-icons
// folder half) and the Monaco preview's language mapping.
import { describe, expect, it } from 'vitest'
import { fileIconName, folderIconBody, loadFileIcons } from './fileicons'
import { monacoLangForFile } from './monacoPreview'

describe('folderIconBody', () => {
  it('resolves null until the icon collection loads', () => {
    expect(folderIconBody('src', false, false)).toBeNull()
  })

  it('maps typed directories, the default fallback and the root', async () => {
    await loadFileIcons()

    const src = folderIconBody('src', false, false)
    expect(src?.name).toBe('folder-type-src')
    expect(src?.body).toBeTruthy()
    expect(src?.width).toBe(16)

    // Case-insensitive directory names; the opened variant swaps the key.
    expect(folderIconBody('E2E', false, false)?.name).toBe('folder-type-test')
    expect(folderIconBody('src', true, false)?.name).toBe('folder-type-src-opened')

    // Unknown directories fall back to the default folder icons.
    expect(folderIconBody('whatever', false, false)?.name).toBe('default-folder')
    expect(folderIconBody('whatever', true, false)?.name).toBe('default-folder-opened')

    // The workspace root has its own icon pair.
    expect(folderIconBody('proj', false, true)?.name).toBe('default-root-folder')
    expect(folderIconBody('proj', true, true)?.name).toBe('default-root-folder-opened')
  })
})

describe('monacoLangForFile', () => {
  it('maps extensions and compound suffixes to language ids', () => {
    expect(monacoLangForFile('main.go')).toBe('go')
    expect(monacoLangForFile('index.ts')).toBe('typescript')
    expect(monacoLangForFile('types.d.ts')).toBe('typescript') // compound beats .ts
    expect(monacoLangForFile('app.min.js')).toBe('javascript')
    expect(monacoLangForFile('style.scss')).toBe('scss')
    expect(monacoLangForFile('Dockerfile')).toBe('dockerfile')
    expect(monacoLangForFile('run.sh')).toBe('shell')
  })

  it('returns empty for unknown or extensionless names', () => {
    expect(monacoLangForFile('data.unknownext')).toBe('')
    expect(monacoLangForFile('Makefile')).toBe('')
    expect(monacoLangForFile('')).toBe('')
  })
})
