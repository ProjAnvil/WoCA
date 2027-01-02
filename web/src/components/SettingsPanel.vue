<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import WIconButton from './ui/WIconButton.vue'
import WPanelShell from './ui/WPanelShell.vue'
import {
  Activity, ShieldCheck,
  Box,
  Brain,
  CloudDownload,
  CloudUpload,
  Cpu,
  Database,
  FileCode2,
  Globe,
  Lock,
  LogOut,
  MessageSquareText,
  Network,
  Palette,
  Plug,
  Puzzle,
  Radio,
  Search,
  Server,
  Settings2,
  Unplug,
  X,
  Workflow,
} from 'lucide-vue-next'
import { useAuthStore } from '../stores/auth'
import { useSettingsStore } from '../stores/settings'
import { useServerSettingsStore } from '../stores/serverSettings'
import { useStatusStore } from '../stores/status'
import { useClaudeEnvStore, useManagedStore, usePluginsStore } from '../stores/sections'
import { logout as apiLogout, getEdgeBridges, type EdgeBridge } from '../api/client'
import { getNativeBridge } from '../native/bridge'
import AppearanceSection from './settings/AppearanceSection.vue'
import PreferencesSection from './settings/PreferencesSection.vue'
import ProviderSection from './settings/ProviderSection.vue'
import ClaudeEnvSection from './settings/ClaudeEnvSection.vue'
import PluginsSection from './settings/PluginsSection.vue'
import WebSearchSection from './settings/WebSearchSection.vue'
import StorageSection from './settings/StorageSection.vue'
import AdminSection from './settings/AdminSection.vue'
import CloudAccessSection from './settings/CloudAccessSection.vue'
import EdgeSwitchSection from './settings/EdgeSwitchSection.vue'
import NativeConnectSection from './settings/NativeConnectSection.vue'
import RemotesSection from './settings/RemotesSection.vue'
import ManagedSection from './settings/ManagedSection.vue'
import MessagePlaneSection from './settings/MessagePlaneSection.vue'
import CodeIndexSection from './settings/CodeIndexSection.vue'
import WorkflowSettingsSection from './settings/WorkflowSettingsSection.vue'
import SandboxSection from './settings/SandboxSection.vue'
import OutputStyleSection from './settings/OutputStyleSection.vue'
import MemorySection from './settings/MemorySection.vue'
import ModelSection from './settings/ModelSection.vue'
import StatsSection from './settings/StatsSection.vue'

const { t } = useI18n()
const settings = useSettingsStore()
const server = useServerSettingsStore()
const auth = useAuthStore()

// Capability probes (the assembly seams). Every section gate below reads one
// of these; the panel does no runtime shape sniffing of its own.

// Admin gating for the cloud-access/admin sections: the core's role label
// is "tenant-admin" ('admin' kept for older bridges).
const isAdmin = computed(() => auth.me?.role === 'admin' || auth.me?.role === 'tenant-admin')

// Edition / auth-posture probes from the status refresh.
const statusStore = useStatusStore()
const statusInfo = computed(() => statusStore.status)
const statusAuth = computed<'' | 'local' | 'apikey'>(() => (statusStore.status?.auth as '' | 'local' | 'apikey') ?? '')
const isBridge = computed(() => statusInfo.value?.edition === 'bridge')

// Edge inventory probe: non-null only when this origin is an edge access
// point (the bridge-switch section's gate).
const edgeBridges = ref<EdgeBridge[] | null>(null)
onMounted(async () => {
  await statusStore.refresh()
  edgeBridges.value = await getEdgeBridges()
})

// The access-point section's refresh re-probes the edge inventory in place.
async function refreshEdgeBridges() {
  edgeBridges.value = await getEdgeBridges()
}

// The bridge edition's model-provider domain is cloud-governed (the catalog
// pull + verify is the selection surface; keys never live user-side), and
// on apikey bridges only admins hold settings:write — so members would face
// editable fields that can only fail on save. Gray the section instead.
const providerLocked = computed(
  () =>
    statusInfo.value?.edition === 'bridge' &&
    (statusInfo.value.managed || Boolean(statusInfo.value?.cloud?.enrolled)) &&
    statusAuth.value !== 'local',
)

