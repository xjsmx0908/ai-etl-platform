# 疑难知识修复 Agent

用户可以从问答结果发起自动核查。独立的 Python 服务使用 FastAPI 接收证据核查请求，并使用 LangGraph 为管理员执行进一步的检索、发布状态检查和问答复跑。Go Query API 执行受限工具调用，并在 PostgreSQL 中保存反馈、修复单、证据引用和复验结果。

## 从问答发起核查

1. 提问后，在本次回答下方点击 **对此答案有疑问？**，可选填想核实的内容，再点击 **提交核查**。只需要指出疑问，同一回答只建立一次任务。
2. 后台串行处理提交的反馈，使用提问者当前及原有权限范围内的已发布资料。首轮证据不足时，Agent 可根据型号、条款或反馈中的线索自行选择一次补查。资料支持原答时显示核查依据，足以更正时在原回答下展示更正引文。可以保存进度链接。
3. 受管空间的反馈需要人工判断或自动核查重试耗尽时，系统自动在 **疑难知识修复** 建单。工单保留原问题、适用范围、反馈身份及初步核查证据。个人上传空间的反馈在问答页查看结果。
4. 用户可以在问答页的反馈记录查进度，结案时获取管理员填写的对外说明。

反馈由用户提交触发，提交窗口为原答生成后七天。未转人工的反馈记录自原答生成起保留 30 天。转人工后，未结案的进度可持续查询，结案结果自结案起保留 30 天。原答生成满 30 天后，系统清理反馈跟踪记录中的原答、引用、备注和重复诊断结果，保留原问题和跟踪状态。查看详情需具备原问答空间的当前访问权限。短暂诊断故障由后台重试，重试耗尽后显示核查未完成或已转人工。

## 处理修复单

1. 在 **疑难知识修复** 打开反馈自动生成的修复单。先查看用户反馈和原有证据，需要补查时再启动 Agent。诊断探针以发起管理员的权限运行。管理员也可为主动发现的问题手动建单。
2. 根据证据记录处置。处理反馈时先核对当次原答证据。可复核的原拒答仍然适用时，可以填写理由后维持原答。历史证据不足时，可以记录无法核实及原因，或继续处理当前的知识缺口。缺少权威资料时保留待办。只需修正检索时，在完成检索修正后复验。需要更新知识时，在 **知识发布中心** 发起或跟进审批，将同空间的精确候选发布请求关联到工单，正式发布后再复验。
3. 反馈工单以原提问者身份、角色、空间和适用范围复跑问题。账号停用、角色变化或失去空间访问权时暂停复验。手工工单由管理员指定同租户、可查询该空间的活跃普通成员。
4. 对照实际回答、预期答复与引用，确认语义正确后填写对外结案说明。发布型工单必须引用其绑定请求的当前文档版本及索引代际。结案时再次核对成员权限和所有引用版本，变化后需要重新复验。

每次诊断最多调用五次工具，其中问答探针最多一次。待发布和引用版本异常有可核对的状态或版本证据。检索限于当前空间和权限范围内的已发布正文，以及按文件名或文档 ID 连续片段匹配的登记记录。Agent 会优先用问题中的型号或目录编号搜索登记记录。待发布资料只在正文中包含型号时，登记搜索可能漏掉它。缺资料、内容缺口和未发现异常仍需要人工核对，预期答复只提供核查线索。排查失败时可重试。普通成员复验失败时，从页面记录核对引用、成员权限和目标发布状态后重试。

## 部署与回滚

在运行现有栈的 Compose 项目目录使用同一项目名、基础 Compose 文件和 `.env`。确认 Query API 为单副本（`API_REPLICAS=1`）。一次诊断的短时工具令牌保存在签发它的 Query API 实例内存。构建前核对磁盘余量，可在其他构建环境产出镜像并部署已验收的标签。

