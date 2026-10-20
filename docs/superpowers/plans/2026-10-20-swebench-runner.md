# SWE-bench runner 实施计划

日期：2026-10-20
规格：`docs/superpowers/specs/2026-10-20-swebench-runner-design.md`
分支：`feat/swebench-eval`
纪律：每任务先写失败测试（RED）→ 最少实现（GREEN）→ 提交。全部单测离线可跑（unittest，零第三方依赖）。

## 任务清单

### T1 pinned 实例列表
- 文件：`eval/swebench/instances.txt`、`eval/swebench/instances.py`、`eval/swebench/test_instances.py`
- instances.txt：10 个实例（2026-10-20 从数据集快照抽取，8 仓库分层，每仓库 ≤2）：
  astropy__astropy-13033 / django__django-14122 / django__django-16877 / matplotlib__matplotlib-23412 / mwaskom__seaborn-3069 / pylint-dev__pylint-7080 / pytest-dev__pytest-7324 / pydata__xarray-4687 / sympy__sympy-13974 / sympy__sympy-19954
- RED：test 断言数量=10、格式 `^\S+__\S+-\d+$`、唯一、去仓库前缀后 ≥6 个不同仓库
- GREEN：`load_instances(path) -> list[str]`，跳过空行与 `#` 注释

### T2 指令模板
- 文件：`eval/swebench/instruction.py`、`eval/swebench/test_instruction.py`
- RED：同输入两次渲染结果相同；包含 problem_statement 全文、`/testbed`、`Do not create git commits`；problem_statement 含反引号/引号不影响输出安全性（渲染为纯文本拼接）
- GREEN：`build_instruction(problem_statement) -> str`

### T3 stream-json 解析与 patch 规范化
- 文件：`eval/swebench/extract.py`、`eval/swebench/test_extract.py`
- RED：多行 JSON 流（含脏行、非 JSON 行）取**最后一个** `{"type":"result"}`；无 result 返回 None；usage 字段 input_tokens/output_tokens/cost 提取；`normalize_patch` 只规范整体结尾换行（恰一个 `\n`，不去行内尾随空白——那会改写 patch 语义）、空输入返回 ""
- GREEN：`parse_result_event(text)`、`usage_from_result(event)`、`normalize_patch(diff)`
- 备注：解析逻辑与 `eval/woca_agent.py` 的 populate_context_post_run 同源，抽到独立模块复用

### T4 predictions 写出
- 文件：`eval/swebench/predictions.py`、`eval/swebench/test_predictions.py`
- RED：每行恰好 3 个键（instance_id / model_name_or_path / model_patch）；JSONL 逐行可回读；instance_id 或 label 为空抛 ValueError；空 patch 合法
- GREEN：`write_predictions(path, entries)`、`PredictionEntry` dataclass + `validate()`

### T5 runner 命令构造（纯函数）
- 文件：`eval/swebench/runner.py`、`eval/swebench/test_runner.py`
- RED：
  - `resolve_image(namespace, arch, instance_id)`：默认 `swebench/sweb.eval.x86_64.<id>:latest`；namespace="" 时 `sweb.eval.<arch>.<id>:latest`（本地构建命名）
  - `build_agent_script(...)`：容器内 shell 脚本文本——指令与 API key 经环境变量、key 不出现在脚本内命令行（脚本内 `unset` 语义与 woca_agent.py 一致）、woca 参数含 `--db none --permission-mode bypassPermissions --output-format stream-json --max-turns`
  - `build_diff_command(base_commit)`：`git add -A` + `git -c color.ui=never diff <base>`，base 经 shlex.quote
  - `build_grade_command(...)`：`-m swebench.harness.run_evaluation`、`--run_id` 必带、`--dataset_name princeton-nlp/SWE-bench_Verified`
- GREEN：实现三个纯函数 + `main()`（argparse 三子命令 prepare/generate/grade，docker 走 subprocess，generate 含超时与 finally 清理容器）