// The selected section id: set by nav clicks, by the managed banner's link,
// and by the provider section's navigate event.
const active = ref<string>('appearance')

// Declarative section registry: one entry per section, in display order.
// The sidebar nav and the right pane both derive from this single list, so
// an entry can be added or moved without silently shifting another (the
// old baseSections index splices could).
interface SettingsSectionEntry {
  id: string
  label: string
  icon: Component
  component: Component
  // Nav-row gate: which entries appear in the sidebar. Reads the
  // capability probes above (edition / msg_plane_available /
  // edgeBridges / isAdmin).
  visible: () => boolean
  // Right-pane gate, "render whenever selected" when omitted. Only the
  // message plane's body carries an extra condition today.
  renderable?: () => boolean
  // Props and event handlers bound onto the section component.
  props?: () => Record<string, unknown>
}

const sectionsRegistry: SettingsSectionEntry[] = [
  {
    id: 'appearance',
    label: 'settings.nav.appearance',
    icon: Palette,
    component: AppearanceSection,
    visible: () => true,
  },
  {
    id: 'preferences',
    label: 'settings.nav.preferences',
    icon: Settings2,
    component: PreferencesSection,
    visible: () => true,
  },
  {
    id: 'outputstyle',
    label: 'settings.nav.outputstyle',
    icon: MessageSquareText,
    component: OutputStyleSection,
    visible: () => true,
  },
  {
    id: 'provider',
    label: 'settings.nav.provider',
    icon: Server,
    component: ProviderSection,
    visible: () => true,
    props: () => ({
      locked: providerLocked.value,
      // The managed-fields call-to-action jumps to another section.
      onNavigate: (section: string) => {
        active.value = section
      },
    }),
  },
  {
    id: 'claudeenv',
    label: 'settings.nav.claudeenv',
    icon: Plug,
    component: ClaudeEnvSection,
    visible: () => true,
    props: () => ({ bridge: isBridge.value }),
  },
  // The Org config page (config-plane delivery, read-only): bridge only —
  // personal and plain-server editions have no config-plane channel.
  {
    id: 'managed',
    label: 'settings.nav.managed',
    icon: CloudDownload,
    component: ManagedSection,
    visible: () => isBridge.value,
    props: () => ({ status: statusInfo.value }),
  },
  {
    id: 'plugins',
    label: 'settings.nav.plugins',
    icon: Puzzle,
    component: PluginsSection,
    visible: () => true,
    props: () => ({ bridge: isBridge.value }),
  },
  {
    id: 'websearch',
    label: 'settings.nav.websearch',
    icon: Search,
    component: WebSearchSection,
    visible: () => true,
  },
  {
    id: 'storage',
    label: 'settings.nav.storage',
    icon: Database,
    component: StorageSection,
    visible: () => true,
    props: () => ({ bridge: isBridge.value }),
  },
  // The message plane is an enterprise feature: the nav entry appears only
  // when the server reports a dispatching deployment.
  {
    id: 'msgplane',
    label: 'settings.nav.msgplane',
    icon: Radio,
    component: MessagePlaneSection,
    visible: () => Boolean(server.server?.msg_plane_available),
    // The pane body is gated harder than the nav row: message plane is not
    // a private-cloud concept (product design §2 rule 2) — the section
    // disappears on managed bridges while the nav entry follows the
    // server probe alone.
    renderable: () =>
      Boolean(server.server?.msg_plane_available) && !server.managedFields.length,
  },
  {
    id: 'memory',
    label: 'settings.nav.memory',
    icon: Brain,
    component: MemorySection,
    visible: () => true,
  },
  {
    id: 'codeindex',
    label: 'settings.nav.codeindex',
    icon: FileCode2,
    component: CodeIndexSection,
    visible: () => true,
  },
  {
    id: 'workflow',
    label: 'settings.nav.workflow',
    icon: Workflow,
    component: WorkflowSettingsSection,
    visible: () => true,
  },
  {
    id: 'sandbox',
    label: 'settings.nav.sandbox',
    icon: Box,
    component: SandboxSection,
    visible: () => true,
  },
  {
    id: 'model',
    label: 'settings.nav.model',
    icon: Cpu,
    component: ModelSection,
    visible: () => true,
  },
  {
    id: 'stats',
    label: 'settings.nav.stats',
    icon: Activity,
    component: StatsSection,
    visible: () => true,
  },
  // The bridge switcher (access point) appears only behind an edge access
  // point — the probe answers null on direct-bridge and personal origins,
  // so nothing else changes shape.
  {
    id: 'edge',
    label: 'settings.nav.edge',
    icon: Network,
    component: EdgeSwitchSection,
    visible: () => Boolean(edgeBridges.value?.length),
    props: () => ({
      bridges: edgeBridges.value ?? [],
      current: statusInfo.value?.cloud?.bridge_id,
      onRefresh: refreshEdgeBridges,
    }),
  },
  // Remote profiles (access-point switching, bridge posture): direct-bridge
  // origins keep their own saved remote list in the bridge's settings
  // database.
  {
    id: 'remotes',
    label: 'settings.nav.remotes',
    icon: Globe,
    component: RemotesSection,
    visible: () => isBridge.value && !edgeBridges.value?.length,
  },
  // The native-only connection switcher: web editions switch bridges via
  // the access-point section above; the app switches profiles via its own
  // connect view, and this entry is the way back to it.
  {
    id: 'nativeconnect',
    label: 'settings.nav.nativeConnect',
    icon: Plug,
    component: NativeConnectSection,
    visible: () => Boolean(getNativeBridge()),
  },
  // The bridge cloud-access page (edge URL / enrollment, §6.5) and the
  // read-only admin page (sessions/audit — v1.7: no key management on the
  // bridge) — admin keys only. The core issues roles as
  // tenant-admin/member/viewer; 'admin' is kept for older bridges. The
  // cloud-access section follows the auth posture (§6.6): admin keys on
  // apikey bridges, and every local-trust bridge — the embedded default is
  // configured from the wails app by its owner.
  {
    id: 'cloudaccess',
    label: 'settings.nav.cloudaccess',
    icon: CloudUpload,
    component: CloudAccessSection,
    visible: () => isAdmin.value || statusAuth.value === 'local',
  },
  {
    id: 'admin',
    label: 'settings.nav.admin',
    icon: ShieldCheck,
    component: AdminSection,
    visible: () => isAdmin.value,
  },
]