1. 生成两端共享的令牌文件。新部署使用 `openssl rand -hex 32` 生成随机令牌。文件置于忽略提交的目录，将其绝对路径填入 `.env` 中的 `KNOWLEDGE_REPAIR_TOKEN_FILE_PATH`。默认镜像中 Query API 和 Agent 均以 UID 999 运行。在 Linux 上可将文件设为 `999:999` 所有、`0400` 权限。更换令牌后同时重建两端容器，使其读取同一个文件。
2. 核对 `KNOWLEDGE_REPAIR_MODEL_BASE_URL` 与 `KNOWLEDGE_REPAIR_MODEL`。模型需支持 OpenAI 兼容的 Chat Completions JSON 对象响应。核查会传入问题、旧答、可选备注与获准查阅的证据片段，启用前须选用获准处理这些数据的端点。覆盖文件默认沿用系统的 `llm_api_key` secret，也可另加本地覆盖文件为 Agent 挂载独立密钥。Agent 诊断默认限时 43 秒，Query API 对单次 Agent 调用限时 50 秒。对已验证支持 `thinking.type=disabled` 的模型端点，可设置 `KNOWLEDGE_REPAIR_MODEL_DISABLE_THINKING=true` 以缩短模型响应时间。在 `.env` 置 `QA_FEEDBACK_ENABLED=true` 开启问答反馈入口和后台核查。
3. 保存当前 `query-api`、`web` 和已启用的 `knowledge-repair-agent` 的镜像 ID、回滚标签及 Compose 配置顺序。备份 PostgreSQL 并用 `pg_restore --list` 核对归档。通过覆盖文件构建、配置检查、定向更新。已有镜像交付时，在最后一份覆盖文件指定验收过的 `image:` 标签后执行 `up`。

```bash
docker compose -f docker-compose.yml -f docker-compose.knowledge-repair.yml config --quiet
docker compose -f docker-compose.yml -f docker-compose.knowledge-repair.yml build query-api web knowledge-repair-agent
docker compose -f docker-compose.yml -f docker-compose.knowledge-repair.yml up -d \
  --no-deps --no-build --pull never --wait --wait-timeout 90 query-api web knowledge-repair-agent
docker compose -f docker-compose.yml -f docker-compose.knowledge-repair.yml ps query-api web knowledge-repair-agent
```

启动时 Query API 执行疑难知识修复迁移 `0033` 至 `0037`。旧反馈只在保存了当次原答实际引用或明确拒答原因时提供原答依据。未结案的旧修复单需要记录处置决定，修复后按当前权限重跑复验。Agent 只在 Compose 网络提供 HTTP 服务，默认资源上限为 256 MiB 和 1 CPU。切换后检查 Query API `/healthz`、Agent 容器健康状态、Web 登录与管理员入口。用测试成员及测试资料核对反馈进度、核查证据、权限复验和结案回传。

需要回滚时，使用原基础配置及固定原镜像标签的回滚覆盖文件，对 `query-api web` 执行 `up -d --no-deps --no-build --pull never`。原部署已启用 Agent 时，一并恢复其镜像。原部署未启用 Agent 时，停止本次引入的 `knowledge-repair-agent`。镜像回滚保留数据库迁移和修复单记录。回滚后复查登录与普通问答。

## 验收

Python 服务可独立运行测试。

```bash
cd services/knowledge-repair-agent
uv run --with-requirements requirements-test.txt python -m pytest -q
```

端到端脚本要求隔离 Compose 项目名以前缀 `ai-etl-knowledge-repair-test` 开头，`COMPOSE_FILE` 指向隔离栈的文件，测试数据库为该项目自己的 PostgreSQL。隔离栈需要有正常的入库、检索、发布预审和问答能力，启动管理员的用户名和密码由 `BOOTSTRAP_ADMIN_USERNAME` 与 `BOOTSTRAP_ADMIN_PASSWORD` 提供。可参照仓库发布中心验收的 Compose 配置，用 `release-model` 提供确定性的嵌入和低风险发布预审，另为修复服务指定支持结构化诊断的模型；其密钥可用额外覆盖文件单独挂载。脚本在隔离库创建普通成员与空间授权测试数据，并通过 HTTP 验证待审批诊断、证据持久化、权限隔离、批准后复验精确引用和幂等结案。[发布中心验收启动配置](../scripts/release-center-functional-acceptance.sh)

准备好隔离栈后，从仓库根目录执行，并将 `--api-url` 设为隔离 Query API 的地址。

```bash
python3 scripts/knowledge-repair-acceptance.py --api-url http://127.0.0.1:8087 \
  --report artifacts/knowledge-repair-acceptance/report.json
```

验收问答入口时，为隔离栈增加 `scripts/docker-compose.qa-feedback-acceptance.yml`，启用反馈和确定性核查模型。使用同一隔离栈和 `COMPOSE_FILE` 运行以下命令。

```bash
python3 scripts/qa-feedback-acceptance.py --api-url http://127.0.0.1:8087 \
  --report artifacts/knowledge-repair-acceptance/qa-feedback.json
```

打开隔离 Web 工作台检查管理员入口、诊断证据、成员复验、关单及失败重试。隔离流程验收覆盖测试资料的闭环，真实业务中的准确率和耗时收益需要以实际修复单单独衡量。[验收脚本](../scripts/knowledge-repair-acceptance.py)
