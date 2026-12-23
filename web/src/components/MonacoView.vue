<script setup lang="ts">
// The file preview's code pane: Monaco (the VS Code editor core) renders
// the opened file read-only with VS Code's own tokenizer and themes. The
// editor core lazy-loads as its own chunk (lib/monacoPreview) — the panel
// never pays for it until a file is actually opened.
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { editor } from 'monaco-editor/editor/editor.api'
import { loadMonaco, monacoLangForFile } from '../lib/monacoPreview'
import WSkeleton from './ui/WSkeleton.vue'

const props = defineProps<{ value: string; fileName: string; dark: boolean }>()

const host = ref<HTMLElement | null>(null)
const ready = ref(false)
let ed: editor.IStandaloneCodeEditor | null = null
let setTheme: ((dark: boolean) => void) | null = null
let setModelLang: ((lang: string) => void) | null = null
let disposed = false

onMounted(async () => {
  const monaco = await loadMonaco()
  if (disposed || !host.value) return
  ed = monaco.editor.create(host.value, {
    value: props.value,
    language: monacoLangForFile(props.fileName),
    readOnly: true,
    domReadOnly: true,
    minimap: { enabled: false },
    scrollBeyondLastLine: false,
    automaticLayout: true,
    renderLineHighlight: 'none',
    renderWhitespace: 'none',
    occurrencesHighlight: 'off',
    wordWrap: 'on',
    folding: true,
    glyphMargin: false,
    stickyScroll: { enabled: false },
    guides: { indentation: false },
    overviewRulerLanes: 0,
    fontFamily: 'var(--font-mono)',
    fontSize: 12,
    lineHeight: 19,
    scrollbar: { verticalScrollbarSize: 10, horizontalScrollbarSize: 10, useShadows: false },
    theme: props.dark ? 'vs-dark' : 'vs',
  })
  setTheme = (dark: boolean) => monaco.editor.setTheme(dark ? 'vs-dark' : 'vs')
  setModelLang = (lang: string) => {
    const model = ed?.getModel()
    if (model && lang) monaco.editor.setModelLanguage(model, lang)
  }
  ready.value = true
})

watch(
  () => [props.value, props.fileName] as const,
  ([value, fileName]) => {
    const model = ed?.getModel()
    if (!model) return
    model.setValue(value)
    const lang = monacoLangForFile(fileName)
    if (lang && lang !== model.getLanguageId()) setModelLang?.(lang)
  },
)

watch(
  () => props.dark,
  (dark) => setTheme?.(dark),
)

onBeforeUnmount(() => {
  disposed = true
  ed?.dispose()
  ed = null
})
</script>

<template>
  <div class="monaco-view">
    <div
      v-if="!ready"
      class="monaco-loading"
      role="status"
      aria-busy="true"
    >
      <WSkeleton variant="paragraph" :repeat="8" />
    </div>
    <div ref="host" class="monaco-host" :aria-hidden="!ready"></div>
  </div>
</template>

<style scoped>
.monaco-view {
  position: relative;
  width: 100%;
  height: 100%;
}
.monaco-host {
  width: 100%;
  height: 100%;
}
.monaco-loading {
  position: absolute;
  inset: 0;
  padding: 14px 16px;
  pointer-events: none;
}
</style>