// Sidebar navigation: the registry order with gated entries filtered out.
const sections = computed(() => sectionsRegistry.filter((s) => s.visible()))

// Right pane: the selected registry entry drives the dynamic host. The
// lookup runs over the full registry (not the filtered nav list) — the pane
// keeps rendering a selected section even while its probe turns against
// it, matching the previous per-section v-if chain.
const activeSection = computed(() => sectionsRegistry.find((s) => s.id === active.value) ?? null)
const activeSectionRenderable = computed(() => activeSection.value?.renderable?.() ?? true)
const activeSectionProps = computed(() => activeSection.value?.props?.() ?? {})

// The native app switches sessions through its own binding: the web
// logout route only revokes the server session, and the reload's
// Bootstrap would re-open along the vault's stored copy — never reaching
// the connect page. The native Logout drops that copy (profiles survive)
// and the reload lands on the connect page with the saved-connection
// list. The capability probe is the edition seam — same pattern as the
// nav gating above.
const native = getNativeBridge()

// Logout rides the same-origin auth route: the bridge revokes at the core,
// the edge intercepts its own — the reload lands on the login gate either
// way. Only deployments with sessions (apikey posture) show it.
const canLogout = computed(() => Boolean(auth.me) || statusAuth.value === 'apikey')
const loggingOut = ref(false)
async function doLogout() {
  if (loggingOut.value) return
  loggingOut.value = true
  if (native) {
    try {
      await native.Logout()
    } catch {
      // Local cleanup already ran; the reload decides the gate.
    }
    window.location.reload()
    return
  }
  try {
    await apiLogout()
  } catch {
    // A dead channel still logged out locally; the reload decides the gate.
  }
  auth.me = null
  window.location.reload()
}

