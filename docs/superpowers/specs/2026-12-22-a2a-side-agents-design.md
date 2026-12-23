# A2A Side Agents(工作区级副代理互操作)— Design Spec

日期:2026-12-22 · 状态:implemented(Batch A–D 落地后,2026-12-23 经用户裁定完成分层重构,见「§7 终局分层修订」——本节以下原始设计文本保留审计轨迹) · 基线:main @ 7598742a
来源:用户发起。原始痛点=跨项目 agent 协作现在绕 GitHub issue 通道;要求 woca 实现 A2A(Google 提出、AAIF 托管,v1.0 稳定 2026-03),让每个 workspace 携带一个可被发现、可被委派任务的 side agent;被委派任务的 session 必须出现在归属 workspace 的抽屉并带 A2A 标识;个人版与 EE 版同语义双装配。2026-12-15 已有一轮 A2A 调研与设计(旧稿结论=engine Options 两扁平槽+BuildAgent ConnectA2A);本 spec 按用户 2026-12-22 定调**修订**:engine 只提供语义与 a2a-go 包引入,具体实现在宿主(app)层。

## 0. 总览与非目标

**做什么**:

1. `engine/a2a` 新包:task↔Session 语义翻译层 + a2a-go SDK 封装(SDK 类型不漏出 engine 公共面)+ gRPC 零链接防线。
2. 宿主装配面(个人版):`internal/a2a` 侧——workspace side-agent registry(wocadb 持久)、inproc executor、`a2aSlot` 装配(照 scheduledSlot 先例)、delegate/list_agents/get_agent_card 工具注入。
3. A2A 触发的 session 落盘与可见性:sessionMeta.origin 字段、标题预置、`session_created` SSE 事件、抽屉徽标、i18n。
4. 出面(个人版免费件):loopback A2A JSON-RPC server,本机第三方 A2A client(ANet node/Codex/ZCode 等)可直接调用本机 side agent。
5. EE 装配(Batch E):registry 落 PG+RLS、presence 走 bridge 心跳、executor 换 wire-over-tunnel、bridge `/a2a` 转发路由、permissions.Rules 治理跨机委派。

**非目标**:

- gRPC/REST 绑定——v1 只 JSON-RPC+SSE(实测 grpc 链接代价 +8.9 MB,见 §4;SDK 侧 a2agrpc/a2apb 为独立包,不 import 即零链接)。
- A2A push notification(webhook)——NAT 后不成立,EE 拓扑回落隧道事件推送;协议方法 `tasks/pushNotificationConfig/*` 不实现。
- ListTasks/任务轮询/`tasks/resubscribe`——v1 裁剪;委派是 blocking+stream 两态。
- ANP 的 DID/KERI 身份、x402 支付——企业/个人单租户场景过度设计,身份走既有 authcore/本地进程边界。
- remote side agent 进 Agent Teams 编队(team.go 语义是同图 teammate,跨 A2A 对端是异图对等体)——二期。
- side agent 的 UI 配置面/管理页——Batch C 只做标识与可见性,配置走装配默认值。
- agent↔agent 自动协商编排(orchestrator)——registry 是目录不是总机,委派决策在调用方 agent 自身。

## 1. 现状核证(file:line @ 基线)

### engine 侧

