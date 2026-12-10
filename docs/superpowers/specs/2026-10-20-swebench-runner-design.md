# SWE-bench Verified 评测 runner（设计）

日期：2026-10-20
状态：已与需求方对齐方向（路线 B：只在 woca 自己仓库内做，官方 SWE-bench Verified，不向第三方 benchmark 仓库提交任何内容）
关联背景：openhuman 对比调研（会话 2026-10-20）。阶段 1 = runner 闭环，阶段 2 = token 效率审计。两者都在本分支落地。

## 1. 背景与目标

woca 目前只有 Terminal-Bench 2.0（Harbor）评测。SWE-bench Verified 是编码 agent 最常被引用的公开基准，官方机制为：agent 自行生成 patch（predictions.jsonl，每行 `instance_id` + `model_name_or_path` + `model_patch`），交给官方 `swebench.harness.run_evaluation` 在 Docker 中评分。生成侧完全自由。

目标：

1. **阶段 1**：`eval/swebench/` runner，跑通「生成 patch → 官方评分」闭环，固定 10 个实例冒烟。
2. **阶段 2**：token 效率审计脚本，测出 woca 首请求的 system prompt 与工具 schema token 数，口径对齐 openhuman-benchmarks（o200k_base 分词，报 system / tools / 合计）。

非目标：官方排行榜提交（阶段 4，另行决策）、并行多实例（v1 顺序执行）、接入 openhuman-benchmarks（明确排除）。

## 2. 关键决策

| # | 决策点 | 选择 | 理由 |
|---|---|---|---|
| D1 | 生成容器 | 官方 eval 镜像（`<ns>/sweb.eval.<arch>.<instance_id>`） | 仓库已在 base_commit、环境已装好、与评分同源；自建容器要复刻 12 个仓库的环境，不值 |
| D2 | 镜像获取 | 直接 `docker pull` 官方 Docker Hub 命名空间；缺镜像时报错并指引（gold 预热或 `--namespace ''` 本地构建） | 不在 runner 里重新实现官方镜像构建；ARM Mac 加 `--platform linux/amd64` 走仿真（与 eval/README 的 Harbor 经验一致） |
| D3 | patch 提取 | 容器内 `git add -A` 后 `git diff <base_commit>`（color 关闭） | 覆盖未跟踪新文件与 agent 误提交两种情况；以元数据里的 base_commit 为基准，不以 HEAD 为基准 |
| D4 | 指令与密钥注入 | 整段 shell 脚本经 stdin（`docker exec -i … sh -s`）送入容器 | problem_statement 可能很长，不走 argv；API key 不出现在任何 argv / 日志命令行里 |
| D5 | 执行模型 | 顺序执行，一次一个容器 | 逐实例计量干净，首版不引入并发复杂度 |
| D6 | 数据获取 | `prepare` 子命令一次性把实例元数据落地为 instances.jsonl，`generate` 只读本地文件 | 生成期不依赖 HF 在线；实例列表 pinned 在仓库里（instances.txt），可复现 |
| D7 | 测试框架 | unittest（零依赖） | 仓库无 pytest 约定；单测必须离线可跑 |
| D8 | 审计方法 | 本地 mock OpenAI 兼容 server 录下首请求，tiktoken o200k_base 分词 | 不消耗真实 API 配额；口径与 openhuman-benchmarks 的「首请求 system + tools 合计」可比 |

## 3. 总体流程

```
prepare                      generate（每实例顺序）                  grade
────────                     ─────────────────────                   ────────
datasets 拉 Verified   →     docker pull 官方镜像               →     官方 swebench
按 instances.txt 过滤        docker run -d（sleep infinity）          harness 评分
写 instances.jsonl           docker cp woca 二进制
                             docker exec -i: sh -s < 脚本
                               ├ 指令经 env 变量进 woca -p
                               ├ woca -p … --db none --permission-mode
                               │   bypassPermissions --output-format stream-json
                               └ tee /tmp/woca.txt
                             docker exec: git add -A; git diff <base>
                             docker rm -f
                             汇总 predictions.jsonl + metrics.jsonl
```

产物目录：`eval/results/swebench/<run-id>/`（gitignore）：

- `instances.jsonl` — prepare 落地的实例元数据
- `predictions.jsonl` — 官方评分输入
- `woca-logs/<instance_id>.txt` — 每实例完整 stream-json（含 result envelope）
- `metrics.jsonl` — 每实例 token / 成本 / 墙钟 / patch 字节数 / 退出状态

## 4. 模块划分

| 模块 | 职责 | 单测点 |
|---|---|---|
| `instances.py` + `instances.txt` | pinned 实例列表（10 个、8 仓库分层） | 数量、格式、唯一性、仓库多样性 |
| `instruction.py` | problem_statement → 指令模板 | 渲染确定性、含 /testbed 与禁提交约定、无注入风险（shlex 安全由 D4 承担） |
| `extract.py` | stream-json → result envelope（usage/cost）；git diff → 规范 patch | 末行 result 解析、脏行容错、patch 尾部空白规范化 |
| `predictions.py` | 写 predictions.jsonl | 恰好 3 字段、JSONL 可回读、空 patch 允许 |
| `runner.py` | prepare / generate / grade 三子命令；docker 命令与容器内脚本构造 | 纯函数级：woca 命令构造（key 不入 argv）、镜像名解析、diff 命令含 base_commit |
| `audit.py` | 阶段 2：mock server + 首请求录制 + 分词报告 | 非流式/流式两种响应、system/tools 提取、token 计数（注入假分词器） |

