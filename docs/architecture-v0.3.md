# 通用视频 AI 助手：首版架构 v0.3

> 历史版本。2026-11-16 根据学习笔记、优秀后端参考及微调讨论优化为 [v0.4](architecture-v0.4.md)。当前实施设计以 v0.4 为准，本文保留旧版设计与取舍记录。

日期：2026-11-11。状态：首版架构已收敛，开工准备与基础设施兼容性检查已完成；执行记录保存在本地准备材料中。应用业务和性能验收尚待实施。本文替代 v0.1、v0.2 的当前实施方案；历史稿保留讨论记录。

## 1. 目标与已确认范围

第一重点是后端工程，第二重点是多 Agent 协作。使用 Go + Python，Python 主要负责 Agent；Go 负责业务、数据处理、检索与可靠执行。开发周期按一个月首版规划，Go 属于新学习内容，复用已有 Python/FastAPI、LangGraph、RAG、SSE、Docker 和评测经验。

用户已确认：

- 通用视频助手，不绑定课程、企业培训、访谈或游戏等单一主题。
- 首版上传视频/字幕文件；平台分享链接后续扩展。
- 基础自动处理：字幕导入/转写、基础检索准备、摘要/重点、章节/时间戳。
- 结果页按需处理：当前视频连续追问、深入画面分析、图文知识笔记。
- 笔记支持基础文字编辑、手动保存、Markdown 导出。
- 跨视频只做个人素材库基础检索，返回视频与片段；不进行多视频合并问答。
- 数据库存储选择 MySQL + Milvus，接受跨存储一致性的额外工作量。
- 数据管理、评测管理均为带基础页面的系统内置模块。
- 后端重点为可靠任务、数据一致性、并发控制与资源治理。

多 Agent 以此前讨论的协调、内容研究、视觉、知识整理四角色方案展开。模型优先使用现成 API。下文的具体框架、运行参数和表结构是基于上述决定的实施设计，不等于已验证的组件兼容性或容量承诺。

## 2. 首版功能与页面

| 模块 | 用户可见功能 | 完成标准 |
| --- | --- | --- |
| 素材管理 | 上传、列表、处理状态、删除 | 支持资源归属校验、失败原因、重试/取消；候选格式 MP4、SRT、VTT |
| 视频结果页 | 播放、自动摘要、重点、章节跳转 | 引用可定位到真实素材与时间范围，各产物分别显示状态 |
| 当前视频问答 | 连续追问、查看依据、取消回答 | 限定当前视频及处理版本，支持刷新后查看历史与最终结果 |
| 视觉分析 | 按需检查画面、图表或操作，引用截图 | 无视频时不可生成画面证据；明确实际查看范围 |
| 图文笔记 | 生成、编辑标题/正文、手动保存、导出 | 保存时防止旧编辑覆盖；重新生成不覆盖用户修改的笔记 |
| 素材库搜索 | 跨视频检索、片段列表、跳转播放 | 只返回有权访问且索引可用的片段，不生成跨视频综合答案 |
| 数据管理 | 来源/产物、处理版本、索引状态、重跑与发布 | 可以解释每个结果来自哪个文件、版本、处理配置 |
| 评测管理 | JSONL 用例集导入、实验创建、结果对比、报告导出 | 固定素材/配置快照，保留逐例记录，支持重试/取消 |

页面集中在素材列表/导入、视频结果页、数据与任务页、评测集页、实验列表/创建页、实验详情/对比页。任务详情作为共享视图复用，不额外建设大型管理后台。

字幕文件允许独立导入，提供文本总结、章节和问答；播放和截图需要关联原视频。用户提供的字幕需校验时间范围，不能因为有字幕就认为音画已对齐。

候选开发验收参数：MP4 单文件不超过 30 分钟/500 MB，5–10 个样例视频，评测集约 30 条用例。它们是待样例测试后调整的初始约束，不是产品容量上限承诺。涵盖教程、访谈、科普、测评等类型，并包含必须看画面才能回答的题目。