- `Options` 结构 `engine/options.go:29-116`;既有外部服务槽先例 `MCPServerSpecs []agentbuild.MCPServerSpec`(options.go:101,结构化 MCP 列表)与 legacy `MCPServers []string`(options.go:58)。
- `MCPServerSpec` 定义 `engine/agentbuild/mcpspec.go:37-57`(Name/Transport/Command/URL/Headers/Optional/ConnectTimeout);结构化连接 `ConnectMCPStructured`(mcpspec.go:87,每 spec 一 goroutine 并行 dial)在 `BuildAgent` 内 `agentbuild/build.go:235` 调用,产 extraTools(:437)。
- 工具前缀先例 `engine/mcp/tool.go:28-29`:`mcp__%s__%s`(server,tool)。
- Session 面:`Engine.Session`/`NewSession`(engine.go:113/192);`ThreadID` rehydration engine.go:122-124(`e.opts.ThreadID != "" → s.sessionID = e.opts.ThreadID`);runner 每轮钉 `WithThreadID(s.sessionID)`(engine.go:414,runner/runner.go:90)。**engine.Session 无 metadata/attributes map 字段**(Session 结构 engine.go:158-186)。
- interrupt/取消:`WithDeferredInterrupts`(options.go:245)、`EventInterrupt`(event.go:31)、`Resume`(engine.go:636)、`ResumeFromCheckpoint`(rehydrate.go:86)、`PendingInterrupts`(rehydrate.go:40)、`CancelTurn`(engine.go:281);中断类型族 `engine/interrupt.go:15-88`(AskUserInterrupt/ApprovalsInterrupt 等,`CardAnswer` :81)。
- `EventSink.Emit(typ, data)`(eventsink.go:20-22);保留事件类型表 eventsink.go:57-60。
- `machinetag` 包 `engine/machinetag/machinetag.go`:producer tags(:27-40,ScheduledTask/QueuedUserInput/StopHook/TaskFork/RelevantMemory)+ `Prefixes` 排除族(:47-53)。
- HostTool 注入面:`ToolDecl{…layer, host bool}`(spec.go:35-48)、`HostTool(t, cat)`(spec.go:84-86)、编译进 `agentbuild.ToolPlan`(agentbuild/toolplan.go:18-42)。
- engine/go.mod:`module github.com/projanvil/woca/engine`,`go 1.26.4`;**go.sum 零 grpc/protobuf/genproto 条目**(grep 证实)。

### 宿主侧(woca 主 module)

- 装配缝:`internal/assembly/build.go:23-40`(Options 组合)+ `assembly.BuildAgent`(build.go:59-79)。
- **slot 注入先例**:`internal/servefront/serve.go:548-549`——`scheduledSlot := &scheduled.Slot{}; opts.ExtraTools = append(opts.ExtraTools, scheduled.TaskTools(scheduledSlot)...)`,随后 assembly.BuildAgent(serve.go:550)。A2A 完全同构。
- wake/trigger 链路(委派任务复用此路):`fireScheduled` → `s.agent.QueueNotificationFor(t.SessionID, "scheduled-task", …)`(internal/server/scheduled.go:53-67)→ wake driver 起 run `runOptions{auto: true, trigger: items[0].Tag}`(wake.go:128)→ `run_started` SSE 事件携带 auto/trigger 注解(internal/server/runs.go:656-662)。
- session 落盘:`handleCreateSession`(internal/server/sessions.go:36-87)——mint `newSessionID()`、空转写 `save(ctx, id, nil, ws)`、`recordMeta(sessionMeta{…})`(:73-78);注释 :63-72 明示 index 是 scheduled tasks 与 sidebar 的存在预言。
- `sessionMeta`(internal/server/session.go:214-228):ID/Workspace/WorkspaceName/WorkspaceID(EE)/UpdatedAt/`Title omitempty`/MessageCount omitempty——**无 origin/labels 字段**;列表 JSON `sessionSummary`(session.go:399-410,含 run_status/run_id)。
- 标题:`sessionTitle(msgs)`(session.go:596-603)= 第一条 RoleHuman 非空内容截 40 rune;`titleAfterSave`(:608-613)已有 Title 时不覆盖。**无系统前缀惯例**。
- 通知 tag 包装:`engine/agent/queue/queue.go:57-63` `<tag>\n…\n</tag>`(tags:scheduled-task/background-task-completed/queued-user-input);web 侧 `NOTICE_TAGS`(web/src/lib/transcript.ts:19)识别为通知卡。
- SSE 事件词汇:`internal/server/ssevents.go:10-29`——**无 session_created**;抽屉列表 boot 拉一次(web/src/stores/sessions.ts:244-272 init),SSE 只处理 session_state/wake_capped/activity_changed(stream.ts:118-149)。
- 前端抽屉:`web/src/components/Sidebar.vue:303` 挂 `SessionList`;**`web/src/components/SessionList.vue:142-180`** 行渲染(session-row,:146 active/awaiting;icon :155-167 仅状态条件;title :168;time :169);`workspaceGroups` 分组(stores/sessions.ts:179-195)。**行上无徽标先例**;徽标先例:`web/src/components/activity/OriginBadge.vue`(brand-soft pill)、ChatPanel.vue:190-195 "Auto" pill(`store.runAuto[activeId]` → `t('chat.autoRun')`)。
- 客户端类型:`web/src/types.ts:3-13`(Session)、:238-249(SessionSummary)——均无 origin。
- i18n:`web/src/i18n/locales/{en,zh-CN}/sidebar.ts`(sessions.* 命名空间;`sessions.newSession` :9);徽标文案先例 `chat.autoRun`(en/chat.ts:59 'Auto' / zh-CN/chat.ts:59 '自动');新增域按 index.ts 惯例加模块。
- Agent Teams(参考非复用):`engine/agent/team.go:18-19`(teammate=同图持久命名 session),`maxActiveTeammates=8`(:40),经 `/agents` slash 命令面(internal/slashcmds/slashcmds.go:41)。
- 活动面板(委派条目归属):`web/src/components/activity/ActivityPanel.vue:27-32` 四 tab(todo/background/subagents/scheduled)+ Snapshot API `GET /api/sessions/{id}/activity`(server.go:506)。

