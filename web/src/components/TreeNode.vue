<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ChevronRight } from 'lucide-vue-next'
import type { WorkspaceFile } from '../types'
import { useWorkspaceStore } from '../stores/workspace'
import { isTextPreviewable } from '../lib/files'
import FileIcon from './FileIcon.vue'
import WSkeleton from './ui/WSkeleton.vue'

defineOptions({ name: 'TreeNode' })

const props = defineProps<{ node: WorkspaceFile; depth?: number }>()
const store = useWorkspaceStore()
// Only the root starts expanded — deeper directories render lazily on
// expand (v-if below), so a huge workspace mounts its top level only
// instead of rendering the whole tree in one pass.
const expanded = ref((props.depth ?? 0) === 0)

const isDir = computed(() => props.node.kind === 'dir')
// Markdown ships inline content; every other text file is fetched on demand
// by the workspace store when previewed.
const previewable = computed(
  () => props.node.kind === 'file' && (props.node.content != null || isTextPreviewable(props.node.name)),
)

function onClick() {
  if (isDir.value) {
    expanded.value = !expanded.value
    // First expand of a lazy directory fetches its listing (the children
    // key is undefined until then; a failed fetch leaves it that way, so
    // collapsing and expanding again retries).
    if (expanded.value && props.node.children === undefined) void store.loadChildren(props.node)
  } else if (previewable.value) {
    void store.openPreview(props.node)
  }
}

// A reload (refresh, undo, workspace switch back) swaps the node objects:
// an already-expanded directory whose fresh node has no children yet
// fetches them again instead of rendering empty.
watch(
  () => props.node,
  () => {
    if (isDir.value && expanded.value && props.node.children === undefined) {
      void store.loadChildren(props.node)
    }
  },
)
</script>

<template>
  <div class="tree-node">
    <button
      class="tree-row"
      :class="{ 'is-file': !isDir, 'is-previewable': previewable, selected: store.preview?.path === props.node.path }"
      :style="{ paddingLeft: `${(props.depth ?? 0) * 14 + 8}px` }"
      :aria-expanded="isDir ? expanded : undefined"
      :aria-current="store.preview?.path === props.node.path ? 'true' : undefined"
      @click="onClick"
    >
      <ChevronRight v-if="isDir" :size="14" class="chevron" :class="{ open: expanded }" />
      <FileIcon
        v-if="isDir"
        :name="props.node.name"
        kind="dir"
        :open="expanded"
        :root="(props.depth ?? 0) === 0"
        :size="14"
        class="tree-icon"
      />
      <FileIcon v-else :name="props.node.name" :size="14" class="tree-icon" />
      <span class="tree-label">{{ props.node.name }}</span>
    </button>

    <template v-if="isDir && expanded">
      <div
        v-if="store.childLoading(props.node)"
        class="tree-row-loading"
        :style="{ paddingLeft: `${(props.depth ?? 0) * 14 + 22}px` }"
      >
        <WSkeleton variant="text" width="40%" />
      </div>
      <template v-else>
        <TreeNode
          v-for="child in props.node.children"
          :key="child.path"
          :node="child"
          :depth="(props.depth ?? 0) + 1"
        />
      </template>
    </template>
  </div>
</template>