## 3. 技术栈与运行拓扑

| 范围 | 首版设计 | 职责 |
| --- | --- | --- |
| Go 业务服务 | Go、Gin、GORM、显式 SQL 迁移 | API、数据模型、事务、权限、任务与产物管理；复杂查询使用参数化 SQL |
| 关系数据库 | MySQL / InnoDB | 业务事实、权限、素材版本、处理任务、片段元数据、笔记、评测、Outbox |
| 向量库 | Milvus 单机部署或现成兼容服务 | 可重建的片段向量与必要过滤字段 |
| 队列 | Redis、Asynq | 阶段任务分发、有限重试、超时、独立并发上限 |
| Agent | Python、FastAPI、LangGraph、Pydantic | 策略、专业分工、结构化证据、图状态与恢复 |
| 图检查点 | langgraph-checkpoint-redis | 复用 Redis 类型基础设施，避免为了检查点再加入 PostgreSQL |
| 媒体与存储 | FFmpeg/ffprobe、S3 协议对象存储 | 原文件、音频、关键帧、导出包；开发可用本地存储适配 |
| 模型 | ASR、视觉、Embedding、文本生成 API | Go 调用数据处理/检索模型；Python 调用 Agent 推理模型 |
| 前端 | 轻量 TypeScript 页面、HTML video、SSE | 复用原生前端经验，完成表单、列表、播放器、编辑与结果展示 |
| 观测部署 | slog、OpenTelemetry、Prometheus、Jaeger、Docker Compose、Nginx | 日志、追踪、指标、单机部署 |

准备阶段已记录Go/Python依赖、工具哈希与镜像摘要。Redis Saver依赖RedisJSON/RediSearch；本地已显式加载模块并通过RedisSaver和Asynq实际烟测。Redis启用持久化、使用noeviction，并隔离队列和检查点键空间；首版不把同一实例作为可随意淘汰的普通缓存池。资源或运维要求上升后可分实例。

Redis 检查点不代替 MySQL 中的业务记录。运行中不让必要检查点因短 TTL 消失；终态后按保留策略清理。恢复能力以实际故障实验为准，单机首版不承诺高可用或零数据丢失。

```mermaid
flowchart TB
    UI[前端：视频助手 / 数据管理 / 评测管理] --> API[Go API]
    UI -->|授权上传与播放| OBJ[对象存储]
    API --> MYSQL[(MySQL：业务与版本)]
    API --> SEARCH[Go 检索与证据接口]
    SEARCH --> MYSQL
    SEARCH --> MILVUS[(Milvus：已发布向量索引)]
    SEARCH --> OBJ
    RELAY[Go Outbox 投递与补偿] --> MYSQL
    RELAY --> REDIS[(Redis / Asynq)]
    REDIS --> MEDIA[Go 媒体与索引 Worker]
    REDIS --> RUN[Go 交互分析 Worker]
    REDIS --> EVAL[Go 评测 Worker]
    MEDIA --> FF[FFmpeg / 数据处理模型 API]
    MEDIA --> OBJ
    MEDIA --> MYSQL
    MEDIA --> MILVUS
    RUN --> PY[Python FastAPI / LangGraph]
    EVAL --> PY
    PY --> TOOL[Go 内部工具与额度接口]
    TOOL --> SEARCH
    TOOL --> FF
    PY --> CP[(Redis：图检查点)]
    PY --> LLM[Agent 推理模型 API]
    RUN -->|保存事件和结果| MYSQL
    EVAL -->|保存逐例结果和分数| MYSQL
    API -->|SSE：已保存业务事件| UI
```

一个代码仓库。Go API 与三类 Worker 是同一代码库的不同启动入口；Python 为一个服务，四个 Agent 不分别拆部署。入库、交互分析、离线评测使用独立队列与独立 Worker 并发额度，避免仅靠队列权重导致同一资源池被长任务占满。