### 依赖实测(2026-12-22,a2a-go v2.9.0,最小 binary `-ldflags="-s -w"`)

| 变体 | 大小 | grpc 链接 |
| --- | --- | --- |
| 仅 `a2a`(协议类型) | 2.1 MB | 无 |
| `a2asrv`+`a2aclient`(JSON-RPC 全量) | 3.7 MB | **零字节** |
| + `a2agrpc/v1` | 12.6 MB | grpc v1.83.2 |
| 对照:engine 现状最小 import binary | 19.2 MB | — |

`a2agrpc`/`a2apb` 为独立包(grep 证实 grpc/protobuf 仅被其 import);JSON-RPC 路径 go.sum 仅 974 字节、零 grpc 传递依赖。SDK go.mod 硬 require grpc——require 条目会进我们的 go.mod/go.sum,**但不链接**。

## 2. 架构分层裁定(用户 2026-12-22 定调)

| 层 | 职责 | 载体 |
| --- | --- | --- |
| **engine** | 语义 + a2a-go 包引入:task↔Session 状态翻译、contextId↔ThreadID 映射、interrupt/resume/cancel 翻译表、自有协议词汇类型(A2ARemoteSpec/TaskState 等)、SDK client/server 构造器的薄封装;**SDK 类型零漏出** | `engine/a2a` 新包 |
| **宿主(个人版)** | 实现:side-agent registry(wocadb)、inproc executor、a2aSlot 装配、delegate 工具族、loopback A2A server、session 落盘(origin 写入者) | `internal/a2a` + `internal/servefront` 装配 |
| **宿主(EE)** | 同一 engine 语义,装配换:registry 落 PG+RLS、presence 走 bridge 心跳、executor=wire-over-tunnel、bridge `/a2a` 转发路由、permissions.Rules 治理 | `ee/` + bridge 面 |
| **前端** | 抽屉 A2A 徽标、活动面板委派条目、i18n——两 edition 同组件,读数据字段渲染,零 edition 分支 | `web/src` |

与 2026-12-15 旧稿的差异:旧稿「Options 两扁平槽 + BuildAgent 内 ConnectA2A」改为**宿主 slot 注入**(scheduledSlot 同构,serve.go:548 先例)。理由:①用户定调实现归宿主;②agent 级携带语义不被削弱——宿主装配即声明,Options 槽是 engine 内部化的连接动作,违背本次分层;③Sentia/Corpit/kbcli 等其他 engine 嵌入方按需自行装配,engine 不替它们做连接决策。

**两 edition 一份语义**:分叉收敛在装配缝(既有原则),运行时零形态嗅探;前端零分支。

## 3. 设计

### D1 `engine/a2a` 语义包

新包 `engine/a2a`(module 内,零新 go.mod 依赖面:仅引 a2a-go/v2 的 `a2a`/`a2asrv`/`a2aclient` 三包)。四个文件面:

1. **词汇类型**(自有,镜像 MCPServerSpec 风格):
   - `A2ARemoteSpec{Name, CardURL, Optional, ConnectTimeout, Auth}`——描述一个远端 A2A agent(入面解析目标)。
   - `TaskState`(submitted/working/input-required/completed/failed/canceled/rejected)——**常量自有**,与 SDK 枚举的转换函数包内私有。
   - `Task{ID, ContextID, State, StatusMessage string, Artifacts []Artifact, Caller string}`——进程内委派返回值(inproc 与 wire 同型)。
   - `AgentCard{Name, Description, Skills []Skill, URL, Streaming bool}`——目录/发现面共享词汇。
