<script setup lang="ts">
// The plan (ExitPlanMode) card body: the reason line (carrying the card's
// aria-labelledby anchor) above the scrollable, pre-wrapped plan text.
defineProps<{
  requestId: string
  reason: string
  planText: string
}>()
</script>

<template>
  <p class="intr-reason" :id="`hitl-tool-${requestId}`">{{ reason }}</p>
  <pre class="hitl-plan">{{ planText }}</pre>
</template>

<style scoped>
.hitl-plan {
  margin: 0;
  max-height: 40vh;
  overflow: auto;
  white-space: pre-wrap;
  font-family: var(--font-mono);
  font-size: var(--text-xs);
}
</style>
