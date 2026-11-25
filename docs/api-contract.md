# API 与跨服务契约

机器可读规范为 [OpenAPI 3.1 准备基线](../contracts/openapi.json)。以下区分现有机器契约与 [v0.5](architecture-v0.5.md) 的目标行为。各功能开工时先更新对应机器契约及测试。

## 公共约定

- `/api/v1`，UTF-8 JSON，外部 UUID，时间戳 ISO 8601 UTC，媒体时间为原文件轴上的毫秒。
- 登录获得短期 Bearer access token。内部服务凭证与用户 token 分开；内部接口不直接对浏览器开放。
- 资产不存在与不可访问统一返回 404；登录无效 401；范围/额度策略拒绝使用稳定错误码。
- 列表使用 cursor/limit，默认20、最大100，排序包含稳定 ID。游标属于用户与过滤条件，不能跨范围复用。
- 创建上传、确认视频、创建会话、提问、发起分析、数据集导入、创建实验、重跑任务携带 `Idempotency-Key`。
- 幂等键作用域为用户+接口+Key，绑定规范化请求摘要。相同内容返回原逻辑资源；不同内容返回409。有效期后重用规则需明确，首版默认按24小时保留记录。
- 返回202的接口表示已接受任务，使用 run/task查询最终状态；HTTP成功不代表模型已完成。

错误结构：`{request_id, error: {code, message, details?}}`。稳定错误码候选：VALIDATION_ERROR、UNAUTHENTICATED、NOT_FOUND、IDEMPOTENCY_CONFLICT、REVISION_CONFLICT、CONVERSATION_BUSY、CAPABILITY_NOT_READY、QUOTA_EXCEEDED、DEPENDENCY_UNAVAILABLE、RUN_CANCELLED。

笔记 PATCH 必须携带读取时的 revision；过期返回409与最新revision，不静默合并或覆盖。导出是ZIP内的Markdown+截图，不依赖临时图片链接。

## 上传确认

上传授权返回upload_id、upload_url、需要的headers和过期时间。确认视频只提交upload_id，不允许用户指定任意服务端对象key。Go校验所有者、对象存在、大小、声明hash与媒体信息，再创建素材和处理任务。单独SRT/VTT来源不获得视频/画面能力。

首版可先实现本地存储适配；接口语义与之后的S3直传一致。上传完成不直接发布，索引验证后才开放检索能力。

## 问答与SSE

准备基线的会话绑定当前视频版本。提问创建独立 run，同会话只允许一个活动 run。重复或冲突请求通过幂等和 CONVERSATION_BUSY 处理。

v0.5 增加合集会话。每轮问答冻结已发布索引及可用成员清单，响应明确已覆盖与未就绪成员。旧快照仍需按当前归属和成员资格校验。联网按轮保存开关，默认关闭。字幕引用关联素材版本和时间段，单帧引用关联素材版本与帧时间，网页引用关联已保存片段。模型补充解释有独立标识。

SSE：`GET /runs/{run_id}/events`，持久化事件格式见 [事件Schema](../contracts/events.schema.json)。事件ID为`run_id:seq`。Last-Event-ID必须属于同一run，按seq补发；事件过保留期返回明确的重同步提示，客户端重新GET运行快照。

持久化：阶段、发现证据、错误、终态。token增量仅临时展示，重连从最终结果/状态恢复。关闭SSE连接不取消任务，取消使用独立接口。

## 内部执行与工具契约

Go → Python：execute/resume，包含run_id、execution_epoch、graph_revision、输入快照、视频范围、已发布索引快照、限额和trace上下文。Python输出结构化事件/结果，Go验证epoch与引用后写业务表。请求断开不直接假设远端已经停止，恢复需先确认执行权。

Python → Go：search_transcript、get_context、get_frames、inspect_frame、get_evidence、reserve_model_call、report_usage。每次调用携带内部凭证、run_id、epoch和稳定step_key，工具再次查业务权限与取消状态。

检查点是Python的执行状态，业务会话和运行终态属于Go。在线协调者对证据的检查不代替离线评测。

## v0.4契约增量（设计，尚未写入机器契约）

依据[v0.4架构](architecture-v0.4.md)，对应功能开发前补齐OpenAPI与内部Schema：

- 素材详情按摘要、章节、文本索引、视觉与笔记返回能力/产物状态，不能只用一个ready。独立字幕明确无原视频画面能力。
- 笔记生成选择版本化模板；返回结构化NoteDocument、证据及原始来源链，Markdown是其渲染结果。补充解释明确标注，保存保留revision与生成基线。
- 任务详情返回阶段/attempt、输入与配置摘要、耗时和失败类别；重跑默认原快照，显式改配置创建新版本。
- execute/resume增加尝试检查点命名空间、Go已接受的checkpoint_ref、兼容版本与完整检查点回执；旧epoch不能提交新的业务状态。
- 模型预占返回reservation_id和期限；用量回报按reservation幂等，记录实际/估算/unknown。已发生调用的迟到结算与新工具调用的epoch校验分别处理。
- P1增加授权的检索调试和版本化检索配置入口；候选、排名、扩展窗口与降级记录均限定用户素材范围。

以上是设计差异清单，不代表当前28个操作已支持这些字段。既有幂等、归属校验、单视频问答和并发保存约束继续有效。

## 评测导入与实验快照

文件JSONL先在前端读取并按 `DatasetImport.cases` 提交JSON，逐条使用 [用例Schema](../contracts/eval-case.schema.json) 校验；格式正确后再校验素材所有权、参考片段和时间范围。所有用例通过后事务创建数据集版本，失败返回行号/字段，不出现半套已发布数据集。

合成样例asset_ref在导入准备阶段解析为实际注册素材版本。创建实验时冻结素材、索引、数据集、模型、提示词、检索、图和评分器版本。对照页显示所有不同配置；只有数据与评分标准相同的实验才直接比较。
