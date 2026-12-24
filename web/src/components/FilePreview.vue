<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import WSkeleton from './ui/WSkeleton.vue'
import { useI18n } from 'vue-i18n'
import { ArrowLeft, CircleAlert } from 'lucide-vue-next'
import { useWorkspaceStore } from '../stores/workspace'
import { useSettingsStore } from '../stores/settings'
import { renderMarkdown } from '../lib/markdown'
import { decorateCodeBlocks } from '../lib/codeBlocks'
import FileIcon from './FileIcon.vue'
import MonacoView from './MonacoView.vue'

const { t } = useI18n()
const store = useWorkspaceStore()
const settings = useSettingsStore()

const file = computed(() => store.preview)

const isMarkdown = computed(() => /\.(md|mdx|markdown)$/i.test(file.value?.name ?? ''))

const mdHtml = computed(() =>
  isMarkdown.value ? renderMarkdown(file.value?.content ?? '') : '',
)

// Language header + copy button on fenced blocks, reapplied on file swaps.
const mdBody = ref<HTMLElement | null>(null)
watch(
  mdHtml,
  async () => {
    await nextTick()
    if (mdBody.value)
      decorateCodeBlocks(mdBody.value, { copy: t('chat.copyCode'), copied: t('chat.codeCopied') })
  },
  { immediate: true, flush: 'post' },
)
</script>

<template>
  <div class="file-preview">
    <div class="fp-head">
      <!-- Narrow shells fold the tree/preview pair into one pane: this back
         button is the exit from preview to tree (hidden ≥641px). -->
      <button class="icon-btn fp-back" type="button" :title="t('workspace.backToFiles')" :aria-label="t('workspace.backToFiles')" @click="store.closePreview()">
        <ArrowLeft :size="15" />
      </button>
      <FileIcon :name="file?.name ?? ''" :size="14" class="fp-file-icon" />
      <span class="fp-title" :title="file?.path">{{ file?.name }}</span>
    </div>

    <div v-if="store.previewLoading" class="fp-state" role="status" aria-busy="true">
      <span class="sr-only">{{ t('common.loading') }}</span>
      <WSkeleton variant="paragraph" :repeat="6" />
    </div>
    <div v-else-if="store.previewError" class="fp-state fp-error" role="alert">
      <CircleAlert :size="16" aria-hidden="true" />
      <p class="fp-error-text">{{ store.previewError }}</p>
      <button class="fp-error-back" type="button" @click="store.closePreview()">
        <ArrowLeft :size="13" /> {{ t('workspace.backToFiles') }}
      </button>
    </div>

    <div v-else class="fp-body" :class="{ 'fp-body-code': !isMarkdown }">
      <div v-if="isMarkdown" ref="mdBody" class="markdown-body" v-html="mdHtml"></div>
      <MonacoView
        v-else
        :value="file?.content ?? ''"
        :file-name="file?.name ?? ''"
        :dark="settings.isDark"
      />
    </div>
  </div>
</template>