## 4. 职责与授权边界

Go 是业务数据的唯一写入方，负责业务状态、版本发布、用户额度、工具授权、取消及结果校验。Python 决定怎么分析、委派、补查和组织知识；只通过 Go 工具获取业务素材，不直接修改 Go 业务表。

Go 为每次分析下发 run_id、execution_epoch、素材/索引快照、调用/时间限额与内部凭证。Go 工具从业务记录校验范围，不信任模型自填 owner_id 或任意 video_id。首次模型调用前与每次后续调用前均检查运行状态和剩余额度；Python 通过受限额度接口预占调用次数，结束后上报实际用量。供应商响应不含精确计费数据时注明估算，不把估算当实际账单。

模型凭证仅在服务端配置，前端使用短期授权文件访问。搜索命中后仍回 MySQL 校验权限、删除状态和版本，Milvus 返回数据不能直接成为对外授权依据。

## 5. 自动基础处理与按需增强

```text
上传确认
  → MySQL 事务：素材/处理版本、阶段任务、Outbox
  → Go 投递 Asynq
  → 文件/媒体校验
  → 导入字幕或提取音频并转写
  → 片段组织、保存元数据与可复用 Embedding 产物
  → 构建 Milvus 字幕索引、验证可检索、发布
  → 文本问答与基础搜索可用
  → 自动生成摘要/重点与章节
```

摘要与章节是独立产物：其中一个失败可以单独重试，不撤销已完成的索引。自动总结由 Go 创建 summary 类型运行，Python 的内容/整理逻辑处理；固定媒体依赖由 Go 调度，不交给模型决定。

初期 Go 可准备少量关键帧与时间信息，深入视觉理解在结果页操作或明确的画面问题触发后执行；抽帧间隔、场景变化策略与帧数预算通过样例验证。基础摘要以已取得的证据为准，不能因用户上传了视频就声称已理解所有画面。

```text
用户请求图文笔记 / 深入画面分析
  → Go 创建独立 run，绑定当前素材与输入配置
  → 复用字幕、片段、Embedding、关键帧
  → 缺失时补取相关画面并调用视觉服务
  → Python 协作、检查引用、必要时补查
  → Go 校验与保存结构化结果
```

全视频“找某种画面”的请求，需要先生成相应视觉描述/索引后检索；只检查少数候选帧时需显示实际范围。无语音且无字幕的视频，标记文本链路不可用，并允许用户在结果页请求视觉分析生成基于画面的结果；不把空转写变成虚构摘要。

## 6. MySQL 与 Milvus 的一致性主线

### 数据角色与标识

MySQL 保存不可变的 video_version、segment 和产物清单；Milvus 存储向量与 segment_id、owner_id、video_version_id、index_build_id、modality 等过滤字段。原文件、字幕修订或分段规则变化产生新素材处理版本；视觉增强可以为同一素材版本创建独立的视觉索引构建，不让已有文本会话被强制换源。

Embedding 模型、维度、距离度量属于索引配置；首版固定一套模型维度，字幕和视觉描述可都使用文本向量。该实现属于“利用视觉描述的多模态输入检索”，不宣称已实现原生图文联合 Embedding 或精细视频时序理解。

### 可靠发布

1. MySQL 事务写入阶段任务和 Outbox，投递器将任务送入 Redis；失败持续重试，定期扫描未终结任务做补偿。
2. Worker 取得执行权，生成独立 index_build_id，按稳定主键批量写入 Milvus。相同尝试的重复消息幂等处理；重新取得执行权的新尝试使用新构建空间，避免旧进程迟到写入污染将发布的构建。
3. 验证预期片段主键、数量、配置，以及读取/检索可见性。发布检查使用合适的 Milvus 读取一致性，初版优先用强一致方式核验；仅收到写入成功响应不足以发布。
4. 验证通过后，Go 在 MySQL 条件更新发布相应模态的 active_index_build_id；新素材版本满足必需阶段后才能成为 active_version_id。
5. 检索按 MySQL 中可见版本/构建过滤，再回表验证命中。若回表过滤导致候选不足，有限补取或返回较少结果，不放宽权限/版本限制。