2. **翻译层**(纯函数,task↔Session 语义映射的唯一事实源):
   - `ContextIDToThreadID(contextID) = "a2a-" + contextID`(contextId 钉 session,与 engine.go:122-124 rehydration 同路;前缀隔离用户手输 ThreadID 空间)。
   - 状态翻译表:A2A `input-required` ↔ engine 挂起(`PendingInterrupts` 非空)、`canceled` ↔ `CancelTurn`、`working` ↔ run 执行中、`completed/failed` ↔ run 终态。方向双向,各一函数。
   - `InterruptToInputRequired(Interrupt) → (Task, 待答 CardAnswer 面)`:AskUserInterrupt/ApprovalsInterrupt → A2A `input-required` + 状态消息摘要;反向 `AnswerFromA2A(payload) → []CardAnswer`。
3. **SDK 封装**(薄构造器,SDK 类型不出包):
   - `NewJSONRPCServer(card AgentCard, exec Executor, log zerolog.Logger) (http.Handler, error)`——包 a2asrv 的 handler 构造+AgentCard 解析。
   - `Dial(ctx, spec A2ARemoteSpec) (*RemoteAgent, error)`——拉卡、校验 protocolVersion、建 client;`RemoteAgent.Send(ctx, msg)(Task, error)`(blocking)+ `Stream(ctx, msg)(<-chan TaskEvent, error)`(SSE)。
   - `Executor` 接口(**核心缝**):`Handle(ctx, req TaskRequest) (TaskStream, error)`——inproc(宿主)与 wire(server 侧)共同实现;engine/a2a 只定义接口+状态机包装,不实现业务。
4. **依赖防线**(见 §4):包内测试断言 import 集。

engine 公共面新增词汇仅 §3.D1-1 的自有类型 + `Executor` 接口 + 两个构造器;`Options` 零改动(分层裁定)。

### D2 宿主装配(个人版):registry + inproc executor + a2aSlot

新目录 `internal/a2a/`:

1. **Registry**(`registry.go`):key=workspace 路径,value=`Registration{Workspace, WorkspaceName, AgentName, Skills []Skill, State(idle/busy), LastSeen}`。持久化落 wocadb 新表 `a2a_agents`(schema 走既有 wocadb 迁移惯例);内存索引 + 启动加载。注册时机:serve 启动时对已知 workspace 批量注册 + workspace 出现/移除时增量(装配层钩子)。能力声明(Skills)从 workspace profile 派生:CLAUDE.md 摘要 + 显式声明字段(v1 显式,不自动枚举工具——opaque 原则)。
2. **InprocExecutor**(`inproc.go`):实现 `engine/a2a.Executor`。`Handle` 流程:
   a. 按 `req.ContextID` 解析/创建目标 workspace 的 side session(见 D4;`ContextIDToThreadID` 钉 ThreadID)。
   b. 组装委派通知消息(`<a2a-task caller="…">…</a2a-task>` 包装,machinetag 词汇新增,见 D4)。
   c. 经 wake 链路入队:`QueueNotificationFor(sessionID, "a2a-task", …)`——**复用 scheduled 唤醒全套**(queue 合并、lease 单 worker、persist-then-ACK),run 以 `runOptions{auto: true, trigger: "a2a:" + caller}` 起动(镜像 wake.go:128)。
   d. 状态回填:订阅该 session 的事件(session_state SSE 面),翻译为 TaskState 返回;blocking 语义=等到终态或超时,stream 语义=增量回传。
   e. 挂起传播:目标 session `PendingInterrupts` 非空 → Task 进 input-required;委派方收到后在**自己的** session 里转译为 ask_user interrupt(调用方 agent 决定怎么答或上报它的用户)。
   f. 并发第二发=拒绝(镜像 12-15 裁定:同一 contextID 已有活 run 时返回 ErrAskInProgress 语义的 busy Task)。
3. **Slot**(`slot.go`):`type Slot struct{ Registry; Exec; Log }`,构造期 `a2a.DelegateTools(slot) []coretools.Tool` 产工具族(见 D3),装配处一行:`a2aSlot := a2a.NewSlot(...); opts.ExtraTools = append(opts.ExtraTools, a2a.DelegateTools(a2aSlot)...)`(serve.go:548 同构)。
4. **Loopback 出面**(`server.go`,Batch D):`engine/a2a.NewJSONRPCServer(card, slot.Exec, log)` 产 handler,个人版挂 `127.0.0.1` 随机端口(端口+token 写 `~/.woca/` runtime 文件),AgentCard 于 `/.well-known/agent-card.json`。本机任意 A2A client 可发现并调用本机 side agent;`delegate` 工具的目标解析扩展「本机 loopback 卡」为可达对端(二期,先只读)。

