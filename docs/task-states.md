# 任务、运行与恢复状态

## 批量导入

批次明细按提交顺序返回。每项从 `awaiting_upload` 开始。传输未完成时保留该状态，输入已确定无效时进入 `failed`，确认入库后进入 `queued`。Worker 阶段状态和导入项状态分别记录，导入项根据有效阶段结果进入 running、retry_wait、succeeded 或 failed。批次聚合根据每项当前状态计算。

取消未启动的项直接进入 `cancelled`，运行中的项先进入 `cancel_requested`。确认、取消与阶段提交均在各自的执行权和事务边界生效。一个项失败或取消不影响其他项。

## 固定处理阶段

`queued → running → succeeded`；可重试错误进入`retry_wait → queued`；不可恢复或重试耗尽进入`failed`；取消进入`cancelled`。

阶段依赖：文件校验 → 字幕导入/转写 → 有效字幕。此后摘要、章节和分段/Embedding分别执行，只有检索分支继续构建 → 核验 → 发布。摘要不等待索引；视觉增强、笔记按各自产物依赖执行。每种能力分别记录状态，不能用一个video.ready掩盖差异。

阶段冻结输入、上游产物、effective_config、模型/提示词/解析器版本和复用键。重试沿用原快照，仅重跑失效阶段及受影响下游；显式改变配置才生成新版本。章节迟到不静默改写稳定segment ID。

当前执行 `ingest_prepare`，Worker 从固定路径读取源文件并校验大小和 SHA-256。通过校验的 SRT 会解析为字幕条目，日志记录解析条目数。格式错误、正文编码不是有效的 UTF-8，或字幕时间超出源时长时，任务记为 `INVALID_SRT`。成功时，字幕片段按文件顺序写入 `segments`，关联 `source_verified` 产物。片段、产物、尝试结果和任务状态在同一事务提交。

摘要的生成和保存分开。`PrepareDraft` 读取已有摘要或调用模型，得到待写入结果。`Draft.Store` 在调用方的事务中核对用户、素材版本、输入键和当前文字稿。调用方控制提交或回滚，可以和任务终态一起提交。当前由 `summary-preview -save` 调用这套保存流程。

Outbox 通过短租约认领，Redis I/O 在事务之外执行。重复投递沿用同一个 Outbox ID 作为 Asynq 消息 ID。任务取得执行权时核对当前投递 ID，为每次尝试递增 epoch。巡检会重新派发丢失的投递，回收过期的执行权。过期的 Worker 不能提交结果。

可恢复的源文件读取错误最多自动重试两次。手动重试保留任务 ID、输入版本及历史尝试，同时重置自动重试预算。运行中收到取消请求会停止续租，并在有权的尝试结束或巡检回收后落为 cancelled。已经成功的任务保留终态。

## 交互运行

`queued → running → succeeded / partially_succeeded / failed / timed_out`。

取消：queued可直接cancelled；running先写cancel_requested，再停止后续调用并传播给Python/子进程，清理后cancelled。终态不可被迟到结果回写为成功。已交给供应商的请求可能继续消耗额度，记录实际结果。

## 执行权

Go在MySQL保存递增epoch、租约、attempt和heartbeat。取得执行权与状态修改必须条件更新；旧epoch的新工具请求、业务事件和结果被拒绝。Python不持有业务MySQL命名锁。

检查点空间按run_id+epoch+graph_revision隔离。Python只写本尝试空间，Go只接受有效epoch的完整检查点回执并记录accepted_checkpoint_ref。新尝试恢复Go已接受且版本兼容的检查点，再写新空间；旧图迟到不能污染新尝试。跨尝试恢复适配须保留完整CheckpointTuple、metadata和pending writes并通过实际中断测试，无法验证时明确失败或重跑可幂等步骤。

接受的checkpoint_ref指向在一致提交边界封存的不可变恢复包，包含内容摘要与版本；不指向仍可追加pending writes的活跃Redis键。快照导出、持久化、条件接受和恢复分别验证。

租约丢失主动停机，但正确性不能依赖旧进程立即退出。外部请求可能继续计费；已存在reservation的迟到用量允许幂等结算，不能被“拒绝旧epoch”一起丢弃。

## 重试分层

- 连接中断、可恢复限流、依赖短暂不可用：指数退避、抖动、有限次数。
- 输入格式、权限、素材删除、维度不匹配：明确失败，不能无脑重试。
- 外部请求结果未知：优先查询/复用供应商请求ID或已保存产物；重试可能重复计费，记录不确定性。
- Asynq重投只代表需要重新检查任务，业务阶段是否继续由MySQL状态判断。

## 队列、巡检与模型额度

ingest、interactive、evaluation各自有独立Worker和并发上限，初始2/2/1，仅作为开发配置。模型供应商总额度还需要跨Worker预占；队列并发不等于全局模型并发。

维护入口独立低并发运行，负责Outbox补投、卡住任务巡检和清理。巡检结合心跳与实际排队/活动记录，不能把队列积压当成Worker死亡；重试耗尽保留失败归档与受控重跑记录。

Go统一约束Python推理和Go侧ASR/Embedding/视觉调用。模型调用以reservation_id幂等预占次数、并发与预算，按实际或标注的估算用量结算。结果未知进入unknown待对账；租约超时不直接证明供应商停止，也不自动按零费用退回全部额度。

离线评测取消停止派发新用例，处理已运行用例的取消结果；失败/超时/取消不从报告分母消失。

