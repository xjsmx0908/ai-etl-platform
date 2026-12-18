# 问答故障取证对照

这次评测比较两种只读查证方式。两组从同一问答记录出发，沿已读记录中出现的引用补查，最多尝试四次。固定流程按文中顺序优先追查新找到的引用。Agent 使用项目现有的编排器和规划器，在相同的可用引用中选择下一条，也可以提前结束。两组最后用同一模型和提示生成归因、理由和证据 ID。Agent 的规划消耗额外模型请求。

样本包括两条根据台账重建的脱敏回放和三条合成对照。重建使用了替代标识符、金额、时刻和查证记录，台账只用于核对案例来源与目标归因。没有在原始环境中重现事故。

| 样本 | 待区分的情况 | 来源 |
| --- | --- | --- |
| QA101 | 用户空间缺少现行权威材料，另一个空间的新版来自测试 | [OPEN-29](open-items.md#open-29-user-uploads-空间缺一份现行差旅住宿标准内容缺口非代码缺陷) |
| QA102 | 新版已发布，旧索引代际仍参与回答 | [UAT-014](../issues/findings-register.md#uat-014-受管上传新版本后问答未切到新内容) |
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

## 扩展到真实故障

普通问答即时返回检索来源、文档级引用及知识空间等检索信息。检索候选已带版本和代际，转换为回应来源时丢掉这两个字段。Web 代理也未转发后端可选的 `X-Trace-ID`。因此单凭用户反馈，无法稳定复查原回答当时看到的内容和权限。[问答响应](../services/etl-worker/internal/query/service.go#L204) · [候选字段](../services/etl-worker/internal/retrieval/types.go#L71) · [引用映射](../services/etl-worker/internal/query/citations.go#L12) · [Web 代理](../web/app/api/query/route.ts#L25)

最小扩展是让用户反馈附带可回查的问答 ID，按请求留存时间、当时的授权范围，以及检索来源和引用涉及的文档、版本和代际。发布工作流已有带版本和代际的审计，可按租户、文档和时间关联。固定流程先按这些字段查证。在下一批未见样本里覆盖按键可解决、必须改变调查方向和证据不足三类，并盲审两组的处置与依据。比较达到正确处置所需的人工查件、核对和返工时间，同时统计错误更正与恰当转人工的比例。当前只测了模型和程序耗时，真实反馈量和管理员耗时仍待测。[发布审计](../services/etl-worker/internal/publicationworkflow/postgres.go#L200)