### D3 工具面:delegate / list_agents / get_agent_card

宿主注入(ExtraTools),对每个 workspace 的**主 agent**与 side agent 都默认携带(ToolPlan Use/Omit 可关):

- `list_agents(query)` → `[]AgentCard` 摘要(读 registry;query 本地匹配,不出进程)。
- `get_agent_card(name)` → 单卡详情(skills/描述/在线状态)。
- `delegate(target, message, opts…)` → `(Task, error)`:target 解析(registry 命中 → inproc;未命中且配置了远端 `A2ARemoteSpec` → `Dial` wire)——**解析分叉收敛在此工具实现内**,agent 侧零分支。返回 Task 状态机;`wait=true` 时 blocking 到终态。
- 工具命名不加 `a2a__` 前缀(它们是宿主注入的一等公民工具,不是远端工具的代理;`a2a__` 前缀保留给将来 wire remote 工具直通,镜像 mcp/tool.go:28-29)。
- 治理:delegate 每次调用过既有 permissions 面(工具级 allow/deny);EE 侧 Batch E 接 permissions.Rules 加跨 workspace/跨机器规则。**这是 A2A 协议不管的 governance 层,woca 的差异点**。

### D4 A2A 触发 session 的落盘与可见性(后端)

**裁定(用户问题「公开 side-agent 开 session 能力 vs 硬编码」:两个都不)**:

- 不新增公开 API:executor 建 session 走 `handleCreateSession` 同构路径(sessions.go:36-87 的内部化函数——提取 `createSessionIn(ctx, ws, opts)` 供 HTTP handler 与 executor 共用,**不是新权力面**,是既有路径的第二个调用者)。
- 不硬编码 if-else:来源标记走数据字段,executor 是唯一写入者。

落地:

1. `sessionMeta` 增 `Origin string`(`omitempty`;session.go:214-228)。取值:空=用户;`a2a` = A2A 委派。`sessionSummary` 透传(session.go:399-410),前端 `Session`/`SessionSummary` 类型补 `origin`(types.ts:3-13/238-249)。
2. `createSessionIn` 增可选项 `origin`/`title`:executor 创建时直接预置 `Title = truncate(caller + ": " + 委派摘要, 40)`(sessionTitle 的 Title-非空优先规则 :608-613 保证后续不被覆盖)。标题带来源,抽屉里即使徽标未渲染也认得出。
3. machinetag 词汇新增 producer tag:`A2ATask = "<a2a-task"`(machinetag.go:27-40 家族)——委派通知进转写时包装 `<a2a-task caller="…">…</a2a-task>`;engine 侧 `Prefixes` 排除族与 `ci/check-machinetag-contract.sh`、web `MACHINE_TAG_PREFIXES`(transcript.ts NOTICE_TAGS 对拍)同步扩展——**消费排除自动获得**(retain.go/tui 折叠逻辑走 Prefixes 表)。
4. `run_started` 事件已有 auto/trigger 注解面(runs.go:656-662),trigger=`a2a:<caller>` 免费携带;ChatPanel "Auto" pill 语义顺延复用(不做新词汇)。
5. **新 SSE 事件 `session_created`**(ssevents.go:10-29 词汇表扩展):executor 落盘新 session 后广播;前端 stream 处理器(stream.ts:118-149)收到后 `store.insertSession()`(init 的单次拉取不动,增量靠事件)——保证**抽屉里 session 一定会出现,无需手动刷新**。

### D5 前端

1. **抽屉徽标**(SessionList.vue:142-180):session-row 内、icon 之后 title 之前,`s.origin === 'a2a'` 时渲染 brand-soft pill(样式取 OriginBadge.vue 先例,色彩语言维持黑白灰主题)。数据驱动,无 edition 分支。
2. i18n:`sidebar.a2aBadge`(en: 'A2A' / zh-CN: 'A2A';文案极简,徽标即语义)+ `sessions.a2aSessionTitle` 若需(标题已预置,暂不加)。
3. **活动面板**:ActivityPanel 四 tab 外不动;委派中的任务以 trigger=`a2a:*` 归入现有 run 事件流,不新建 tab(v1;若密度需要二期再议)。
4. 打开 A2A session 的聊天视图:正常 session 视图;首条 `<a2a-task>` 通知按 NOTICE_TAGS 渲染为通知卡(transcript.ts:19 扩展后自动成立,零新组件)。

