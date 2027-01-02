// Locale message modules. One file per domain namespace; index.ts merges
// them into the two message trees passed to vue-i18n. New domains: add a
// module under zh-CN/ and en/, then import + spread it below.
import activityEn from './en/activity'
import agentEn from './en/agent'
import errorsEn from './en/errors'
import btwEn from './en/btw'
import adminEn from './en/admin'
import demoEn from './en/demo'
import fsEn from './en/fs'
import loginEn from './en/login'
import statusEn from './en/status'
import apiEn from './en/api'
import chatEn from './en/chat'
import commonEn from './en/common'
import goalEn from './en/goal'
import memoryEn from './en/memory'
import memoryStoreEn from './en/memoryStore'
import nativeEn from './en/native'
import paletteEn from './en/palette'
import scheduledEn from './en/scheduled'
import sessionsEn from './en/sessions'
import settingsEn from './en/settings'
import sidebarEn from './en/sidebar'
import workspaceEn from './en/workspace'
import activityZh from './zh-CN/activity'
import agentZh from './zh-CN/agent'
import errorsZh from './zh-CN/errors'
import btwZh from './zh-CN/btw'
import adminZh from './zh-CN/admin'
import demoZh from './zh-CN/demo'
import fsZh from './zh-CN/fs'
import loginZh from './zh-CN/login'
import statusZh from './zh-CN/status'
import apiZh from './zh-CN/api'
import chatZh from './zh-CN/chat'
import commonZh from './zh-CN/common'
import goalZh from './zh-CN/goal'
import memoryZh from './zh-CN/memory'
import memoryStoreZh from './zh-CN/memoryStore'
import nativeZh from './zh-CN/native'
import paletteZh from './zh-CN/palette'
import scheduledZh from './zh-CN/scheduled'
import sessionsZh from './zh-CN/sessions'
import settingsZh from './zh-CN/settings'
import sidebarZh from './zh-CN/sidebar'
import workspaceZh from './zh-CN/workspace'

export const zhCN = {
  // `errors` is the ONE namespace allowed to spread at the root: apiErrorText
  // addresses its entries as flat `errors.<code>` keys, so the module must
  // not be nested under an `errors:` key. Every other namespace stays
  // nested below — do not copy this spread for new domains.
  btw: btwZh,
  activity: activityZh,
  common: commonZh,
  fs: fsZh,
  admin: adminZh,
  demo: demoZh,
  login: loginZh,
  status: statusZh,
  chat: chatZh,
  sidebar: sidebarZh,
  goal: goalZh,
  memory: memoryZh,
  settings: settingsZh,
  api: apiZh,
  agent: agentZh,
  sessions: sessionsZh,
  scheduled: scheduledZh,
  workspace: workspaceZh,
  memoryStore: memoryStoreZh,
  native: nativeZh,
  palette: paletteZh,
  ...errorsZh,
}

export const en = {
  // See the zhCN comment: `errors` is the only root-spread namespace.
  btw: btwEn,
  activity: activityEn,
  common: commonEn,
  fs: fsEn,
  admin: adminEn,
  demo: demoEn,
  login: loginEn,
  status: statusEn,
  chat: chatEn,
  sidebar: sidebarEn,
  goal: goalEn,
  memory: memoryEn,
  settings: settingsEn,
  api: apiEn,
  agent: agentEn,
  sessions: sessionsEn,
  scheduled: scheduledEn,
  workspace: workspaceEn,
  memoryStore: memoryStoreEn,
  native: nativeEn,
  palette: paletteEn,
  ...errorsEn,
}
