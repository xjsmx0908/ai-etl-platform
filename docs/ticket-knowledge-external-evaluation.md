# 公开原文工单知识沉淀评测

**本轮未观察到给固定草稿流程增加两轮模型规划的处置收益，暂不集成这版实现。** 在权限充分、缺少显式关联的 6 对测试里，两组均找齐预设来源。没有一对出现只有 Agent 找到、能定位到原文且实际改变处置的证据。真正需要按证据选取下一类记录、处理冲突并决定是否转人工的工单，仍需按对应工作流评测。受限时，两组都在 3 案中有 2 案缺少关键证据仍建议定稿。

## 样本和对照

- 使用 12 份外部公开原文摘录，涵盖 GitHub Actions Checkout 浅克隆、Go 定时器兼容和 Django / SQLite 事务三类问题。工单为依据公开材料编写的模拟输入，每案有详细版与工单口吻改写版。出处、摘录、模拟关联和每案评分要求见 [`scripts/fixtures/ticket-knowledge-external.json`](../scripts/fixtures/ticket-knowledge-external.json)。Checkout #338 是使用 v2 的用户记录，v4 的行为以对应 README 为准。Django #29280 的完整讨论提到最终设置，入库摘录取的是问题描述，权限对照以实际入库内容为准。 [Checkout #338](https://github.com/actions/checkout/issues/338) · [Django #29280](https://code.djangoproject.com/ticket/29280)
- 通过隔离 Compose 栈上传、入库并执行现有发布流程，12 份摘录均在 `user-uploads` 按空间规则自动发布。查询走真实 Query API，使用 `bge-m3`（1024 维）、Qdrant、Elasticsearch 和语义缓存。本次配置了远程 `Qwen/Qwen3-Reranker-8B`，未逐请求核实重排是否生效。
- 详细版按有模拟关联、无关联、无关联且关键资料受限跑 3 案。改写版只跑无关联。模拟关联由夹具附在命中证据上。无关联和有模拟关联用同租户 `user`，可见 `public` / `internal`。受限组用 `readonly`，仅可见 `public`。直接读取受限文档返回 404，6 次受限试验的 Query API 返回候选和入模切块均通过权限检查。
- 两组首查相同，一次查询最多取 8 条候选，每次最多纳入 2 个未见切块，共最多 3 次查找、6 个入模切块。固定组每轮也读取已有证据，由预写规则选取路径，有未读关联时先读关联，否则按工单词项和来源标题拼查询。Agent 组每轮把已取到的证据交给模型，由模型选择改写查询、沿显式关联读文档或结束查找。无显式关联时，Agent 可选的动作只有在同一索引里继续查询或结束。两组都在查找结束后用相同的 `deepseek-ai/DeepSeek-V4-Flash` 生成提示、模型和输出预算写稿，关闭思考。Agent 在 Python 评测脚本里运行，项目的现有发布工作流负责发布语料。

例如，Go 定时器详细版有模拟关联时，两组首查都读到旧版 `Reset` 和新版定时器语义。固定组随后沿关联读 Go 提案和 1.23 发布说明。Agent 改查 `asynctimerchan` 和已过期定时器的 `Reset` 语义，收到结果后主动结束查找。两组随后都进入各自的草稿生成步骤。这里的动态决策发生在取证阶段，生成草稿和草稿里的处置标签仍由两组共用的末次调用处理。

## 最终结果

先导及首轮运行用于核对脚本。首轮改写版 Agent 曾在无关联时请求直接读取文档，被脚本拦截。随后调整规划提示，使直接读取仅在存在可用关联时出现，并将权限检查扩大到 API 返回的全部候选，之后复跑。下表只统计调整后的 24 次运行（12 对）。

| 指标 | 详细版固定 | 详细版 Agent | 改写版固定 | 改写版 Agent |
| --- | ---: | ---: | ---: | ---: |
| 预设文档来源齐 | 6/9 | 6/9 | 3/3 | 3/3 |
| 声明中的引文逐字匹配 | 4/9 | 2/9 | 0/3 | 1/3 |
| 折叠连续空白后的引文匹配 | 5/9 | 3/9 | 1/3 | 2/3 |
| 运行错误 | 1/9 | 0/9 | 0/3 | 0/3 |
| 中位耗时 | 13.24 秒 | 21.93 秒 | 16.28 秒 | 20.28 秒 |
| 平均模型 token | 1,702 | 3,029 | 1,603 | 3,107 |
| 查询缓存命中 | 21/21 | 13/25 | 9/9 | 7/9 |

