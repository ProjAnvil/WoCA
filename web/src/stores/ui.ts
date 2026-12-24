import { defineStore } from 'pinia'
import { ref } from 'vue'

// Tiny shell-chrome slice: state shared across components that has no domain
// of its own. Currently only the ≤640px session-sidebar drawer — the
// hamburger lives in ChatPanel's header, the drawer + backdrop in Sidebar.
// Desktop shells ignore it: the drawer styles are media-query scoped.
export const useUiStore = defineStore('ui', () => {
  /** Whether the left session sidebar drawer is open (≤640px shell). */
  const sidebarOpen = ref(false)

  // Pinned sessions (starred, float to the top of their workspace group).
  // A local preference by design — not server state — so it survives
  // reloads via localStorage but stays per-device.
  const PIN_KEY = 'woca.pinnedSessions'
  function loadPinned(): string[] {
    try {
      const raw = localStorage.getItem(PIN_KEY)
      const parsed = raw ? (JSON.parse(raw) as unknown) : []
      return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : []
    } catch {
      return []
    }
  }
  const pinned = ref<string[]>(loadPinned())
  function persistPinned() {
    try {
      localStorage.setItem(PIN_KEY, JSON.stringify(pinned.value))
    } catch {
      // Private-mode quota errors: pinning degrades to session-only.
    }
  }
  function isPinned(id: string): boolean {
    return pinned.value.includes(id)
  }
  function togglePin(id: string) {
    const i = pinned.value.indexOf(id)
    if (i >= 0) pinned.value.splice(i, 1)
    else pinned.value.unshift(id)
    persistPinned()
  }

  function openSidebar() {
    sidebarOpen.value = true
  }

  function closeSidebar() {
    sidebarOpen.value = false
  }

  function toggleSidebar() {
    sidebarOpen.value = !sidebarOpen.value
  }

  return { sidebarOpen, openSidebar, closeSidebar, toggleSidebar, pinned, isPinned, togglePin }
})