// The identity card's role badge: localized labels for the known roles,
// the raw value for anything a newer backend might introduce.
const roleLabel = computed(() => {
  const role = auth.me?.role
  if (!role) return ''
  if (role === 'admin' || role === 'tenant-admin') return t('settings.roles.admin')
  if (role === 'member') return t('settings.roles.member')
  if (role === 'viewer') return t('settings.roles.viewer')
  return role
})

// Suggested model names — the inputs are free-form; these are datalist hints.
const modelSuggestions = [
  'claude-sonnet-4-5',
  'claude-haiku-4-5',
  'claude-opus-4-5',
  'gpt-5.1',
  'gpt-4o',
  'gpt-4o-mini',
  'glm-4.6',
  'glm-5',
  'deepseek-chat',
]

// Closing the panel resets the section stores: their fetched state is
// only meant to survive section switches while the panel stays open.
onBeforeUnmount(() => {
  useClaudeEnvStore().reset()
  usePluginsStore().reset()
  useManagedStore().reset()
})
</script>

<template>
  <WPanelShell class="overlay" @click.self="settings.closePanel()">
    <div class="card settings-card">
      <div class="card-head">
        <span class="card-title">{{ t('settings.title') }}</span>
        <WIconButton :label="t('common.close')" size="sm" @click="settings.closePanel()">
          <X :size="16" aria-hidden="true" />
        </WIconButton>
      </div>

      <div class="card-body settings-layout">
        <!-- Left sidebar: section navigation -->
        <nav class="settings-nav">
          <button
            v-for="s in sections"
            :key="s.id"
            class="settings-nav-item"
            :class="{ active: active === s.id }"
            :aria-current="active === s.id ? 'true' : undefined"
            @click="active = s.id"
          >
            <component :is="s.icon" :size="14" />
            <span>{{ t(s.label) }}</span>
          </button>

          <!-- Bottom-left identity + logout (bridge/public-web sessions):
               the embedded personal edition has no session to end. The
               native app shows the same action as the connect section —
               disconnecting back to the connect page. -->
          <div v-if="canLogout" class="settings-nav-footer">
            <div class="nav-identity">
              <span class="nav-identity-name">{{ auth.me?.remark || auth.me?.user_id }}</span>
              <span v-if="roleLabel" class="nav-identity-role">{{ roleLabel }}</span>
            </div>
            <button
              class="settings-nav-item nav-logout"
              :disabled="loggingOut"
              @click="doLogout()"
            >
              <Unplug v-if="native" :size="14" />
              <LogOut v-else :size="14" />
              <span>{{ native ? t('settings.nativeConnect.button') : t('settings.logout') }}</span>
            </button>
          </div>
        </nav>

        <!-- Right pane: the selected section's fields -->
        <div class="settings-content">
          <div v-if="server.managedFields.length" class="managed-banner" role="note">
            <Lock :size="13" class="managed-banner-lock" />
            <span class="managed-banner-text">{{ t('settings.managedBanner') }}</span>
            <button
              v-if="isBridge"
              type="button"
              class="managed-banner-link"
              @click="active = 'managed'"
            >
              {{ t('settings.managedBannerLink') }}
            </button>
          </div>
          <!-- Section cross-fade: one keyed host so switching nav entries
               dissolves between sections instead of hard-cutting. The
               selected registry entry's component fills the host. -->
          <Transition name="fade" mode="out-in">
            <div :key="active" class="settings-section-host">
              <component
                :is="activeSection?.component"
                v-if="activeSection && activeSectionRenderable"
                v-bind="activeSectionProps"
              />
            </div>
          </Transition>

          <!-- Shared datalist for the free-form model inputs -->
          <datalist id="woca-model-suggestions">
            <option v-for="m in modelSuggestions" :key="m" :value="m" />
          </datalist>
        </div>
      </div>

      <!-- No global save bar (F2 variant A): every editable section saves
           itself from its own header; save results announce through the
           app toast stack. -->
    </div>
  </WPanelShell>
</template>