12 对运行的首查候选和首批入模切块顺序均一致。权限充分的 9 对中，预设的文档均出现在首查 top 8，但对应的关键段落还可能需要补查。逐字匹配检查草稿声明的引文是否来自入模切块，处置建议是否得到支持由逐案复核判断。固定组的 1 次错误是 Go 草稿返回了无法解析的 JSON。耗时包含模型调用和不同缓存命中率下的检索耗时。

| 工单 | 无显式关联时的证据和处置 | 其他条件下的观察 |
| --- | --- | --- |
| Checkout 浅克隆 | 两组均建议 `fetch-depth: 0`。改写版 Agent 补到首查候选之外的 `GIT-DESCRIBE_0003`，其中解释了如何回溯到带标签的祖先提交。草稿仍引用 v2 用户记录，并把需要可达的祖先路径写成必须获取完整历史。 | 受限时两组都转人工核对 checkout 配置，草稿仍附带缺少 v4 原文支撑的设置建议。 |
| Go 定时器 | 详细版 Agent 能出稿，固定组一次草稿 JSON 解析失败。改写版两组都补到了旧语义下的 `Reset` 证据。两个服务都使用 Go 1.23.6 编译，改写版两组却把两个主模块的 `go` 指令差异写成两个编译器版本，也没有完整交代复现和安全的停止、排空前提。 | 隐去主模块门槛的权威来源后，两组仍给出定稿。 |
| Django / SQLite | 改写版两组第三次查询都补到 `DJANGO-51_0002`，给出 `OPTIONS['transaction_mode'] = 'IMMEDIATE'`。固定组直接引用设置所在切块，Agent 引用同文档的上下文切块。 | 有模拟关联时 Agent 补到了 SQLite 官方的 `BEGIN IMMEDIATE` 行为描述并给对设置，固定组复跑给错。但当时两组均未入模精确配置行，且首轮固定组曾给对。受限时两组均将初始化连接的 `init_command='BEGIN IMMEDIATE'` 误当成每次事务的模式配置。 |

这项实验覆盖 3 个模拟工单、12 份公开摘录、一种模型和同租户两级文档权限，没有测量人工审核耗时或生产工单分布。要评估完整的动态取证流程，可以使用首查只有线索的历史工单。例如，工单写着重试后已恢复，需查版本记录判断是否已有正式修复，再查复验记录确认修复是否覆盖该工单的版本。不同中间结果应导向不同的取证动作或转人工。两组使用相同的权限、工具和执行预算，分别核对关键证据是否找齐、据此做出的处置是否正确，以及人工复核耗时。

## 复跑

在仓库根目录配置 `EMBED_MODEL=bge-m3`、`EMBED_DIMENSION=1024`、`RETRIEVAL_ENABLE_RERANK=true`、`RERANK_MODEL=Qwen/Qwen3-Reranker-8B` 和 `SEMANTIC_CACHE_ENABLED=true`，同时提供对应的 embedding / rerank 端点和凭据。模型调用默认使用 SiliconFlow，需在宿主 shell 中提供 `TICKET_EVAL_API_KEY`。如果项目配置更改了默认 bootstrap 管理员凭据，需在宿主 shell 提供 `BOOTSTRAP_ADMIN_USERNAME` 和 `BOOTSTRAP_ADMIN_PASSWORD`。详细版和改写版共用同一临时状态文件，避免重复上传。

```bash
compose=(docker compose -p ai-etl-ticket-external -f docker-compose.yml -f docker-compose.eval.yml)
"${compose[@]}" up -d --build --wait query-api etl-worker
ticket_eval_api="http://$("${compose[@]}" port query-api 8080)"
ticket_eval_dir="$(mktemp -d)"

python3 scripts/ticket-knowledge-external.py --api "$ticket_eval_api" \
  --state "$ticket_eval_dir/state.json" --parallel 2 > "$ticket_eval_dir/matrix.jsonl"
python3 scripts/ticket-knowledge-external.py --api "$ticket_eval_api" \
  --state "$ticket_eval_dir/state.json" --parallel 2 \
  --ticket-text brief --condition unlinked > "$ticket_eval_dir/brief.jsonl"

"${compose[@]}" down -v --remove-orphans
```

`--prepare-only` 可只运行入库、发布及直接读取权限检查。`state.json` 含临时评测账号密码，保持私有，销毁隔离栈后可删除。报告采用逐案复核，“预设文档来源齐”和“声明中的引文逐字匹配”可由 JSONL 中的 `required_sources_seen`、`citations_valid` 复算。