新版本构建期间旧版本继续服务；首次入库未发布时显示处理中。物理构建在发布后视为不可变，旧尝试不能把状态改回可见。旧索引清理需考虑仍被会话或评测快照引用的版本，不能立即删除所有非最新版本。

删除在 MySQL 立即标记并阻断检索/播放，再异步清理 Milvus、对象和派生产物。清理失败可重试；用户删除优先于历史实验引用，相关结果显示来源不可用。

这是“业务数据库权威状态＋异步构建＋校验发布＋补偿”的设计，不是跨库原子事务。Milvus 自身读取一致性不能替代 MySQL 与 Milvus 的同步机制。

## 7. 四角色 Multi-Agent 协作

协作模式为 Supervisor，使用 LangGraph 实现专业子图、按需并行、结果汇合、结构化证据和有限补查。首版最多两轮补查，调用次数/总时长由 Go 配置控制；具体数值通过测试调整。

| 角色 | 决策与工具 | 产出 |
| --- | --- | --- |
| 协调 Agent | 理解总结/问答/笔记目标；按需委派内容与视觉任务，检查缺口 | 分工、补查决策、最终回答路由 |
| 内容研究 Agent | 查询字幕/片段，改写检索词，扩大上下文，核对原话 | 口头内容发现、时间范围、引用、不确定项 |
| 视觉 Agent | 选择相关帧，补看相邻帧，调用 Go 视觉检查工具 | 图表/画面/操作发现、帧引用、实际检查范围 |
| 知识整理 Agent | 提炼重点、组织章节或笔记，合并重复，选取证据和截图；缺材料时申请补查 | 摘要、结构化知识笔记、证据引用 |

每个专业角色有独立上下文和受限工具循环。结构化输出用 Pydantic 校验：发现、video_version_id、segment/artifact 引用、时间范围、uncertainties。Go 校验引用真实且可访问；格式排版与导出是普通程序节点。

简单总结可直接进入内容/整理路径。需要综合声音与画面的提问，可并行委派两个专业角色；笔记可在证据齐备后交给整理角色。角色数量不代表每次调用次数，评测要验证分工的实际收益。

## 8. 问答、笔记与恢复

### 当前视频会话

Go 保存会话和消息，每个会话绑定 owner_id、video_id、video_version_id，按需要固定索引快照。同一会话问答串行，不同会话受控并行。每轮问题创建独立 run，保存近期消息和必要上下文摘要，由 Python 在当前范围内分析。“刚才第二个方法”等追问利用会话上下文，播放时间只在用户明确指向当前画面时作为线索。

搜索工具、取帧和引用都限于该视频。跨视频基础搜索在独立入口完成，点击结果进入对应视频自己的会话。缺少依据时说明未找到/无法核验，不自动拼入其他视频或联网来源。

新处理版本发布不静默改变旧会话的来源；使用新版创建新会话。历史引用展示版本，源文件删除后阻断相关访问。

### 笔记

Go 保存生成内容来源、用户编辑稿、引用与 revision。基础 Markdown 编辑/预览和手动保存不触发推理。保存使用 revision 条件更新，冲突时要求加载新内容或保留当前改动，避免覆盖。重新生成创建新的产物，不覆盖手工笔记。

Markdown 导出默认采用 note.md + assets/ 图片的 ZIP，避免依赖短期签名图片链接；时间戳指向应用中仍需授权的视频页面。预览使用受限 Markdown 渲染；人工增加的内容不会自动标成已经原视频核实。

### 图检查点与任务恢复