<style scoped>
.settings-card {
  width: min(880px, 94vw);
  /* Content-sized, viewport-capped (w320 audit): a short section no longer
     pads the card to a fixed 640px, and long sections scroll inside. */
  height: fit-content;
  max-height: 86vh;
  max-width: 100%;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

/* Two-pane settings layout: left section nav, right scrollable fields. */
.settings-layout {
  display: flex;
  gap: 0;
  padding: 0;
  min-height: 0;
  flex: 1;
  overflow: hidden;
}

.settings-nav {
  flex: 0 0 168px;
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 14px 10px;
  border-right: 1px solid var(--border);
}

/* Identity + logout pinned to the sidebar's bottom-left. */
.settings-nav-footer {
  margin-top: auto;
  padding-top: 10px;
  border-top: 1px solid var(--border);
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.nav-identity {
  display: flex;
  align-items: baseline;
  gap: 6px;
  padding: 4px 10px 6px;
  overflow: hidden;
}
.nav-identity-name {
  font-size: 12px;
  color: var(--text-2);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.nav-identity-role {
  flex: 0 0 auto;
  font-size: var(--text-2xs);
  padding: 0 6px;
  border-radius: var(--radius-full);
  border: 1px solid var(--border);
  color: var(--faint);
}
.nav-logout {
  color: var(--text-2);
}
.nav-logout:hover {
  color: var(--text);
}
.nav-logout:disabled {
  opacity: 0.6;
  cursor: default;
}

.settings-nav-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border: none;
  border-radius: var(--radius);
  background: transparent;
  color: var(--text-2);
  font-size: 13px;
  text-align: left;
  cursor: pointer;
  transition: background 0.12s ease, color 0.12s ease;
}
.settings-nav-item:hover {
  background: var(--surface-2);
  color: var(--text);
}
.settings-nav-item.active {
  background: var(--surface-2);
  color: var(--text);
  font-weight: 600;
  box-shadow: inset 2px 0 0 var(--focus);
}

.settings-content {
  flex: 1;
  min-width: 0;
  overflow-y: auto;
  padding: 6px 24px 16px;
}

/* Switch rows inside the sections: the shared pill (panels.css) is 36×20 —
   under the 24px minimum hit target (w320 audit). The visual pill stays
   untouched; an invisible ::before grows the button's hit surface to
   44×24. Scoped to the settings content so the rule cannot leak. */
.settings-content :deep(.switch)::before {
  content: '';
  position: absolute;
  inset: -2px -4px;
}

/* Managed-domains banner: lock + who manages it + where to look. */
.managed-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 10px 0 6px;
  padding: 8px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius);
  background: var(--surface-2);
  font-size: 12px;
  color: var(--text-2);
}
.managed-banner-lock {
  flex: none;
  color: var(--faint);
}
.managed-banner-text {
  flex: 1;
  min-width: 0;
}
.managed-banner-link {
  flex: none;
  border: none;
  background: none;
  padding: 0;
  color: var(--link);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}
.managed-banner-link:hover {
  text-decoration: underline;
}

/* Narrow viewports (w320/w375 audit): the 168px sidebar column starves the
   content pane (~83px at w320). The nav becomes a horizontally scrolling
   chip row above the content; the selected chip keeps the token accent
   (black on white / inverted in dark) — no new colors. */
@media (max-width: 768px) {
  .settings-layout {
    flex-direction: column;
  }
  .settings-nav {
    flex: 0 0 auto;
    flex-direction: row;
    align-items: center;
    gap: 6px;
    padding: 10px 12px 8px;
    border-right: none;
    border-bottom: 1px solid var(--border);
    overflow-x: auto;
  }
  .settings-nav-item {
    flex: 0 0 auto;
    display: inline-flex;
    padding: 5px 12px;
    border: 1px solid var(--border);
    border-radius: var(--radius-full);
    font-size: 12px;
    white-space: nowrap;
  }
  .settings-nav-item.active {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--on-accent);
    box-shadow: none;
  }
  .settings-nav-footer {
    /* The identity/logout block rides along at the row's end. */
    flex: 0 0 auto;
    flex-direction: row;
    align-items: center;
    gap: 6px;
    margin-top: 0;
    margin-left: auto;
    padding-top: 0;
    padding-left: 10px;
    border-top: none;
  }
  .nav-identity {
    flex: 0 1 auto;
    min-width: 0;
    padding: 0 4px;
  }
  .settings-content {
    padding: 6px 14px 16px;
  }
}
</style>
