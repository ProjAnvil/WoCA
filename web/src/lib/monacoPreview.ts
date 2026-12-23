// Monaco for the file preview pane (the VS Code editor core, npm:
// monaco-editor). It lazy-loads as its own chunk on first file open — the
// panel and the page never pay for it until then.
//
// What registers: the core editor + every Monarch tokenizer
// (basic-languages/monaco.contribution — go, python, rust, typescript,
// shell, yaml, …), plus the json/css/html contributions with their workers.
// The typescript *service* (validation, suggestions) is deliberately not
// registered — the preview is read-only colorization; ts/js colorize through
// the basic tokenizer. Worker requests route by workerId.

import type * as MonacoApi from 'monaco-editor/editor/editor.api'

let monacoPromise: Promise<typeof MonacoApi> | null = null

export function loadMonaco(): Promise<typeof MonacoApi> {
  if (!monacoPromise) {
    monacoPromise = (async () => {
      const monaco = await import('monaco-editor/editor/editor.api')
      // Worker constructors are tiny stubs; the worker files themselves are
      // separate assets the browser fetches only when a worker starts.
      const [{ default: EditorWorker }, { default: JsonWorker }, { default: CssWorker }, { default: HtmlWorker }] =
        await Promise.all([
          import('monaco-editor/editor/editor.worker?worker'),
          import('monaco-editor/language/json/json.worker?worker'),
          import('monaco-editor/language/css/css.worker?worker'),
          import('monaco-editor/language/html/html.worker?worker'),
        ])
      ;(self as unknown as { MonacoEnvironment?: unknown }).MonacoEnvironment = {
        getWorker: (workerId: string) => {
          switch (workerId) {
            case 'json':
              return new JsonWorker()
            case 'css':
              return new CssWorker()
            case 'html':
              return new HtmlWorker()
            default:
              return new EditorWorker()
          }
        },
      }
      await Promise.all([
        // Side-effect registrations (tokenizers + json/css/html workers).
        // These resolve to real .js files that ship no .d.ts — hence the
        // expect-error, which self-clears if monaco ever ships types.
        // @ts-expect-error no declaration file for the contribution module
        import('monaco-editor/basic-languages/monaco.contribution'),
        // @ts-expect-error no declaration file for the contribution module
        import('monaco-editor/language/json/monaco.contribution'),
        // @ts-expect-error no declaration file for the contribution module
        import('monaco-editor/language/css/monaco.contribution'),
        // @ts-expect-error no declaration file for the contribution module
        import('monaco-editor/language/html/monaco.contribution'),
      ])
      return monaco
    })()
  }
  return monacoPromise
}

// Extension → Monaco language id. Only tokenizer-backed languages (the
// basic set above); unknown extensions render as plain text.
const MONACO_LANGS: Record<string, string> = {
  go: 'go',
  rs: 'rust',
  py: 'python',
  pyi: 'python',
  rb: 'ruby',
  php: 'php',
  java: 'java',
  kt: 'kotlin',
  kts: 'kotlin',
  swift: 'swift',
  c: 'cpp',
  h: 'cpp',
  cpp: 'cpp',
  cc: 'cpp',
  cxx: 'cpp',
  hpp: 'cpp',
  hh: 'cpp',
  cs: 'csharp',
  m: 'objective-c',
  mm: 'objective-c',
  ts: 'typescript',
  tsx: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  js: 'javascript',
  jsx: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  json: 'json',
  jsonc: 'json',
  yml: 'yaml',
  yaml: 'yaml',
  toml: 'ini',
  ini: 'ini',
  cfg: 'ini',
  conf: 'ini',
  env: 'ini',
  xml: 'xml',
  html: 'html',
  htm: 'html',
  vue: 'html',
  svelte: 'html',
  css: 'css',
  scss: 'scss',
  less: 'less',
  sql: 'sql',
  sh: 'shell',
  bash: 'shell',
  zsh: 'shell',
  fish: 'shell',
  ps1: 'powershell',
  bat: 'bat',
  cmd: 'bat',
  dockerfile: 'dockerfile',
  lua: 'lua',
  pl: 'perl',
  pm: 'perl',
  proto: 'protobuf',
  graphql: 'graphql',
  gql: 'graphql',
  dart: 'dart',
  scala: 'scala',
  sbt: 'scala',
  ex: 'elixir',
  exs: 'elixir',
  r: 'r',
  tf: 'hcl',
}

// Compound extensions first (d.ts, min.js, …) so they win over the bare
// last segment — same precedence trick as the tree's file icons. Values
// are the language id's extension key in MONACO_LANGS.
const EXT_COMPOUND: Record<string, string> = {
  'd.ts': 'ts',
  'min.js': 'js',
  'min.css': 'css',
  'config.js': 'js',
  'config.ts': 'ts',
}

/** Monaco language id for a filename ('' = plain text). */
export function monacoLangForFile(name: string): string {
  const lower = name.toLowerCase()
  for (const [compound, key] of Object.entries(EXT_COMPOUND)) {
    if (lower.endsWith('.' + compound)) return MONACO_LANGS[key] ?? ''
  }
  const dot = lower.lastIndexOf('.')
  const ext = dot > 0 ? lower.slice(dot + 1) : lower
  return MONACO_LANGS[ext] ?? ''
}