MySQL 业务任务状态与 Redis 图检查点分别负责运行生命周期和图内执行位置。逻辑 run_id 关联检查点，graph_revision 固定图结构；执行尝试使用递增 execution_epoch，Go 拒绝旧尝试的事件、结果和工具调用。

Python 使用 MySQL 会话级命名锁串行化同一 run 的图执行：专用连接获取锁，图结束后 finally 释放。Python 不读写业务表，锁连接使用独立受限账号。连接断开需触发停止；检查点提交也校验有效执行尝试，避免旧图在恢复后继续改状态。锁释放或确认旧执行退出前，不启动第二份相同图。该机制需要实际兼容性与故障验证。

用户取消先由 Go 持久化，再传播到 Python、HTTP 请求和 FFmpeg。供应商已接受的请求未必能撤销；响应丢失后的重试也可能重复调用/计费。已完成阶段与缓存结果尽量复用，不能承诺恰好一次推理。

run_events 持久化阶段、证据、错误与最终结果，以 run_id + seq 唯一；前端 SSE 重连可补读这些事件。流式 token 可临时传输，不承诺逐 token 重放。关闭页面不等于取消后台运行。

## 9. 数据管理与评测管理

### 数据管理内置模块

资产目录关联原视频、字幕、音频、关键帧、片段、索引与生成产物。提供版本状态、构建进度、失败原因、重跑与发布记录。处理配置与模型标识保留在版本/构建中。首版不建设通用 ETL、数据仓库或跨产品治理平台。

### 离线评测内置模块

```text
导入 JSONL 用例集，校验并形成不可变数据集版本
  → 创建实验，固定素材、索引、模型、提示词、图和检索配置
  → Go 为每例创建任务并进入独立评测队列
  → Python 复用实际 Agent 路径执行，并调用评分器
  → Go 保存逐例输出、证据、分数、用量与失败阶段
  → 实验详情/对照页，导出 CSV/JSON 报告
```

从约 30 条人工核验用例开始，覆盖自动总结、章节定位、当前视频问答、视觉证据、知识笔记、证据不足。

| 评测内容 | 评价方式 |
| --- | --- |
| 引用存在、权限范围、时间是否合法 | 程序断言 |
| 检索是否命中标注片段 | Recall@K；固定相关片段集合 |
| 时间定位是否正确 | 标注区间、预先约定的容差/区间重叠规则 |
| 回答与笔记是否准确、有证据支持 | 人工核验＋经校准的模型辅助评分 |
| 多 Agent 是否有收益 | 固定条件对比单/多 Agent，并记录耗时、用量与费用 |
| 视觉是否带来增量 | 仅字幕与加入视觉对照，包含必须看画面的题目 |

规则、模型评分和人工校准分别保存。取消/超时样例在报告中单独列出，不从成功率分母中悄悄删除。失败样例重试产生尝试记录，避免覆盖原始故障。

实验同时固定 dataset_version、素材/索引快照、model_config、prompt_revision、graph_revision、retrieval_config 与 scorer_revision。供应商模型可能存在不确定性，记录请求时点与可获取的模型标识。固定调参用例与保留验证用例，避免只对训练式调试样例报效果。

在线核验 Agent 与离线评测是不同能力。首版保留四角色即可建设上述评测模块。

## 10. 主要数据表与约束

| 表/表组 | 关键字段与约束 |
| --- | --- |
| users | id、账号、密码哈希、状态 |
| videos / video_versions | owner_id、原对象、active_version_id、删除标记；不可变版本与处理配置 |
| artifacts / segments | version_id、类型、对象 key/内容、原视频时间、稳定 ID、来源关联 |
| index_builds | version_id、modality、build_id、attempt/epoch、配置、manifest、状态、发布指针 |
| processing_tasks / task_attempts | 阶段、依赖、状态、attempt、execution_epoch；逻辑阶段唯一、尝试单独记录 |
| outbox_events / idempotency_records | 待投递事件；用户/接口/Key 唯一，绑定请求摘要和资源 |
| conversations / messages | 用户、视频/版本、状态、消息顺序、角色、关联 run；会话顺序约束 |
| runs / run_steps / run_events | 类型、输入快照、限额、状态、epoch；run_id + seq 事件唯一 |
| generated_outputs / notes | 生成结构化内容与来源；笔记正文、引用、revision、更新时间 |
| eval_datasets / eval_dataset_versions / eval_cases | 所有者、不可变版本、输入、参考证据、标签、评分条件 |
| eval_experiments / eval_results / eval_scores | 固定配置、逐例 run、尝试、输出、分数、人工记录、错误/用量 |

