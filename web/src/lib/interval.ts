import { onBeforeUnmount, ref } from 'vue'

/**
 * usePolling runs fn immediately and then on a fixed interval, clearing the
 * timer on component unmount — the shared replacement for the hand-rolled
 * `let timer: ReturnType<typeof setInterval> | null` + onBeforeUnmount
 * bookkeeping that had drifted across three components.
 *
 * The callback may be swapped between ticks (callers pass a fresh closure);
 * only the currently armed interval is ever cleared. `stop()` cancels
 * early and is idempotent.
 */
export function usePolling(fn: () => void | Promise<void>, ms: number) {
  let timer: ReturnType<typeof setInterval> | null = null
  const tick = () => {
    void fn()
  }
  function stop() {
    if (timer != null) {
      clearInterval(timer)
      timer = null
    }
  }
  function start() {
    if (timer != null) return
    tick()
    timer = setInterval(tick, ms)
  }
  onBeforeUnmount(stop)
  return { start, stop }
}

/**
 * useElapsedClock is usePolling's pure-clock sibling: the shared one-second
 * `now.value = Date.now()` ticker behind every "running for Ns" label. The
 * tick is a clock read, not a fetch — callers derive elapsed text from the
 * `now` ref — so start()'s immediate first tick is an idempotent refresh:
 * a restarted clock never renders a stale setup-time timestamp. Same
 * start/stop contract and unmount cleanup as usePolling.
 */
export function useElapsedClock(ms = 1000) {
  const now = ref(Date.now())
  const { start, stop } = usePolling(() => {
    now.value = Date.now()
  }, ms)
  return { now, start, stop }
}