### T6 阶段 2 审计工具
- 文件：`eval/swebench/audit.py`、`eval/swebench/test_audit.py`
- RED：
  - mock server 对非流式请求返回合法 chat.completion；对流式请求返回 SSE（含 [DONE] 与 usage 尾块）
  - `extract_prompt_parts(request_json)`：取 system 消息内容与 tools 数组，缺失返回空
  - `token_report(parts, tokenizer)`：system / tools / 合计 三行，tokenizer 注入假对象
- GREEN：`RecordingServer`（http.server 线程）+ `audit_main()`：起 server → 跑 `woca -p "Reply with OK." --provider openai --base-url … --api-key dummy --db none --max-turns 1` → 录首请求 → tiktoken o200k_base（惰性导入，缺库回退字节数并标注）→ 打印报告 + 落 first_request.json

### T7 文档与收尾
- `eval/swebench/README.md`：runbook（venv、prepare/generate/grade、ARM 注意、gold 预热技巧、超时调优）
- `eval/swebench/requirements.txt`：datasets、swebench、tiktoken（仅运行期需要，单测零依赖）
- `eval/README.md` 加一节链接
- `.gitignore`：`.cache/`、`eval/results/`
- Makefile：`eval-swebench-test` 目标（unittest discover）
- 全量测试跑绿 → commit

### T8 对齐官方 swebench 5.x（2026-10-20 晚追加，源于耦合面核查）
- 核查对象：GitHub main/v5.0.1、PyPI 5.0.2、`SWE-bench/SWE-bench_Verified` 与 `princeton-nlp/SWE-bench_Verified` 两数据集
- 修复：
  - DATASET_NAME → `SWE-bench/SWE-bench_Verified`（5.x 评分必需 enriched 列，princeton-nlp 老版会 KeyError）
  - 删 resolve_image（官方镜像名含版本段、不可推导，实证 `astropy_1776_astropy-12907`）→ instance_image() 直读数据集 `image` 列；platform_for_image() 从镜像名推导 docker --platform
  - 删 --namespace/--arch 全链路（5.x CLI 无此参数，传了会 unrecognized arguments）；gold 预热收编为 `grade --gold`（内部传 nargs="+" 的 --instance_ids）
  - requirements.txt 锁 swebench==5.0.2；generate 落 run.json manifest（含 swebench 版本，漂移可见）
- RED：instance_image 直读/缺字段报错、platform_for_image 三态、grade 命令永不含 --namespace/--arch、gold 模式 argv 形状
- GREEN：全量测试跑绿 → commit

### T9 依赖管理迁移到 uv（2026-10-20 晚追加）
- 需求方要求：弃 pip + requirements.txt，用 uv sync 管理
- 做法：eval/swebench/ 成为独立 uv 项目——pyproject.toml（`package = false`，只装依赖不打包）+ 提交 uv.lock（跨机版本一致）；删除 requirements.txt 避免双源
- 运行方式：仓库根目录 `uv run --project eval/swebench python -m eval.swebench.runner …`（uv run 每次自动 sync，即"更新包"的入口）；或直调 eval/swebench/.venv/bin/python（`-m` 自动把仓库根加进 sys.path，无需 PYTHONPATH）
- 更新路径：改 pyproject.toml → uv sync → 提交刷新后的 uv.lock
- 验证：uv.lock 生成、swebench 5.0.2 落地、venv 直调与 uv run 两条路径均跑通、单测全绿

## 集成验证（不在本会话执行，留给需求方）

1. `make eval-binary` → 静态二进制
2. 建 venv 装 requirements → `python -m eval.swebench.runner prepare`
3. gold 预热官方镜像：`python -m swebench.harness.run_evaluation --predictions_path gold --instance_ids <10个> --run_id warm`
4. `python -m eval.swebench.runner generate --run-id smoke-1 …`（API key 经环境变量）
5. `python -m eval.swebench.runner grade --run-id smoke-1` → 官方报告
6. `python -m eval.swebench.audit --binary build/…` → token 三行数
