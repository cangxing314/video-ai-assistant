# 多 Agent 视频检索与分析工作台：初版架构 v0.1

> 历史草案。经过用户功能选择，当前讨论版本见 [architecture-v0.2.md](architecture-v0.2.md)。本版的技术录屏限定与三个 Agent 分工已被修订。

设计日期：2026-11-11。本文是开发设计，尚未实现或验证性能。

## 1. 定位与范围

第二个求职项目以 Go 后端工程为主，多 Agent 协作为第二亮点，多模态视频作为业务场景。开发时间按一个月规划，前提是能持续投入并使用现成模型服务。工程时间大致分配：后端 65%、Agent 协作 25%、前端与效果展示 10%；这只是规划比例。

已知基础来自此前聊天中对简历和项目的核对：Python、FastAPI、SQLAlchemy、Pydantic、LangGraph、工具调用、RAG/Chroma、SSE、Docker Compose，以及断言、LLM Judge、人工校准和消融评测。Go 属于新增学习内容；不能把课程中出现过的组件直接视作已掌握。

首版选择技术课程/技术演示录屏：素材的字幕与架构图有明确互补关系，方便人工标注与核验。用户可以上传视频、查看处理任务、搜索片段、提出跨模态问题，获得带时间戳和画面引用的回答。

示例问题：“找出讲 Redis 主从复制的部分，对照画面中的架构图，说明口头描述和图示是否一致。”

验收素材建议为 5–10 段、每段不超过 20 分钟的录屏；数量和时长是首轮验证范围，不是系统容量承诺。保存一组单靠字幕无法回答的画面问题。

## 2. 技术栈决定

| 范围 | 首版选择 | 选择理由与边界 |
| --- | --- | --- |
| Go API | Go、Gin、GORM、显式 SQL 迁移 | HTTP、分层、事务、权限和数据建模；复杂检索及条件更新使用参数化 SQL |
| Go 后台处理 | Redis、Asynq | 异步任务、重试和并发控制；业务正确性由数据库约束和状态机承担 |
| 业务与向量存储 | PostgreSQL、pgvector | 元数据和检索索引放在同一数据库；先降低跨存储一致性成本 |
| 文件存储 | S3 协议对象存储 | 保存视频、音频和关键帧；通过 Storage 接口接入现成云服务，开发时允许本地文件适配 |
| 视频处理 | Go 调用 FFmpeg/ffprobe | 提取音频、抽帧、媒体元数据；用参数数组启动子进程并绑定取消上下文 |
| 模型能力 | 现成 ASR、视觉、Embedding 服务 | Go 组织入库处理及检索工具，模型通过供应商适配器接入 |
| Agent 服务 | Python、FastAPI、LangGraph、Pydantic | 复用已有基础，实现协调 Agent、两个专业 Agent、结构化结果和检查点 |
| 服务通信 | HTTP/JSON、内部流式事件 | 用 OpenAPI 与 JSON Schema 描述契约；前端只访问 Go |
| 观测 | Go slog、OpenTelemetry、Prometheus、Jaeger | 关联任务、Agent、工具与模型耗时；OTel 负责采集/传播，后端负责存储展示 |
| 部署 | Docker Compose、Linux、Nginx | 一个代码仓库，Go API/Worker 分进程启动，Python 单服务 |
| 前端 | 轻量 TypeScript 页面、HTML video、SSE | 复用原生前端经验，先完成资产、任务、检索和分析四个视图 |