## 5. 风险与边界

1. **ARM 仿真慢**：官方镜像 x86_64，Apple Silicon 下 Docker 仿真执行，单实例时间放大（Harbor 经验已证实）。缓解：`--timeout` 默认 1800s 可调；README 记录。
2. **官方 harness 版本漂移**：入口模块为 `swebench.harness.run_evaluation`（非 `swebench.run_evaluation`），`--run_id` 必填。grade 子命令直接 shell 出去，不包装其语义。
3. **空 patch 诚实计数**：超时/失败实例写空 patch，官方计为 empty_patch（未解决）。不做静默重试。
4. **agent 可能读 git 历史**：官方 Docker Hub 镜像不含 reference fix（inspect_evals 2026-10-07 变更记录确认，Epoch ghcr 镜像才有该问题）。默认用官方命名空间。
5. **woca 二进制体积**：~61MB，每实例 `docker cp` 一次，本地 Docker 可接受（Harbor 同样做法）。
6. **审计的局限**：mock 只能录到 woca 真实发出的首请求；若 woca 在首请求前有探测调用（如 /v1/models），mock 一并响应。tiktoken 首次运行需联网取 BPE 文件，失败时报字节数并标注不可比。

## 6. 验收标准

1. `python -m unittest discover -s eval -t . -p "test_*.py"`（PYTHONPATH=.）全绿，零外部依赖。
2. prepare 产出 10 行 instances.jsonl，字段含 instance_id / repo / base_commit / problem_statement。
3. generate 在有 Docker + API key 的机器上可跑（本会话不执行，README 记录 runbook）；单测覆盖全部命令构造逻辑。
4. grade 拼出的命令与官方文档一致（含 ARM 的 `--namespace ''` 提示）。
5. audit 在本地无 API key 环境可跑，输出 system / tools / 合计三行 token 数。

## 7. 对官方 5.x 的对齐核查（2026-10-20 晚追加）

需求方提出质疑：runner 与官方代码库是否同一套？官方变了要不要重新适配？逐项核查
GitHub main 与 v5.0.1 tag、PyPI 5.0.2、两个 HF 数据集后，确认耦合模型并修复三处错误
（验收标准第 4 条中 `--namespace ''` 的说法随之作废，见下）。

**耦合模型（核查后的结论）**

| 层 | 归属 | 漂移风险 |
|---|---|---|
| 评分 | 官方 pip 包原样运行（`python -m swebench.harness.run_evaluation`），零复刻 | 无：升级 = 改版本号 |
| 数据集 + 镜像名 | 官方 enriched 数据集的 `image` 列，逐字读取 | 无：官方改名经 prepare 自动跟随 |
| 生成（无头 woca + patch 提取） | 本仓库，官方设计明确不管生成侧 | 无：官方变更不触及 |

文件级契约只剩 predictions.jsonl 三字段，跨所有大版本稳定。

**核查发现并修复的三处错误（原实现会在官方 5.x 上直接失败）**

1. **数据集错误**：swebench 5.x 自包含化（2026-02 重构）后要求 enriched 列
   （`image`/`eval_script`/`log_parser`/`eval_type`），只有 `SWE-bench/SWE-bench_Verified`
   有；原用 `princeton-nlp/SWE-bench_Verified`（15 列老版）会在 make_test_spec 处 KeyError。
   → DATASET_NAME 改为 SWE-bench org 版。
2. **镜像名不可推导**：官方镜像名含版本段（实证：`swebench/sweb.eval.x86_64.astropy_1776_astropy-12907`
   而非按 instance_id 拼接的 `astropy__astropy-12907`）。原 resolve_image 硬编码命名约定是错的。
   → 删除 resolve_image，改为 instance_image() 直读数据集 image 字段；platform 从镜像名推导。
3. **不存在的 CLI 参数**：5.x 的 run_evaluation 没有 `--namespace`/`--arch`（镜像名来自数据集，
   namespace 仅在 task-repo 构建路径内部反推）；`--instance_ids` 是 nargs="+" 空格分隔而非逗号。
   → 删除 --namespace/--arch 全部逻辑；gold 预热收编为 `grade --gold`（由我们的代码传实例列表，
   免去 shell 差异）。

**其他核查记录**：5.x 的 run_evaluation 不自动构建镜像（缺镜像时只 pull，构建需 --task-repo）；
空 patch 在 5.x 被过滤出报告分母（旧文档描述的 empty_patch 计数已过时）；`--task-repo` 在
argparse 中不存在（main() 签名有，供其他入口）。swebench 版本在 requirements.txt 精确锁定
（==5.0.2），升级时须重新核对 build_grade_command 的 CLI 契约（测试已固化该契约）。