### D6 出面 loopback server(个人版互操作,Batch D)

见 D2-4。要点:AgentCard skills=registry 汇总显式声明;`Executor` 收到外部 `message/send` → 与 inproc 同一条 Handle 路径(语义单源);鉴权=本地 token(默认仅 loopback,不出本机);`input-required` 对外部 client 按 A2A 协议原样返回(外部 client 自行答),与 inproc 的本地转译并存——**executor 不区分调用方身份做语义分叉,只按调用面(wire/inproc)返回协议各自期望的形态**,差异收敛在 engine/a2a 翻译层的两个出口函数。

### D7 EE 装配(Batch E,phased)

1. **Registry 换 PG + RLS**:同一 `internal/a2a.Registry` 接口,EE 实现落 wocadb PG,租户隔离走既有 RLS 惯例;presence 字段 LastSeen 由 bridge 心跳刷新(nacosrt 注册+心跳模式先例)。
2. **bridge `/a2a` 转发路由**:bridge 本是 HTTP 中继,新增路径段把 edge 来的 A2A JSON-RPC 转发到本机 loopback handler(D6 的 handler 挂到 bridge 进程内)——隧道模型不变,机器侧零新增入站。
3. **executor=wire-over-tunnel**:delegate 的 target 解析到远端机器时,`Dial` 的 CardURL 指向 edge 公开面,edge 经隧道到目标 bridge `/a2a`;离线目标 → 委派落持久 inbox(wocadb 表,persist-then-ACK,目标上线 bridge 拉取唤醒)。
4. **治理**:permissions.Rules 增跨 workspace/跨机器 delegate 规则面(规则词汇进既有 Rules 体系,不另起炉灶);审计走既有 ops 面。
5. **不变化**:engine/a2a 语义包、前端、session 可见性链路——三者在 EE 零改动或仅装配差异。

## 4. 依赖与体积防线

1. 只 import `a2a`/`a2asrv`/`a2aclient` 三包;**禁 import `a2agrpc/*`、`a2apb/*`、`a2acompat/*`**。
2. 防线测试(`engine/a2a/imports_test.go`):遍历包 import 图,断言无 `google.golang.org/grpc`、`google.golang.org/protobuf` 前缀——词汇面防回归测试先例(gateway 边界审计批次)。
3. binary 增量预算:JSON-RPC 全量 3.7 MB 裸表,engine 已含 net/http 基建,预期净增 ≤1.5 MB;CI 或本地 `go build` 尺寸对照非门禁项,记录于 PR 描述。
4. go.mod 出现 grpc require 条目(SDK 硬声明)——接受,不链接;不尝试 require 剪除(module graph 属 SDK 主权)。
5. SDK 版本钉 v2.9.0;升级走依赖升级轮惯例,先跑 imports 防线。

## 5. 分批实施

| Batch | 内容 | 验收 |
| --- | --- | --- |
| **A** | `engine/a2a` 语义包:词汇类型、翻译层、Executor 接口、SDK 封装构造器、imports 防线测试;engine go.mod 引 a2a-go/v2 | 包级测试绿;防线测试证明零 grpc 链接(`go list -deps` 断言);公共面 godoc 无 SDK 类型 |
| **B** | 宿主个人版:`internal/a2a`(registry/wocadb 表/inproc executor/slot/工具族)+ `createSessionIn` 提取 + origin 字段 + machinetag A2ATask + wake 链路 trigger | 同机两 workspace e2e:workspace A 主 agent `delegate` → B 的 side session 落盘、run 起动、终态回传;origin 落库 |
| **C** | 前端:session_created SSE、抽屉徽标、i18n、通知卡渲染 | Playwright:委派发生时抽屉即时出现带徽标的 session;reload 持久;zh/en 文案 |
| **D** | loopback 出面 server + AgentCard + 本地 token | 本机 A2A client(用 a2a-go client 写 e2e)经 card 发现并 message/send 走通;input-required 往返 |
| **E**(EE) | registry PG+RLS、presence、bridge `/a2a`、wire-over-tunnel、离线 inbox、permissions.Rules 面 | EE compose 栈双机模拟:跨机委派、离线补投、治理拒绝路径 |

