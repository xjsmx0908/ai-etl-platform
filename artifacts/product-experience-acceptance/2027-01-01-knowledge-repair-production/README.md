# 疑难知识修复生产验收

2027-01-01 UTC，通过生产 HTTPS、Chromium、真实 Query API、PostgreSQL 和 Agent，使用专用测试租户、测试账号与合成资料。验收应用版本为 `8a512dbde2c7a58d7e1e9dc09ffe75019b8510af`，与合并提交 `4a11432ec2a16aec953abd4b96945eed0dbf84ab` 的文件树一致。Query API 与 Web 实例分别于 07:17:58 和 07:18:05 UTC 启动。Agent 实例从 2026-12-31 03:46:23 UTC 起运行。

## 页面与业务流程

| 场景 | 生产观察 | 证据 |
| --- | --- | --- |
| UAT-031 | 待补权威资料时保留待办。确认合理拒答后，管理员填写结论并结案，反馈者可回看。 | [结果](results.json) · [结案页面](02-closed.png) |
| UAT-032 | 复验者被移除空间权限后，旧复验关单返回 `409`。反馈者访问进度返回 `403`，历史隐藏此条反馈。恢复权限后重新复验产生新记录并成功关单，反馈者重新登录可见结果。 | [结果](results.json) · [撤权页面](06-revoked-feedback.png) · [修复结论](07-published-resolution.png) |
| UAT-033 | 筛选合成空间和处理状态，在第二页找回第 26 条待办并验证详情深链与重载。 | [结果](results.json) · [第二页](01-page-two.png) |
| UAT-034 | 自动移交包含具体疑点、原答复状态和原取证。重新排查后页面展示两次取证，API 核对原取证一致。 | [结果](results.json) |
| UAT-035 | 窄屏问答保留「我的回答反馈」，待处理与结案后均可定位原问题，结案后保留 30 天。 | [处理中](01-waiting.png) · [结案页面](02-closed.png) |
| UAT-036 | 个人反馈证据不足时，页面引导补线索并聚焦输入框，管理员队列无对应工单。模型核查故障与重试耗尽由候选隔离栈覆盖。 | [生产页面](03-personal-next-step.png) · [候选复验](../../../issues/findings-register.md#uat-036-自动核查失败或缺证且未移交时无后续动作) |
| UAT-037 | 工单关联待审批申请并直达该申请。发布前复验返回 `409`。第二位管理员批准后，复验引用关联申请的准确文档版本与索引代际。 | [结果](results.json) · [待审批](04-pending-release.png) · [复验](05-exact-verification.png) |
| UAT-038 | 生产复验以原只读反馈者权限查询，换成普通成员返回 `400`，结案结论回传原反馈者。隔离栈额外覆盖原反馈者角色提升后的权限限制。 | [结果](results.json) · [复验](05-exact-verification.png) · [修复结论](07-published-resolution.png) |
| UAT-039 | 在原问答页面点击保存进度链接即看到最新结论和查看期限，重载后结果一致。 | [结果](results.json) · [结案页面](02-closed.png) |

权限验证中，同租户管理员与非反馈者读取私有反馈均返回 `404`，普通成员读取修复工单返回 `403`，异租户管理员读取工单返回 `404`。

## 发布与恢复验证

候选隔离栈完成发布中心专项验收，15 项通过。生产归档在隔离 PostgreSQL 实例完成恢复和 `0036`、`0037` 迁移演练，保留既有工单 5 条和反馈快照 11 条，5 条关联反馈全部补齐来源。 [发布中心专项结果](../../knowledge-repair-acceptance/release-regression.json)

首次合成文档上传遇到 Elasticsearch 磁盘水位只读保护。清理 Docker 构建缓存后，可用空间为 15 GiB。合成文档重新上传后可写入索引，并经 Agent 预审进入待审批。

生产 Compose 持久化配置和回滚配置通过 `docker compose config --quiet`，Query API、Web 与知识修复 Agent 的持久化配置哈希和运行容器一致。 [发布验证](https://github.com/xjsmx0908/ai-etl-platform/actions/runs/53105000142) · [主分支 CI](https://github.com/xjsmx0908/ai-etl-platform/actions/runs/53105000186)

验收后停用两个合成租户的 6 个本地测试账号。既有登录会话访问会话接口与业务接口均返回 `401`，原密码登录返回 `403`，数据库确认 6 个账号均已停用。保留验收工单、发布和审计记录。

证据 JSON 使用验收结果字段，去除工单、回答、资料和用户标识。截图来自合成场景，遮盖登录名。