pgvector 官方支持与 PostgreSQL 全文检索组合，也给出了 RRF 等融合思路。首版先做向量召回与技术关键词匹配，再按验证结果增加全文检索；中文分词需要单独处理，不能假定默认英文配置适用于中文。参考：[pgvector](https://github.com/pgvector/pgvector)。

Asynq 官方提供重试、超时、并发处理和 Worker 崩溃恢复；任务可能重复执行，因此不能把队列去重等同于业务幂等。依赖与镜像版本在开工时锁定。参考：[Asynq](https://github.com/hibiken/asynq)。

## 3. 运行架构

```mermaid
flowchart TB
    UI[前端：素材、任务、检索、分析] --> API[Go API：鉴权、业务接口、SSE]
    UI -->|签名上传与播放| OBJ[对象存储]
    API --> DB[(PostgreSQL + pgvector)]
    API -->|事务写入任务与 Outbox| DB
    RELAY[Go Outbox 投递器] -->|读取待投递事件| DB
    RELAY --> Q[(Redis / Asynq)]
    Q --> INGEST[Go 入库 Worker]
    Q --> RUNNER[Go 分析 Worker]
    INGEST --> FF[FFmpeg / ffprobe]
    INGEST --> MODEL[模型服务：ASR、视觉、Embedding]
    INGEST --> OBJ
    INGEST --> DB
    RUNNER -->|执行 / 恢复、消费事件| PY[Python LangGraph 服务]
    PY --> SUP[协调 Agent]
    SUP --> TXT[字幕分析 Agent]
    SUP --> VIS[视觉分析 Agent]
    TXT --> TOOLS[Go 内部工具接口]
    VIS --> TOOLS
    TOOLS --> DB
    TOOLS --> OBJ
    TOOLS --> MODEL
    PY --> CP[(独立 schema：图检查点)]
    RUNNER -->|保存业务事件与结果| DB
    API -->|读取已保存事件| DB
```

逻辑上一个 Go 后端，部署时拆为 API 与 Worker；代码和数据模型共享。两个 Worker 类型使用不同进程及各自的队列，分别限制视频处理与在线分析并发，避免 FFmpeg 和批量模型请求占满在线资源。首版整体为单机 Compose 部署，不承诺高可用。

### 数据与职责归属

- Go 是用户、权限、视频资产、入库任务、分析运行、证据和最终报告的唯一业务写入方。
- Python 负责分析策略、子 Agent 上下文、推理模型调用及图执行检查点，不直接更新 Go 业务表。
- Python Checkpointer 使用 PostgreSQL 独立 schema 和独立数据库角色；它与 Go 的业务任务状态含义不同。
- Go 决定运行是否可执行、允许访问哪些视频、最大执行时间及调用额度。Python 在这些约束内决定怎样分析。
- Python 工具访问携带绑定 run_id 的服务凭证。Go 根据数据库中的运行授权校验范围，不能信任 Agent 自填的 user_id 或 video_id。
- 浏览器从不持有模型密钥或内部服务凭证；对象下载/播放使用经授权生成的短期签名 URL。

## 4. 链路一：视频可靠入库

```text
申请上传 → 上传对象 → Go 确认对象与归属
  → 数据库事务：版本、阶段任务、Outbox
  → 投递器送入 Asynq
  → 提取音频与关键帧
  → 字幕支路：ASR / 导入字幕
  → 画面支路：关键帧描述 / 画面文字提取
  → 片段组织、Embedding、写索引
  → 校验必需阶段与产物
  → 事务切换 active_version_id
  → 普通检索与 Agent 可访问
```

Go Worker 用小型阶段依赖表推进处理，不额外引入通用工作流平台。画面可按固定间隔抽帧，回答复杂问题时再按需补看邻近帧；这不能保证发现每个短暂事件，评测需记录遗漏。

版本构建期间保留旧 active_version_id。首个版本未完成时不开放检索。失败时保留已有产物，只重跑失败阶段。模型版本、Embedding 维度与分段配置作为版本配置记录；首版只启用一套 Embedding 配置。

字幕片段和关键帧统一使用原视频时间轴，以毫秒记录。原文件、关键帧、文字描述和引用之间必须可追溯。

## 5. 链路二：多 Agent 分析

```text
POST /api/v1/runs → Go 鉴权并固定素材版本与额度
  → 创建 run 与 Outbox → Go 分析 Worker
  → Python 协调 Agent
       ├─ 按需并行委派字幕分析
       └─ 按需并行委派视觉分析
  → 子 Agent 返回结构化证据
  → 协调 Agent 检查时间对齐与证据缺口
  → 有需要时定向补查，最多两轮
  → 合成结论与不确定项
  → Go 校验证据归属并保存结果
  → 前端通过 SSE 观察进度、阅读回答、跳转播放
```

| Agent | 自主决策 | 可用工具 | 返回内容 |
| --- | --- | --- | --- |
| 协调 Agent | 查哪一路、是否并行、是否补查、证据是否足够 | 两个子 Agent、证据查询 | 结论、引用、不确定项 |
| 字幕分析 Agent | 改写查询、扩大上下文窗口、补查相关论述 | 字幕搜索、邻近字幕、片段查询 | 口头论述及时间范围 |
| 视觉分析 Agent | 选择关键帧、查看邻近帧、追加图表核验 | 画面描述搜索、关键帧查询、视觉检查 | 画面发现及帧引用 |

专业 Agent 在一次任务内有独立上下文和受限工具循环，不把整段视频转写全文反复复制给所有角色。首版三个 Agent 放在同一 Python 服务中。协调 Agent 动态委派、独立上下文和并行调用参考 [LangChain Subagents](https://docs.langchain.com/oss/python/langchain/multi-agent/subagents)。

子 Agent 输出使用 Pydantic 校验，建议字段：agent、findings、evidence_ids、video_id、version_id、start_ms、end_ms、uncertainties。证据引用必须对应 Go 返回的真实证据；模型给出的判断与原始字幕/画面事实分别保存。

简单问题仅调用必要 Agent；一个 Agent 失败时允许返回明确标识缺失证据的部分结果。不得在视觉支路失败时声称已完成图文一致性核验。

## 6. 后端重点与故障语义

| 问题 | 具体机制 | 可复现验收 |
| --- | --- | --- |
| 请求重复 | Idempotency-Key 绑定用户、接口与请求摘要，数据库唯一约束 | 相同请求重试返回同一资源；相同 Key 不同内容返回冲突 |
| DB 写成功但入队失败 | 任务与 Outbox 同事务；投递器重试；定期扫描未终结任务补偿 | Redis 暂停后创建任务，恢复后能入队；接受重复投递 |
| 阶段重复或崩溃 | 阶段唯一键、尝试记录、产物确定性命名、提交前状态校验 | 完成的阶段不重复提交产物；失败阶段可继续 |
| 旧结果迟到 | version_id、execution_epoch 条件更新、删除标记 | 删除视频或替换执行尝试后，旧结果不能恢复可见状态 |
| Agent 中断 | LangGraph 持久化检查点；固定 graph_revision；恢复前检查运行状态 | 重启后继续可恢复步骤，并显示新的尝试记录 |
| 重复启动同一图 | Python 按 run_id 持有数据库会话级 advisory lock；拿不到锁则不启动第二份图 | 旧执行尚存活时，新尝试等待或重试，不并行改同一检查点 |
| 用户取消 | Go 持久化 cancel_requested，传播到 Python、HTTP 与 FFmpeg；后续工具入口重新校验 | 停止后续调度，旧执行结果不覆盖取消状态 |
| 分析失控 | 总时长、最大补查轮数、工具/模型调用上限和并发限制 | 超限有明确终态；记录已发生的模型用量 |
| 前端断线 | run_events 持久化业务事件，SSE event id 与 Last-Event-ID | 页面重连可补齐状态与最终结果 |
| 越权读取 | 每个搜索、证据、播放接口校验归属和运行授权 | 第二个用户无法搜索或播放不属于自己的素材 |

advisory lock 必须绑定整个图执行期间的专用数据库连接；连接丢失后旧执行必须停止，Go 仍以 execution_epoch 拒绝旧写入。锁和检查点都不能替代外部副作用的幂等设计。

对模型服务，只能在能力允许时使用请求幂等或结果缓存。请求已被供应商处理但响应丢失时，恢复可能产生重复调用及费用；首版如实记录这种不确定性，不承诺恰好一次推理或绝不重复计费。取消同样不能保证撤销供应商已开始的请求。

业务状态由 Go 管理，LangGraph 检查点管理图内状态；参考 [LangGraph Persistence](https://docs.langchain.com/oss/python/langgraph/persistence)。Redis 负责排队，PostgreSQL 业务记录是任务状态的依据。

run_events 只要求持久化阶段变化、证据发现、错误和最终回答；流式 token 可以临时传输，首版不承诺逐 token 重放。SSE 断开不等同于取消任务。

## 7. 最小数据模型

| 表 | 核心字段/约束 |
| --- | --- |
| users | id、账号、密码哈希、状态 |
| videos | id、owner_id、原对象 key、active_version_id、deleted_at |
| video_versions | id、video_id、状态、处理配置、模型配置 |
| processing_tasks | id、version_id、stage、状态、attempt、execution_epoch；版本与阶段唯一 |
| artifacts | id、version_id、类型、对象 key、校验信息；逻辑产物键唯一 |
| segments | id、version_id、modality、start_ms、end_ms、content、embedding、artifact_id |
| runs | id、owner_id、问题、状态、配置、限额、graph_revision、execution_epoch、取消标记 |
| run_assets | run_id、video_id、version_id；固定本次分析快照 |
| run_steps | id、run_id、Agent/工具、状态、尝试、耗时、错误、用量 |
| run_events | run_id、seq、事件类型、payload；run_id 与 seq 唯一 |
| run_results | run_id、结构化结论、引用、是否部分完成；run_id 唯一 |
| outbox_events | id、事件类型、payload、投递状态、下次重试时间 |
| idempotency_records | owner_id、接口、Key、请求摘要、资源 id；作用域内唯一 |

图检查点由 LangGraph 独立管理，不在这些业务表中重复实现其内部存储格式。对外结果只在 Go 校验后发布。删除立即阻断访问，物理对象清理作为可重试后台任务。

阶段任务建议状态：queued → running → succeeded / retry_wait / failed / cancelled。分析运行增加 cancel_requested 与 partially_succeeded。终态修改和阶段提交使用条件更新，避免并发覆盖。

## 8. 首批接口

| 接口 | 含义 |
| --- | --- |
| POST /api/v1/uploads | 创建限时上传授权 |
| POST /api/v1/videos | 确认上传、创建素材与入库任务；支持 Idempotency-Key |
| GET /api/v1/videos/:id | 查询素材与版本 |
| DELETE /api/v1/videos/:id | 逻辑删除并安排产物清理 |
| GET /api/v1/tasks/:id | 查询处理阶段和失败原因 |
| POST /api/v1/tasks/:id/retry | 重跑允许重试的阶段 |
| POST /api/v1/search | 普通检索，可直接使用 Go 服务 |
| POST /api/v1/runs | 创建分析运行，返回 202 与 run_id |
| GET /api/v1/runs/:id | 查询运行及最终结果 |
| GET /api/v1/runs/:id/events | SSE 观察业务事件 |
| POST /api/v1/runs/:id/cancel | 请求取消 |

内部执行接口由 Go Worker 调用 Python：POST /internal/runs/:id/execute，携带 execution_epoch、素材快照、限额和图版本，返回流式事件；恢复沿用逻辑 run_id，拒绝并发执行同一图。取消使用独立内部接口与协作式检查。Go Worker 将事件落库后由公开 API 推送，前端不依赖 Python 连接。

Python 通过 Go 工具接口访问 search_transcript、search_frames、get_context、inspect_frame 和 get_evidence。首版使用内部 HTTP 工具适配器；需要供其他客户端复用时再提供 MCP 适配层。A2A 在专业 Agent 独立部署并出现互操作需求后评估。

## 9. 评测、观测与验收

资产列表、版本、任务状态、失败重跑构成轻量数据管理模块。评测用版本化 JSONL、脚本和导出的对比报告，先不另建两个独立中台。

复用已有的规则断言、人工校准、LLM Judge 和消融方法。准备约 30 个问题，覆盖字幕、画面、跨模态和证据不足四类，固定素材版本、问题、模型、检索配置及预算，对比单 Agent 与多 Agent。多 Agent 是否更好由正确性、引用支持度、耗时和成本共同决定。

后端故障实验至少覆盖：重复请求、入队失败、Worker 被终止、删除后结果迟到、取消、越权访问及 SSE 重连。为每个场景保存命令、运行记录和数据库断言。

压测分开记录普通搜索、任务接收和端到端分析；说明机器配置、素材量、并发、是否使用真实模型、P50/P95、错误率、排队时间。模拟模型压测与真实模型测试分开报告，首版不预先承诺 QPS。

日志和 trace 串联 request_id、run_id、task_id、execution_epoch、agent、tool；先观测 Go → Python → Go 工具 → 模型调用。OpenTelemetry 不承担遥测数据存储，追踪可导出到 Jaeger，指标由 Prometheus 采集。参考：[OpenTelemetry](https://opentelemetry.io/docs/what-is-opentelemetry/)。

## 10. 四周实现顺序

| 周 | 可交付结果 |
| --- | --- |
| 第 1 周 | Go 基础、Gin/GORM、显式迁移、鉴权与归属、上传确认、任务与 Outbox；跑通视频到一条字幕索引 |
| 第 2 周 | Go 分阶段入库、画面描述与向量检索、版本发布、幂等和崩溃恢复；前端可搜并跳转播放 |
| 第 3 周 | Python 三 Agent、Go 工具接口、检查点、分析运行、取消与 SSE；跑通跨模态问题 |
| 第 4 周 | 故障实验、关键集成测试、单/多 Agent 对照、链路追踪、压测与部署文档 |

Go 从零且限时一个月，这个范围偏紧。若进度不足，优先缩减素材数量、前端装饰、全文检索及重排，保留可靠入库、完整检索、一次真实多 Agent 协作和必要的故障实验。持续集成运行关键 Go 测试、Python 契约验证及构建；不以代码行数衡量完成度。

## 11. 参考与独立工作

- [WeKnora](https://github.com/Tencent/WeKnora)：参考 Go 知识服务的模块组织、资产管理与检索思路；未在本轮部署或审计其源码。
- [黑马课程](https://www.bilibili.com/video/BV1M3Ws6LEVr)：根据此前核对的目录，按需参考后端分层、RAG、子图和流式交互；本轮未逐节观看。
- [LangChain Subagents](https://docs.langchain.com/oss/python/langchain/multi-agent/subagents)：专业分工、上下文隔离与协调模式。
- [LangGraph Persistence](https://docs.langchain.com/oss/python/langgraph/persistence)：图状态持久化和恢复。
- [Asynq](https://github.com/hibiken/asynq)、[pgvector](https://github.com/pgvector/pgvector)、[OpenTelemetry](https://opentelemetry.io/docs/what-is-opentelemetry/)：组件能力边界。

本项目拟独立完成的重点是视频业务建模、可靠阶段处理、版本发布、Go/Python 执行边界、证据契约、多 Agent 分工及相应验证。最终项目说明中区分复用、参考与独立实现，并以实际完成情况描述能力。