索引围绕 owner_id + 更新时间、video_id + version、task status + next_retry_at、run_id + seq、experiment_id + case_id 等查询建立。分页、EXPLAIN、事务隔离、唯一冲突和条件更新均通过真实数据与并发场景验证，不只使用 ORM 默认行为。

## 11. 首批接口与代码目录

| 接口 | 作用 |
| --- | --- |
| POST /api/v1/uploads；POST /api/v1/videos | 授权上传、确认素材并创建基础任务 |
| GET /api/v1/videos；GET/DELETE /api/v1/videos/:id | 素材查询、详情与逻辑删除 |
| GET /api/v1/videos/:id/versions | 处理版本、索引构建和产物状态 |
| GET /api/v1/tasks/:id；POST /api/v1/tasks/:id/retry | 阶段状态与允许的重试 |
| POST /api/v1/videos/:id/conversations | 创建当前视频会话 |
| POST /api/v1/conversations/:id/messages | 提问并创建 run，返回 202 |
| POST /api/v1/videos/:id/analyses | 按需视觉分析/笔记运行 |
| GET /api/v1/runs/:id；GET /api/v1/runs/:id/events；POST /api/v1/runs/:id/cancel | 运行查询、SSE、取消 |
| POST /api/v1/search | 当前用户素材库基础搜索 |
| GET/PATCH /api/v1/notes/:id；GET /api/v1/notes/:id/export | 笔记读取、条件保存、导出 |
| POST /api/v1/eval/datasets/import | JSONL 校验与数据集版本导入 |
| POST/GET /api/v1/eval/experiments | 创建/列出实验 |
| GET /api/v1/eval/experiments/:id；GET /api/v1/eval/compare | 逐例结果与可比较实验对照 |
| POST /api/v1/eval/experiments/:id/cancel；GET /api/v1/eval/experiments/:id/export | 取消与报告导出 |

内部通信采用 HTTP/JSON 与流式事件。Go Worker 调用 Python 的 execute/resume 接口，携带 run、epoch、固定配置和授权；Python 调用 Go 的字幕搜索、上下文、取帧、视觉检查、原证据与额度接口。OpenAPI/JSON Schema 固定契约，所有业务状态由 Go 校验落库。

```text
backend/
  cmd/api/                 # Go API
  cmd/worker/              # 按 ingest / interactive / eval 模式启动
  internal/auth/ assets/ ingest/ search/ runs/ notes/ evaluation/
  internal/queue/ outbox/ storage/ modelclient/ observability/
  migrations/
agent-service/
  app/api/ graphs/ agents/ tools/ schemas/ evaluation/
web/
deploy/
evaluation/                # 用例规范、样例、实验配置与报告
docs/
```

## 12. 必须保留的验收证据

1. 相同幂等请求重复提交只创建一个逻辑资源；相同 Key 不同请求内容返回冲突。
2. 队列不可用时任务仍在 MySQL；恢复后可投递，重复消息不重复提交业务产物。
3. Worker 中断、Milvus 写入失败时可以恢复/补偿；已发布版本继续查询，新版本未验证前不可见。
4. 删除素材、取消任务、旧尝试迟到后，旧结果不能重新发布或恢复访问。
5. 跨用户搜索、证据、播放、笔记和评测均经过授权检查；视频会话不混入其他视频。
6. SSE 重连可恢复阶段与最终结果；笔记并发保存冲突可见；Markdown 截图导出不依赖临时链接。
7. 固定用例的单/多 Agent、仅字幕/加入视觉对照，保留逐例数据、评分标准和失败原因。
8. 在线与离线任务同时执行时，验证各自并发额度及排队行为；报告接口 P50/P95、错误率、队列等待和模型耗时。

