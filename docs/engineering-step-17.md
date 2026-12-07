# 第 17 步工程验收

本报告覆盖 [BQ01–BQ14](engineering-quality.md#2-后端故障测试矩阵)。复测使用独立的本机 MySQL 和 Redis。Go 集成测试通过公开 API 确认一批字幕、提交问答和启动评测，由 Asynq Worker 与 Python Agent 执行。模型和 Milvus HTTP 端点使用本地夹具。

## 复现

激活项目工具链，并将以下环境变量指向专用的 MySQL、Redis 和项目 Python 虚拟环境。MySQL 测试账号需要创建和删除临时数据库的权限。测试为每个案例建立单独的 MySQL 数据库，并在结束时清理。Redis 用于队列和检查点，应使用独立实例。

| 变量 | 值 |
| --- | --- |
| `API_TEST_MYSQL_PORT` | 临时 MySQL 的本机端口 |
| `API_TEST_MYSQL_USER`、`API_TEST_MYSQL_PASSWORD` | 临时实例的账号和密码 |
| `TASK_TEST_REDIS_PORT` | 临时 Redis 的本机端口 |
| `AGENT_TEST_PYTHON` | 项目虚拟环境中的 Python 绝对路径 |
| `ENGINEERING_REPORT_DIR` | 报告输出目录。应使用绝对路径 |

在仓库根目录运行。

```powershell
. ./scripts/activate.ps1
$env:AGENT_TEST_PYTHON = (Resolve-Path .venv/Scripts/python.exe).Path
$env:ENGINEERING_REPORT_DIR = Join-Path (Get-Location) '.local/engineering-step-17'
$env:GIN_MODE = 'release'
Push-Location backend
go test ./... -count=1 -timeout=15m
go tool pprof -top (Join-Path $env:ENGINEERING_REPORT_DIR 'cpu.pprof')
go tool pprof -top -inuse_space (Join-Path $env:ENGINEERING_REPORT_DIR 'heap.pprof')
go tool pprof -top (Join-Path $env:ENGINEERING_REPORT_DIR 'goroutine.pprof')
Pop-Location
```

只重跑性能测量与投递故障时，在 `backend` 运行。

```powershell
go test ./internal/apiserver -count=1 -v -run 'TestEngineering|TestOutboxRecoversRedisFailureAndLostAcknowledgement|TestInteractiveModelSlotSurvivesBackgroundSaturation'
```

## 故障矩阵

| ID | 故障或竞争 | 断言与复现用例 |
| --- | --- | --- |
| BQ01 | 并发用同一个幂等键，或在事务末尾注入写入失败 | 两次调用返回同一轮次，改内容冲突。Outbox 写入失败时视频、版本和任务一起回滚。 `TestPrepareRunIsAtomicAndIdempotentForSingleVideo`、`TestSingleConfirmationRollsBackWhenOutboxWriteFails` |
| BQ02 | MySQL 已提交，Redis 连接被拒绝 | Outbox 回到待投递状态，用户仍查到排队。连接恢复后补投成功。 `TestOutboxRecoversRedisFailureAndLostAcknowledgement` |
| BQ03 | Redis 入队后模拟丢失确认，再模拟消息丢失 | 同一投递 ID 重发并恢复，最终一个成功尝试、一个验证产物和一条字幕。完成后的重复投递领取为空。 `TestOutboxRecoversRedisFailureAndLostAcknowledgement` |
| BQ04 | 强制推进租约到期时间，恢复任务和问答 | 新代次能领取。Go 已核验的问答检查点可复用，篡改包触发重跑。旧代次不能发布。 `TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation`、`TestChatCheckpointRecoveryFencesAnExpiredAttempt` |
| BQ05 | 执行中取消，旧 Worker 或模型随后返回 | 取消后的产物不发布，问答会话释放，实际发生的旧用量仍能结算。 `TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation`、`TestChatCancelReleasesConversationAndSettlesLateUsage` |
| BQ06 | 新 Milvus 构建缺少应有的向量，或 Embedding 生成中途失败 | 首次无核验记录时不可发布。后续核验失败保留旧发布指针。 `TestPublishVerifiedTestBuild`、`TestEmbeddingTranscriptBuildPublishAndSearch` |
| BQ07 | 持有任务或向量写入租约时删除视频，注入本地文件和 Milvus 故障，再重放投递 | 删除标记、合集修订和清理任务原子提交。晚到结果与旧上传授权被拦截。后台重试后移除目标文件和向量，保留仍被其他素材引用的截图和其他素材的向量。 `TestVideoDeletionRetriesCleanupAndFencesLateWriters`、`TestDeletedVideoRejectsLateSourcePublication` |
| BQ08 | 两个 Worker 竞争最后一个模型并发槽 | 只有一个预占成功，账本唯一键保护结算记录。 `TestModelQuotaSerializesReservationsAndRecoversUnknown` |
| BQ09 | 模型已返回供应商请求 ID，响应正文中断或租约过期 | 未知用量保留请求身份和估算额度。迟到凭据可完成对账。 `TestSelectedSummaryAndProcessingOptionSupplement`、`TestModelQuotaSerializesReservationsAndRecoversUnknown` |
| BQ10 | 真实入库队列与问答、评测池并发执行。另行占满后台模型槽 | 入库摘要与评测占满后台上限后，额外后台预占被拒绝，在线问答仍能占用预留槽。再一次在线预占受全局上限拒绝。 `TestEngineeringMixedLoad`、`TestInteractiveModelSlotSurvivesBackgroundSaturation` |
| BQ11 | Redis 中保留有效检查点，恢复前删除素材。检索期间移出合集 | 恢复时按当前访问权限核验，旧缓存、旧结果和来源无法发布。检索返回前重新核验成员。 `TestChatCheckpointRecoveryFencesAnExpiredAttempt/revoked`、`TestSearchManifestTranscriptUsesFrozenBuildAndRechecksAccess` |
| BQ12 | 先生成 AI 提案，再从另一个标签页保存人工修订 | 过期提案返回冲突，人工稿和非目标章节保留。 `TestNoteDraftRevisionAndChapterProposalAreIsolated`、`TestNoteRewriteRetainsStalePreviewAndMetersModel` |
| BQ13 | 断开 SSE 并关闭原 HTTP 服务，后台继续，重启服务并拿旧游标重连 | 版本及持久化序号稳定，重放补齐遗漏事件，最终状态和章节可读取。 `TestVideoProgressAndChaptersSurviveDisconnect` |
| BQ14 | 固定查询数据规模，采集有界混合负载的运行剖析 | 执行计划、任务样本和剖析结果见下文。 `TestEngineeringTaskHistoryQuery`、`TestEngineeringMixedLoad` |
| BQ15 | 同一账号+IP 在 15 分钟内连续 5 次错误登录 | 第 6 次返回 429 + `Retry-After`；其他账号不受影响。 `TestLoginIsRateLimited` |

## 投递故障的定位

按 `request_id` 查到确认请求及 MySQL 中的初始任务。该任务的 `task_id` 和 `event_id` 连接 Outbox 待投递、Redis 恢复后的确认丢失，以及恢复扫描重新发布这三段。进程退出通过在 Redis 接收后中止确认并使租约到期模拟。Redis 断连通过访问已关闭的本机端口触发。

Worker 以同一投递 ID 领取，记录请求、阶段、尝试和执行代次。重复投递最后由 MySQL 拒绝领取。记录中的事件是实际 JSON 日志和测试检查点，末尾的次数来自数据库断言。 [完整投递故障 trace](engineering-evidence/step-17-fault-trace.json)

## 混合负载

2026-12-02 在 Windows 11 26100（amd64）运行。Go 1.27.4，`GOMAXPROCS=28`，MySQL 8.0.43，Redis 8.2.11，Python 3.14.6。测试同时提交 1 个十项字幕批次、8 个在线问答和 1 个八例单 Agent 评测。入库、在线问答和评测 Worker 并发分别为 2、2、1。模型账本全局上限 5，其中 2 个槽为在线请求预留。摘要和查询向量夹具每次等待 120 ms。

从首批并发提交到记录全部终态用时 2.708 秒。36 个阶段或轮次全部成功，10 个提交请求均返回 202。下表按最近秩计算分位数，单位为毫秒。排队从该阶段或轮次的创建时间算到领取时间，执行从领取算到记录终态。摘要阶段在字幕入库成功后单独计时。

| 阶段或轮次 | 样本 | 排队 P50 / P95 | 执行 P50 / P95 | 错误率 |
| --- | ---: | ---: | ---: | ---: |
| 字幕入库 | 10 | 1,001.814 / 1,033.374 | 2.541 / 7.403 | 0 / 10 |
| 摘要 | 10 | 1,226.777 / 1,473.981 | 126.922 / 131.611 | 0 / 10 |
| 在线问答 | 8 | 837.252 / 1,150.090 | 162.318 / 223.134 | 0 / 8 |
| 评测 | 8 | 1,013.287 / 1,628.019 | 153.290 / 220.969 | 0 / 8 |

26 次模型调用全部结算，从预占到结算的 P50 / P95 为 122.285 / 123.965 ms，夹具峰值并发 3。另一个故障测试将模型上限设为 3，先由摘要和评测分别占满两个后台槽。额外的摘要和评测请求均得到 `ErrQuotaExceeded`，第一个在线请求获准，第二个在线请求遇到全局上限。 [混合负载与逐项样本](engineering-evidence/step-17-mixed-load.json)

## 查询对照

同一 MySQL 实例有 18,002 条任务。被查询账号有 6,001 条，其中 40 条失败。另一账号有 12,001 条，其中 4,000 条失败。取当前账号最近 20 条失败任务，额外取 1 条判断下一页。两种计划返回相同顺序的 21 条记录。API 执行一次分页查询。

基线在同一 SQL 上用 `IGNORE INDEX` 排除新增索引。各预热一次后计时 30 次。计时包含 Go 扫描结果及本机数据库连接往返。

| 计划 | 任务索引迭代行数 | P50（ms） | P95（ms） |
| --- | ---: | ---: | ---: |
| 排除新索引，以状态读取所有失败任务后按账号过滤 | 4,040 | 4.515 | 5.888 |
| 默认计划使用 `idx_tasks_owner_status_recent`，在索引查询时限定账号和状态 | 40 | 0.565 | 1.007 |

该数据分布下两种计划均保留排序。主要节省来自读取失败任务时先限定账号。 [实际 SQL 和 MySQL 执行计划](engineering-evidence/step-17-task-history-query.json)

## Go 性能定位

排队 P95 在 1.03–1.63 秒之间，执行 P95 在 7–223 ms 之间。结合逐项时间，字幕入库在 Outbox 下一轮扫描后开始，摘要从依赖完成到再次领取也经历一次扫描周期。当前实现每秒扫描一次 Outbox，问答和评测每 500 ms 轮询空队列。此场景下队列等待对用户可见时间的影响大于执行。

CPU 在 2.71 秒窗口内累计采样 310 ms，其中 `runtime.cgocall` 为 160 ms，MySQL 包读取调用栈累计 20 ms。在 Worker 停止并执行 GC 后，Go goroutine 从 29 降到 22，堆分配从约 3.24 MiB 变为 3.97 MiB。保留的 goroutine 大部分停在连接读写、MySQL 连接监视和 Redis 的客户端循环。堆采样中较大的项目包括 Go 运行时分配、MySQL 连接监视和 JSON 编码器。 [Go 剖析摘要](engineering-evidence/step-17-go-profile.txt)

这组数据的范围是短时本机测试与可控依赖。生产吞吐、长时间资源增长、真实模型与 Milvus 的延迟需要在对应环境另行测量。

## 删除清理重试

在 MySQL 和本地文件目录运行 `TestVideoDeletionRetriesCleanupAndFencesLateWriters`，使用 HTTP 夹具模拟 Milvus 插入已发生但返回 503。第一次清理遇到临时上传路径故障，第二次发现活跃写入租约，第三次在尝试删除向量时收到 503。恢复后第四次完成。原文件、临时上传和独占截图均已移除。删除按账号、版本、构建和模态过滤，另一个账号的向量及共享截图仍可读取。复测通过推进测试库中重试时间及写入租约来触发状态流转。 [删除清理 trace](engineering-evidence/step-17-deletion-cleanup-trace.json)

迁移 `000021` 后，新写入的向量在调用 Milvus 前记录所属版本和目标地址。更早版本尚未登记过的试验向量没有可用于定向清理的 MySQL 记录。 [Milvus 删除接口](https://milvus.io/api-reference/restful/v3.0.x/v2/Vector%20(v2)/Delete.md)

## Stage 4 复跑（2026-12-07）

在 Go 1.27.4、MySQL 8.4.13、Redis 8.2.11、Windows amd64、`GOMAXPROCS=28` 上复跑。混合负载仍是本机夹具，模型夹具每次等待 120 ms；不是生产模型或 Milvus 的真实延迟。

| 用例 | 结果 |
| --- | --- |
| `TestChatCancelReleasesConversationAndSettlesLateUsage` | PASS，3.98s；取消后旧响应不发布，迟到用量仍结算 |
| `TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation` | PASS，3.58s；新代次可领取，旧代次不能发布 |
| `TestOutboxRecoversRedisFailureAndLostAcknowledgement` | PASS，5.34s；Redis 拒绝连接期间保持待投递，恢复后补投一次 |
| `TestEngineeringMixedLoad` | PASS，10.35s；36 个阶段/轮次全部成功，0 错误 |
| `TestLoginIsRateLimited` | PASS，4.55s；5 次失败后第 6 次 429，其他账号不受影响 |
| `TestLoginRateLimitSharedAcrossInstances` | PASS，4.12s；两个 handler 实例共享 Redis，失败分散后仍阻塞 |
| 双 API 进程共享 Redis | PASS；18081/18082 两个进程，5 次失败分散后第 6 次 429 + Retry-After 900，其他账号 200 |

混合负载（提交到全部终态 3.246s，workers ingest/chat/evaluation = 2/2/1，模型全局 5 槽、2 槽预留）：

| 阶段或轮次 | 样本 | 排队 P50 / P95 | 执行 P50 / P95 | 错误率 |
| --- | ---: | ---: | ---: | ---: |
| 字幕入库 | 10 | 924.412 / 1030.135 | 31.326 / 51.322 | 0 / 10 |
| 摘要 | 10 | 964.358 / 1288.981 | 166.899 / 181.125 | 0 / 10 |
| 在线问答 | 8 | 1167.172 / 1613.562 | 295.010 / 437.863 | 0 / 8 |
| 评测 | 8 | 1426.592 / 2672.576 | 312.183 / 439.551 | 0 / 8 |

26 次模型调用全部结算，预占到结算 P50 / P95 为 134.040 / 140.417 ms；夹具峰值并发 3。

### 登录限流

- 键：`账号 + 客户端 IP`；窗口 15 分钟，最多 5 次失败。
- 第 6 次返回 `429 TOO_MANY_ATTEMPTS` + `Retry-After: 900`；成功登录清零。
- `cmd/api` 注入 `RedisLimiter`（`INCR` + 首次 `EXPIRE`），多实例共享同一计数；`auth.NewService` 默认仍用内存版，测试和未注入场景使用。
- Redis 不可用时限流器返回错误，API 选择 **fail-open**（登录可用优先），这是安全/可用性取舍；日志和监控应覆盖这种降级。
- 代码：`backend/internal/auth/service.go`、`backend/internal/auth/redis_limiter.go`；Redis 单测 `TestRedisLimiterBlocksAndClears`；HTTP 429 用例 `TestLoginIsRateLimited`（默认内存版）；handler 级共享用例 `TestLoginRateLimitSharedAcrossInstances`；真实双进程探针 `scripts/login_limit_probe.py`（本轮 18081/18082 通过，5 次失败分散，第 6 次 429，其他账号 200）。

### 双进程复现

两个 API 进程使用同一 `.env`、同一 MySQL 和同一 Redis，只改 `API_PORT`；`METRICS_PORT` 留空避免端口冲突。

```powershell
go build -o api.exe ./cmd/api
# 终端 A
$env:API_PORT='18081'; $env:REDIS_PORT='6380'; $env:METRICS_PORT=''
./api.exe -env-file <abs .env> -web-dir <abs web>
# 终端 B
$env:API_PORT='18082'; $env:REDIS_PORT='6380'; $env:METRICS_PORT=''
./api.exe -env-file <abs .env> -web-dir <abs web>
# 探针
python scripts/login_limit_probe.py --first http://127.0.0.1:18081 --second http://127.0.0.1:18082
```

探针注册账号、交替发 5 次错误登录、在第 6 次断言 429 + `Retry-After: 900`，再验证另一个账号仍能 200。这是真实进程级验证，不是 handler 级模拟。

### 复现命令

```powershell
$env:API_TEST_MYSQL_PORT='13306'
$env:API_TEST_MYSQL_USER='root'
$env:API_TEST_MYSQL_PASSWORD='<test password>'
$env:TASK_TEST_REDIS_PORT='6380'
$env:AGENT_TEST_PYTHON='<repo>\.venv\Scripts\python.exe'
$env:ENGINEERING_REPORT_DIR='<abs path>'
Push-Location backend
go test ./internal/apiserver -run 'TestLoginIsRateLimited|TestOutboxRecoversRedisFailureAndLostAcknowledgement|TestEngineeringMixedLoad|TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation|TestChatCancelReleasesConversationAndSettlesLateUsage' -count=1 -v
Pop-Location
```

原始负载样本在 `ENGINEERING_REPORT_DIR/mixed-load.json`，本次不在仓库内提交。

## 真实模型探针（组件级，2026-12-07）

前面的混合负载用 120ms 夹具替代模型；这里直接压本机 Ollama，量真实模型服务的并发表现。**这是模型组件探针，不是端到端 API/Milvus 压测。**

环境：RTX 4060 Laptop 8GB；`qwen3.5:4b`（4.7B，Q4_K_M，3.1GB VRAM，context 4096，llama.cpp runner）；OpenAI 兼容 `/v1/chat/completions`；`temperature=0`、`reasoning_effort=none`、`max_tokens=96`；同一段约 80 词提示；每档 8 个请求，先做一次不计入的 warm-up。脚本：`scripts/model_load_probe.py`。

| 并发 | 成功 | 墙钟 | P50 | P95 | req/s | tok/s |
|---:|---:|---:|---:|---:|---:|---:|
| 1 | 8/8 | 7.415s | 940 ms | 987 ms | 1.08 | 144.8 |
| 4 | 8/8 | 6.901s | 3,284 ms | 3,463 ms | 1.16 | 155.6 |
| 8 | 8/8 | 6.974s | 4,444 ms | 6,972 ms | 1.15 | 154.0 |

结论：

- 并发从 1 到 8，吞吐基本停在 **~1.1 req/s**；模型服务没有随并发线性扩容，p50 从 0.94s 涨到 4.44s，p95 到 6.97s。
- 这意味着 API 层的排队会掩盖模型瓶颈；容量规划不能只看 Worker 并发数，要看模型服务实际并行度、显存和 GPU。
- 对产品：长视频批量处理要限制同时打模型的请求数，并给在线问答留槽；否则 8 路并发下 P95 已接近 7 秒。
- 本次没有错误，但样本小（每档 8 个），只作方向性结论。

边界：单一模型/提示、单机、无 Milvus/ASR、无流式、无生产模型；不能外推为线上吞吐。要得到端到端数字，需要把 API、Worker、Python Agent、模型和 Milvus 一起压，本轮没做。

## 端到端并发评测（2026-12-07）

把评测 Worker 并发从 1 调到 4，用真实 Ollama 跑同一组 10 题 planned 压力集；API、Worker、Python Agent、Milvus 都实际启动，只有模型是本地 `qwen3.5:4b`。

| 配置 | 成功 | accuracy | 排队 P50/P95 | 执行 P50/P95 | tools | tokens |
|---|---|---:|---|---:|---:|---:|
| 1 worker（baseline） | 10/10 | 0.80 | 11408 / 22157 ms | 2128 / 4346 ms | 26 | 7247 |
| 4 workers，`MODEL_MAX_INFLIGHT=4` | 3/10（7 `quota_limited`） | — | 1503 / 2735 ms | 244 / 5262 ms | 24 | 2257 |
| 4 workers，`MODEL_MAX_INFLIGHT=12` | 10/10 | 0.80 | 4689 / 9705 ms | 4418 / 4780 ms | 26 | 7247 |

结论：

- **默认 4 个评测 Worker 超过模型并发上限**：7 题在模型预占阶段收到 `quota_limited`，没有崩溃、没有假成功；资源治理按预期生效，但容量不够。
- 把 `MODEL_MAX_INFLIGHT` 提到 12 后 10/10 成功，accuracy 仍 0.80；执行 P50 从 2.1s 涨到 4.4s，和模型组件探针“吞吐停在 ~1.1 req/s”一致。
- 端到端瓶颈在模型服务，不在 API/Worker 队列。生产要按模型并行度配置 Worker 并发，或者给在线问答留独立槽，不能只加 Worker。
- 单 worker 的排队数字包含实验启动/首个 case 的等待，不适合和 4 worker 的排队绝对值直接比；执行分位数才是模型争用的可比部分。
- 这是评测工作负载，不是聊天 API 的混合负载；10 题样本小，只作方向性结论。

复现：`--eval-concurrency 4 --model-inflight 12`；脚本会自动设置 `EVAL_CONCURRENCY` / `MODEL_MAX_INFLIGHT`。
