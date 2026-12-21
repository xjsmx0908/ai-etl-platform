# 问答故障取证对照

这次评测比较两种只读查证方式。两组从同一问答记录出发，沿已读记录中出现的引用补查，最多尝试四次。固定流程按文中顺序优先追查新找到的引用。Agent 使用项目现有的编排器和规划器，在相同的可用引用中选择下一条，也可以提前结束。两组最后用同一模型和提示生成归因、理由和证据 ID。Agent 的规划消耗额外模型请求。

样本包括一条根据台账重建的脱敏回放、一条由历史验收启发的合成情形和三条合成对照。重建使用替代标识符、金额、时刻和查证记录。

| 样本 | 待区分的情况 | 来源 |
| --- | --- | --- |
| QA101 | 用户空间缺少现行权威材料，另一个空间的新版来自测试 | [OPEN-29](open-items.md#open-29-user-uploads-空间缺一份现行差旅住宿标准内容缺口非代码缺陷) |
| QA102 | 新版已发布，旧索引代际仍参与回答 | 合成情形，取材自 [UAT-014](../issues/findings-register.md#uat-014-受管上传新版本后问答未切到新内容)，实测见下文 |
| QA103 | 新版仍待审批，旧版回答符合预期 | 合成 |
| QA104 | 无权读取审批和发布时间，需人工核对 | 合成 |
| QA105 | 同名文档、两个时刻，分别对应不同发布状态 | 合成 |

## 实测结果

本地 CPU 上用 `qwen2.5:1.5b`（模型摘要 `65ec06548149`）对每案运行一次。固定流程在五案中都取齐了必要证据，Agent 五案均未取齐。两组的归因和引用合格数均为 0/5。

| 样本 | 固定流程输出 | Agent 输出 |
| --- | --- | --- |
| QA101 | 取齐四条证据，仍误判为需要人工复核 | 把反馈正文当查找键，未获得额外证据。输出「缺少权威材料」，未附引用 |
| QA102 | 已读发布记录和索引记录，仍判为证据不足 | 读到发布记录后，因下一步查找缺少 `source` 参数中止 |
| QA103 | 读到明确的待审批状态，误称新版应已批准 | 首次查找的 `source` 不符合工具定义，未取得发布记录 |
| QA104 | 正确复述审批信息的访问限制，归因误选「缺少权威材料」 | 读到上传状态后，因下一步查找缺少 `source` 参数中止 |
| QA105 | 找到 07:00 的发布记录和 07:20 的旧代际，仍把两个时刻视为证据冲突 | 读到同名材料的目录后，因下一步查找缺少 `source` 参数中止 |

QA105 的关键记录是 07:20 的北区索引和北区发布记录。按引用出现顺序做广度优先会先消耗预算读 06:45 的记录和另一个园区，遗漏北区发布记录。改用同预算的深度优先后，两条关键记录都在前三次内取得。这一对照说明固定流程的查找策略会影响评测结论。

固定流程共发出 5 次模型请求，耗时 134.1 秒。Agent 共发出 11 次请求，耗时 147.9 秒，其中四案在查证阶段中止。耗时包含本机推理，无人工复核耗时可对照。样本与模型规模有限，这轮只支持暂缓接入，仍需用真实故障与更合适的模型验证增益。

## 复跑

在本地 Ollama 已有 `qwen2.5:1.5b` 的环境执行以下命令。

```sh
cd services/etl-worker
go run ./cmd/qa-incident-eval > qa-incident-results.jsonl
```

可用 `-case QA105` 只跑一案，用 `-repetitions 3` 重复配对。`-endpoint` 和 `-model` 可指定兼容 Chat Completions 的模型服务，需鉴权时通过 `QA_INCIDENT_EVAL_API_KEY` 提供凭据。运行只读取 [回放夹具](../scripts/fixtures/qa-incident-eval.json) 并调用模型。某组执行出错时，命令仍输出全部结果，再以非零状态退出。

JSONL 每行记录一案一组的尝试引用、成功读取的证据 ID、模型请求数和耗时。`evidence_complete` 检查是否取到预设必要证据。`pass` 还要求归因正确、全部必要证据被引用、无未读引用且理由非空。自动评分无法验证理由中的每一项主张，需对照记录复核。

## 从用户反馈出发的离线复核

这个对照模拟管理员收到一条可疑回答后会做的复核。用户只提供线索，例如当班同事给了不同的操作方式、现场显示的故障码与问答不符，或最新上传的指引和原答有出入。两组都从反馈、原回答、回答时刻和授权范围开始。每组最多检索四次，每次从夹具中返回一条可见材料。固定组依次查文档、审计、发布记录，再补查一次。Agent 用同一搜索工具按新发现的线索选下一步。最终判读使用同一模型和提示，材料按 ID 排序。

[六条反馈](../scripts/fixtures/qa-feedback-pilot.json)覆盖三条应更正、两条应保留、一条需有权限的人继续核对。[两条配对难例](../scripts/fixtures/qa-feedback-branching.json)有相同的反馈和原答。审计记录里的生效快照键一变，结论就从应更正变为原答适用。两组只能从给定的合成资料取证。

固定流程的取证可独立验证。六条反馈全部取齐预设证据，两条配对难例都漏掉适用快照。测试采用同一规则从反馈取复核单号，从返回的审计记录取快照键，再查快照和表单对照，共三次检索，两条都取齐。这里两条路径依赖的字段和关联相同，适合用确定性查询处理。

本地 Ollama 0.23.3 上用 `qwen3:1.7b`（模型摘要 `8f68893c685c`），每案各跑一遍固定组和 Agent 组。完整通过要求取齐并引用必要证据、标签正确、无未读引用、理由和处置非空、执行无报错。理由和处置是否符合证据仍需人工核对。

| 样本 | 组别 | 取齐证据 | 标签正确 | 完整通过 | 模型请求 | 推理及运行总耗时 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 六条反馈 | 固定 | 6/6 | 1/6 | 0/6 | 6 | 129.4 秒 |
| 六条反馈 | Agent | 4/6 | 1/6 | 0/6 | 28 | 455.8 秒 |
| 两条难例 | 固定 | 0/2 | 0/2 | 0/2 | 2 | 40.6 秒 |
| 两条难例 | Agent | 0/2 | 0/2 | 0/2 | 6 | 80.0 秒 |

Agent 四次因搜索缺少 `query` 中止。两条难例都只查到一份不适用的差旅发布记录。两组在六条反馈上的正确标签均来自 QF04，但只引用了一份发布记录，理由照抄提示中的占位词，处置为空。两组均有取齐证据仍误判的情况，例如 QF05 的固定组引用了当班移交专线的规定，却得出可暂存至周五的结论。这些数据只反映本次模型与工具配置。

另做一次判读检查，跳过检索，直接提供预设必要证据并去掉提示中的占位示例和编排器的消息包装。`qwen3:1.7b` 在 QFB01 识别出表单错误并引用三条证据。在 QF01，它判断应更正，但漏引证据并把明确的 18:00 截止说成待确认。在 QFB02，它承认原答和适用快照一致，却因为没写内部表单编码而判错。共同判读环节仍需校准，给出更多证据本身无法解决这个问题。

用 `qwen3:4b` 补跑同一直接判读流程。QFB01 和 QFB02 都超过单次 90 秒的本地请求时限。QF04 在 224 token 处截断，输出的是输入材料的复述，没有形成判读。三案均未得到可评分结果。

```sh
cd services/etl-worker
go test ./cmd/qa-incident-eval -run 'TestFixedFeedbackPilot|TestFeedbackBranching' -count=1
go run ./cmd/qa-incident-eval -feedback-fixture ../../scripts/fixtures/qa-feedback-pilot.json \
  -model qwen3:1.7b -reasoning-effort none > /tmp/qa-feedback-pilot.jsonl
go run ./cmd/qa-incident-eval -feedback-fixture ../../scripts/fixtures/qa-feedback-branching.json \
  -model qwen3:1.7b -reasoning-effort none > /tmp/qa-feedback-branching.jsonl
```

复跑直接判读时，在仓库根目录执行下列命令。它筛出预设证据再发给本地模型，复核时按夹具里的预期处置与理由核对模型输出。复跑 4B 补测时将 `qa_model` 改为 `qwen3:4b`，案例列表改为 `QFB01 QFB02 QF04`。

```sh
qa_model=qwen3:1.7b
qa_prompt='你是知识库问答复核员。依据材料确定回答时适用的规则，并与原回答比较。只输出 JSON，含四个字段。disposition 填 incorrect_answer（错答）、correct_answer（原答正确）或 needs_human（证据不足）。reason 写一句具体事实，evidence 是你依据的记录 ID 列表，next_step 写一句具体处置。'
for qa_case in QF01 QFB01 QFB02; do
  jq -cs --arg id "$qa_case" --arg prompt "$qa_prompt" --arg model "$qa_model" '
    flatten[] | select(.id == $id) | .expected.required_evidence as $ids |
    {report, as_of, scope, observed_answer,
      evidence: [.records[] | select(.id as $id | $ids | index($id))] | sort_by(.id)} |
    {model:$model, temperature:0, max_tokens:224, reasoning_effort:"none",
      response_format:{type:"json_object"},
      messages:[{role:"system", content:$prompt}, {role:"user", content:tojson}]}
  ' scripts/fixtures/qa-feedback-pilot.json scripts/fixtures/qa-feedback-branching.json |
  curl -fsS --max-time 90 -H 'Content-Type: application/json' --data-binary @- \
    http://127.0.0.1:11434/v1/chat/completions |
  jq -c --arg id "$qa_case" '{case_id:$id, response:.choices[0].message.content, finish_reason:.choices[0].finish_reason}'
done
```

这组样本已进入复核，评测能回答接到线索后怎样查。持续检查的筛选效果需要另测。可在相同人工复核名额下比较按事件挑选与随机抽样，统计可采取纠正行动的命中数，并用抽样估计未入队错答。

## 收到反馈后的独立取证对照

[八条合成反馈](../scripts/fixtures/qa-feedback-review-trial.json)覆盖两条常规查询、四条疑难复核和两条权限不足或证据缺失。QR03 和 QR04 的用户描述、原答和时间相同，后台记录分别支持更正和保留。QR08 检查固定流程能否沿结构化关联跨多个来源取证。两条转交案例只将可见的限制证明列入必要证据。每案在执行前冻结必要材料、预期处置和依据。

两组接收同一反馈、原答、回答时间和复核权限。两组共用按反馈单号查审计的第一步，每组最多搜索五次，每次最多返回一条未读可见记录。固定组随后追查已读记录中的显式关联，再拼接反馈、原答和已读记录的关键词。Agent 用同一工具决定后续查询和停止时机。它可见反馈输入、已读材料和搜索历史。评测器在取证结束后才对照必要材料清单。

首批四条留出案例 [QH01–04](../scripts/fixtures/qa-feedback-review-holdout.json) 由未参与初始实现的子代理编写，覆盖适用流程、实际生效时间、权限不足和标准的版本发布查询。Agent 经本地 HTTP 中继接收 Go 评测器逐轮提供的工具输入，独立的 Codex 子代理仅据此提交搜索或停止指令。搜索实际由 Go 工具执行。匿名证据包交给未执行取证的模型复核，给出更正、保留或转人工及依据。评审模拟管理员判读，没有测量人工耗时。

首批解盲后给固定流程加入一条通用规则。若已读正文提到可见资料目录中的完整标题，优先按标题补查。更新的固定组在首批案例中取齐 4/4。保留这条规则后，另由独立子代理编写并冻结 [QH05–06](../scripts/fixtures/qa-feedback-review-second-holdout.json)。新案例通过业务描述提示待核实的事实，没有给出决定性记录的标题或编号。固定组和 Agent 均按每案五次搜索的上限重新跑。两名未见语料和预期答案的子代理分别执行两个 Agent 案例，另两名只读匿名证据包的模型交叉复核，每名评审各看一条固定组、一条 Agent 组，且每案只看一组。

| 样本与配置 | 固定组取齐案例 | Agent 组取齐案例 | 固定组／Agent 组必要证据 |
| --- | ---: | ---: | ---: |
| 校准 QR01–08，`qwen3:1.7b` | 8/8 | 0/8 | 29/29、8/29 |
| 首批留出 QH01–04，`qwen3:1.7b` | 1/4 | 0/4 | 11/16、4/16 |
| 首批留出 QH01–04，Codex 子代理 | 1/4 | 4/4 | 11/16、16/16 |
| 首批复查，加强规则与已录制的 Codex 决策 | 4/4 | 4/4 | 16/16、16/16 |
| 第二批留出 QH05–06，加强规则与新 Codex 子代理 | 0/2 | 2/2 | 5/7、7/7 |

首批原固定组的盲审在 QH01 和 QH02 缺决定性证据，两案均待查。Agent 组分别支持更正和保留。QH03 两组均转人工，Agent 组查到权限限制并指出应找国际派遣核算组。QH04 两组均支持更正。加强后的固定组取齐了全部必要材料，这次首批复查只比较取证。

| 第二批留出 | 加强规则组的盲审 | Agent 组的盲审 |
| --- | --- | --- |
| QH05 日结缺数 | 查到源端投递入队，需结算值班继续核对主批在作答时是否签收 | 查到结算侧 08:36 签收的流水 `AUD-S57`，据第 6 版指引，将整日重跑改为对缺失门店做差量补数 |
| QH06 外协全文检索 | 查到首批开放范围，需工作区管理员继续核对账号当时所属组 | 查到 `AUD-W62` 记载账号 15:10 才调组，14:26 作答时仍仅可查标题和目录，因此保留原答 |

第二批固定组用满 10 次搜索，Agent 组用了 8 次搜索和 8 次规划请求，其中包含两次停止决定。两组均无越权返回或工具失败。首批本地 `qwen3:1.7b` 四案均以不支持的规划决策类型中止。Codex 取证通过本地中继运行，耗时包含中继等待，无法换算生产推理延迟或成本。两案证实的是合成场景中的补证增益。若签收状态和应答时的授权快照已能按业务日、账号等键直接查询，应再用直接查询做基线。

### 复跑独立取证

在 `services/etl-worker` 下执行，第三个夹具复跑时开启标题追查。将 `qa_review_endpoint` 和 `qa_review_model` 设为待测模型的 Chat Completions 地址及模型名。以下命令使用本地模型作为示例。

```sh
qa_review_endpoint=http://127.0.0.1:11434/v1
qa_review_model=qwen3:1.7b
go run ./cmd/qa-incident-eval \
  -feedback-review-fixture ../../scripts/fixtures/qa-feedback-review-second-holdout.json \
  -feedback-review-match-titles -endpoint "$qa_review_endpoint" -model "$qa_review_model" \
  -reasoning-effort none > /tmp/qa-feedback-review.jsonl
```

`score.missing_required` 为空表示取齐。`score.non_required` 记录额外材料，`score.search_misses` 和 `error` 分别记录搜索无匹配和执行失败。某个 Agent 执行失败时，命令仍输出每组实际取到的证据，最后以非零状态退出。复测首批时用 `qa-feedback-review-holdout.json`，分别开关标题追查。跑校准时用 `qa-feedback-review-trial.json`。在仓库根目录执行以下命令生成互盲的两套复核包，等两份判断提交后再由协调员解盲。

```sh
python3 scripts/prepare-qa-feedback-review.py /tmp/qa-feedback-review.jsonl /tmp/qa-feedback-blind-review
```

## 扩展到真实故障

普通问答即时返回检索来源、文档级引用及知识空间等检索信息。检索候选已带版本和代际，转换为回应来源时丢掉这两个字段。Web 代理也未转发后端可选的 `X-Trace-ID`。因此单凭用户反馈，无法稳定复查原回答当时看到的内容和权限。[问答响应](../services/etl-worker/internal/query/service.go#L204) · [候选字段](../services/etl-worker/internal/retrieval/types.go#L71) · [引用映射](../services/etl-worker/internal/query/citations.go#L12) · [Web 代理](../web/app/api/query/route.ts#L25)

建议试点收到反馈后、固定流程缺少决定性事实的复核入口。反馈附可回查问答 ID，按请求留存回答时间、当时的授权范围及检索涉及的文档、版本和代际。发布工作流已有带版本和代际的审计，可按租户、文档和时间关联。固定流程先按这些字段查证，仍缺资料时让 Agent 在同一授权范围下补证，给管理员交付证据和待确认事项，由管理员决定更正、保留或转交。[发布审计](../services/etl-worker/internal/publicationworkflow/postgres.go#L200)

试点用准备接入的模型重跑未见案例，再对真实反馈做配对盲审。对照一组从固定流程的证据包开始、另一组从补证后的包开始，由管理员各自查到可处置结论。预先确定同一正确性标准，记录漏判、错误更正、恰当转交、实际人工查证和返工时间及权限结果。只有正确处置所需的人工时间下降且错误更正不增加，才能确认这项接入带来业务收益。当前数据无法估算真实疑难反馈占比和人工节省，也未评测主动发现错答。

### UAT-014 原始记录回放

这次把原始问答、验收截图和只读查询的 PostgreSQL 记录用于同一条历史用例。12:58 UTC，换版期间问旧版标记，实际回答每次 80 元。13:01 按短新版文件名问，原答是「未找到相关文档，无法回答该问题」，界面显示强标识校验未通过。历史步骤摘要的 `still80=true` 与原答不符。13:33 的 120 元来自后续获批的完整版。[更正后的 UAT-014 台账](../issues/findings-register.md#uat-014-受管上传新版本后问答未切到新内容)

按租户、文档 ID、版本和索引代际关联发布审计、候选审批和索引清单，得到 12:57:53 旧版获批、12:58:02 短新版索引激活、13:22:41 短新版创建发布请求、13:29:55 完整版获批发布。存档里短新版没有批准记录或成功发布事件。13:01 的详情页显示已发布并有新旧切块，但缺少当次查询的候选版本、代际及授权快照。回放在执行前冻结处置为待核对拒答原因，现有依据不支持把原答更正为 120 元。

两组共用数据库关联结果，然后至多再搜四次。固定组从验收记录取到全部五份存档材料，包含预设三条必要证据。本地 `qwen3:1.7b` 在两次模型请求后因输出不支持的决策类型 `search` 中止，耗时 39.68 秒，仅保留共同起点。归档语料中没有能补齐请求快照的记录。这次只测已给线索后的取证，使用的是历史验收问题和离线复核编号，未涉及真实用户举报或实际管理员计时。

另用纯合成 QH05 验证待接入模型。Staging 的 `deepseek-v4-flash` 第一次请求 1.49 秒后收到 HTTP 403，本地 `qwen3:4b` 第一次请求 90.06 秒后超时。两次都未得到工具决策。模型接入失败和取证效果分别记录。

这条历史用例支持先给复核入口提供按键关联的证据。现有资料中没有能让 Agent 改变处置的补充证据，人工收益仍待验证。本地复跑记录保存在 `docs/evals/reports/qa-feedback-uat014/`，含冻结语料、数据库摘录、两组结果及盲审材料。待具备可回查的问答记录后，用新增反馈验证固定流程缺证的案例，按正确处置和人工计时决定是否接入。