压测分离普通搜索、任务接收与端到端模型分析。写清机器、素材量、并发、是否真实模型；模拟模型结果不能作为真实分析吞吐。观测串联 Go → Python → Go 工具 → 外部模型，OpenTelemetry 采集传播，Jaeger/Prometheus 存储展示。

## 13. 一个月实现顺序

| 周 | 交付目标 | 退出条件 |
| --- | --- | --- |
| 第 1 周 | Go/Gin/GORM、MySQL 迁移、鉴权、上传、Outbox/Asynq；Milvus 与 Redis 检查点兼容性冒烟 | 一个文件完成字幕片段入库、向量构建与检索；队列失败可恢复 |
| 第 2 周 | 阶段恢复、索引校验发布、版本/删除、自动摘要章节、基础页面、当前视频问答 | 正常链路可演示，重复任务与 Milvus 故障有验证记录 |
| 第 3 周 | 四角色协作、按需视觉/笔记、编辑/导出、SSE/取消、数据管理页面 | 一段含画面证据的完整分析；同会话隔离、取消和结果恢复可验证 |
| 第 4 周 | 评测集导入、实验任务/对照/导出、故障测试、观测、压测、部署文档 | 用例与配置固定，可复现实验和主要故障演示 |

评测数据与测试脚手架从第一周开始积累，第四周主要完成管理流程与报告；不能等全部功能完成后才设计评价标准。

范围对 Go 从零而言仍然偏紧。进度不足时先缩减样例数量、界面装饰、笔记模板和视觉覆盖范围，保留已经确认的核心功能、两个内置模块的基本流程与可靠性验收；功能尚未完成时如实标记。复杂时序分析、平台链接、团队协同、独立核验 Agent、A2A、多套 Agent 框架、通用数据/评测平台后续扩展。

## 14. 参考边界与待实施验证

- [BibiGPT 更新日志](https://bibigpt.co/zh/updates)、[Notta AI Notes](https://support.notta.ai/hc/en-us/articles/15451756393243-Generate-AI-Notes-with-templates)：参考基础结果与后续产物的产品流程，不据此推断其私有后端。
- [Asynq](https://github.com/hibiken/asynq)：任务重试、超时、恢复；业务幂等仍自行实现。
- [Milvus 一致性](https://milvus.io/docs/consistency.md)：读取可见性；不代替跨存储发布与补偿。
- [LangChain Subagents](https://docs.langchain.com/oss/python/langchain/multi-agent/subagents)、[LangGraph Persistence](https://docs.langchain.com/oss/python/langgraph/persistence)：协作和检查点。
- [Redis LangGraph 集成](https://github.com/redis-developer/langgraph-redis)：检查点实现、模块依赖和保留策略；本地已完成检查点基础读写，完整图恢复仍需业务故障验收。
- [MySQL 锁函数](https://dev.mysql.com/doc/refman/8.4/en/locking-functions.html)：单 MySQL 实例中会话锁的语义，锁连接生命周期需实际验证。
- [LangSmith 评测概念](https://docs.langchain.com/langsmith/evaluation-concepts)：数据集、实验、规则/人工/模型评分方法；可参考方法，不要求把业务评测交给该 SaaS。

待实施验证：具体模型供应商、价格/预算、ASR 时间戳精度、视觉抽样效果、视频规格、Milvus 部署资源、Redis/Asynq/Checkpointer 兼容组合，以及故障恢复正确性。以上属于开工后的配置与验证工作，不重新打开已确认的产品与数据库路线。