依赖序:A→B→C 串行;D 依赖 A;E 依赖 A+B。B/C 可与 D 并行。

## 6. 裁定与开放问题

**已裁定**:

1. engine=语义+SDK 引入,实现归宿主(用户 2026-12-22;修订 12-15 旧稿的 Options 两槽+BuildAgent ConnectA2A 方案)。
2. 不公开 side-agent 开 session API、不硬编码:既有创建路径内部化共用 + `sessionMeta.Origin` 字段,executor 唯一写入者(用户问题,本 spec 答复)。
3. 徽标=数据驱动渲染,两 edition 同组件零分支。
4. v1 不做 gRPC/push-webhook/ListTasks/resubscribe;体积防线=imports 测试。
5. 委派通知复用 wake 链路(auto run + trigger 注解),不自建调度。
6. 标题预置于创建时(sessionMeta.Title 既有 omitempty 字段),sessionTitle 不动。
7. ANP/DID/x402 明确不采(单租户过度设计)。

**开放(实施期定,不阻塞)**:

1. `session_created` SSE 的载荷粒度(全 summary vs 仅 id+workspace)——倾向全 summary(前端免二次拉取)。
2. registry 的 Skills 显式声明落在 workspace 何处(独立 `a2a.yaml` vs CLAUDE.md front-matter)——倾向独立文件,避免污染用户文档。
3. loopback 端口/token 文件的生命周期(serve 重启漂移)——倾向稳定路径+内容寻址,ANet node 类外部工具可重新发现。
4. EE 离线 inbox 的 TTL/容量策略——吊销即终局原则下不做自动过期,仅容量上限;待 E 批细化。

## 7. 终局分层修订(2026-12-23,实施后重构;用户三裁定)

**裁定 1:删除 translate.go。** ContextIDToThreadID/ThreadIDToContextID 不是语义是字符串前缀(contextId 与 ThreadID 在 engine 层是同一个「会话钉子」的两个名字,宿主直接传 `WithThreadID(contextID)`);InputRequiredTask/PendingInput 一并删,构造内联。真正的翻译(SDK 枚举↔词汇)随 wire 面去 partners。

**裁定 2:SDK 整体出 engine,partners 新增第五域 `net`。** 结构 `partners/net/a2a`(JSON-RPC 面,含 grpc 禁入防线测试)+ `partners/net/a2a/grpc`(gRPC 面,薄构造器,与 JSON-RPC 共用 internal/sdkexec 的单份 Executor 适配——SDK 的 gRPC handler 复用 a2asrv.RequestHandler)。engine go.mod 移除 a2a-go:engine/a2a 回到 stdlib+engine-internal 叶子(TestStdlibOnly 防线);上游宿主 require partners/net 即得全套,import grpc 子包才付 ~9MB。发版链:engine 先发(携带 engine/a2a 新包)→ partners/net tag → 删 partners/net/go.mod 的本地 replace。

**裁定 3:engine 暴露面 = `WithAgent2Agent(*a2a.Capability)`,不做 NATIVE/REMOTE_JRPC 模式枚举。** 模式是注入物的事实,枚举是第二事实源必然漂移。Capability 持 `Executor + []AgentCard`(late-bind:build 时空壳、宿主 Store);`Capability.Toolset()` 产 delegate/list_agents/get_agent_card 三工具(工具族从 internal/a2a 上移进 engine——它是 A2A 能力的固定面);agentbuild.Options.A2A 在 build 时挂入 extraTools(与 scheduled.ExtraTools 同路)。internal/a2a 收窄为:Host 缝、Registry、Inproc executor(名字解析入内:metadata["workspace"] 接受 path/显示名/后缀;caller 富化 session:→workspace:)、LoopbackHandler(改用 partners 构造器)。Complete 的 completeInertOptions 契约测试将 A2A 列入拒绝清单(纯模型调用无会话面)。

重构后验证:engine/主模块/partners-net 三方 go test 全绿、partners-net jsonrpc+grpc roundtrip 过、web 零改动(796 单测维持)、双合同脚本过、最终 binary 45.1MB 含 a2a-go 零 grpc 链接。
