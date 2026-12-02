# 数据模型与一致性规则

Go 迁移命令按编号应用增量。当前已包含初始结构、合集与导入、任务调度、文字稿摘要、[补选](../backend/migrations/000005_processing_option_additions.up.sql)、[模型用量](../backend/migrations/000006_model_usage.up.sql)和[素材工作区](../backend/migrations/000007_video_workspace.up.sql)。已有 Compose 准备库登记 000001 后应用后续增量。命令和验证入口见 [Go 后端](../backend/README.md)。

产品范围以 [v0.5](architecture-v0.5.md) 为准，一致性规则沿用 [v0.4](architecture-v0.4.md)。已执行的初始化迁移作为基线，新增实体使用后续迁移。

## 事实归属

- MySQL：用户、权限、原文件归属、素材/处理版本、片段元数据、任务、会话、笔记、评测、发布指针。
- Milvus：可重建向量及过滤字段，不独立决定访问权限。
- 对象存储：视频、字幕、音频、关键帧、Embedding快照、导出文件。Milvus内部桶与业务桶分开。
- Redis：队列、执行控制与图检查点。必要状态持久化，MySQL可扫描补投未完成任务。

## 关系

用户 → 视频 → 不可变处理版本 → 片段/产物/索引构建。版本+模态在index_publications中指向已核验构建。视频active_version_id指向对用户可见版本。

用户 → 当前视频会话 → 消息 → run → steps/events/outputs → 可编辑note。评测集 → 不可变用例版本 → experiment → 逐例run/result → 多种score。

单视频会话以 `conversations` 的 `owner_id`、`video_id` 和 `version_id` 保存范围。创建事务核对当前素材版本，并同时保存会话和幂等记录。素材活动版本变化时，已有会话继续引用保存的版本。读取时回查素材归属、删除状态及版本与素材的关联。

合集会话在 `conversations` 保存合集与修订号，`conversation_collection_members` 保存成员加入记录的 ID、素材版本和原位置。重排保留成员加入记录的 ID，移出后重新加入会获得新的 ID。读取旧快照时按原加入记录复查成员资格，并检查素材归属和删除状态。

Go 从同一个 MySQL 读快照生成问答检索清单。清单保留会话范围、固定素材版本和成员原顺序，合集成员同时记录加入记录的 ID。已就绪成员记录字幕索引的构建 ID 和发布修订号，未就绪成员的索引引用为空。合集修订、成员权限或固定版本相对当前范围发生变化时，生成新清单前需刷新合集会话。

Go 准备问答轮次时，将问题、联网开关和检索清单写入 `runs.input_snapshot`，把检索预算写入 `runs.limits`，并在同一事务中设置会话的 `active_run_id` 和幂等记录。单视频轮次在 `runs.version_id` 保存固定版本，合集轮次从清单取得各成员版本。检索从轮次重新加载清单和预算。原字幕和原帧回查从清单解析素材身份，并在同一读快照中复查当前权限。

图文笔记的 `video_illustrated_notes` 继续保存结构化生成基线。`notes` 按基线 ID 保存用户标题和章节 Markdown，修订号由保存、应用提案或首次加入某轮问答推进。`note_proposals` 保存目标章节、基准修订、原文范围、替换内容和应用修订。模型提案经 `runs` 和 `run_attempts` 使用统一用量账本。`note_answer_attachments` 按笔记和问答轮次保存原问题及带来源的答案快照。

问答准备事务写入用户消息。Go 从持久化队列领取轮次并设置短期租约，领取与记录代次事件同事务。过期租约可重新领取，迟到结果须通过当前代次与租约校验。结束事务写入 `generated_outputs`、助手消息和终态事件，并释放会话活动指针。读取历史回答时复查字幕和原帧来源，防止缓存绕过撤权。

按清单检索字幕时，Go 以其中的素材版本和构建 ID 查询指定成员。发布新构建后，仍获授权的清单可继续使用保留的原构建。向量搜索前复查账号、素材与成员权限，搜索后在同一个 MySQL 快照中再次复查权限、构建和原字幕片段。移出后重新加入的素材使用新的成员加入记录，旧清单的检索随即失效。返回的命中带有素材、版本和构建身份。

检索整个会话范围时，Go 按清单顺序查询，调用方给出尝试成员数和每个成员的命中上限。每个可访问成员带有素材标题、版本和检索状态。已检索成员可以有零条命中，缺少版本、缺少发布索引、索引不可用和因预算跳过均有各自的状态。所有成员的命中都在向量查询完成后从同一个 MySQL 读快照核验，失去访问权限的成员只计入不可访问数量。

`run_attempts` 保存执行代次、状态和已接受的 Redis 检查点摘要。`run_web_searches` 按尝试记录查询和状态。`web_sources` 按 `(run_id, id)` 保存 URL、标题、片段、代次和 UTC 抓取时间，新记录在所属尝试发布结果后可读。历史回查使用保存片段，并复查轮次、会话和当前范围权限。合集任一快照成员撤权时阻断该轮的网页引用。

处理任务和问答共享 `model_call_reservations` 和 `usage_events`。问答预占关联轮次、尝试和步骤，额度按全局、用户和轮次检查。原预占的用量可在轮次结束后结算。

active_version_id、active_run_id等环状指针避免循环外键，由Go事务检查目标归属/版本并条件更新。外键无法证明video/version/owner跨行对应关系，Go仍必须在同一事务校验，不能只依赖“ID存在”。

## 必须实现的约束

1. 请求幂等唯一：owner+接口scope+Key，绑定请求hash。
2. 逻辑阶段唯一：version+stage+配置hash，重试产生attempt，不能重复造同一业务阶段。
3. 索引构建与执行尝试隔离；发布指针只切换到已验证且属于当前版本/模态的build。
4. 片段时间start>=0、end>start，写入时另检查end<=源时长。
5. 消息seq、运行事件seq在父资源事务中分配；唯一索引提供最终约束。
6. 笔记保存`WHERE id=? AND owner_id=? AND revision=?`，成功后revision+1。
7. 评测case属于实验冻结的数据集版本；SQL中FK不能替代该跨表校验。

## 发布与删除

任务与Outbox同事务写入；Worker产出不可变manifest、Embedding快照与buildID，Milvus写入并核验读取可见性后，MySQL条件发布。MySQL与Milvus之间没有跨库原子事务。

检索带owner/version/build过滤，再回MySQL校验命中片段。如果返回不足，有限补取或返回较少结果。旧构建保留到没有会话、运行或实验引用后清理；用户删除优先，立即阻断访问，再异步清理物理数据。

`transcript_summaries` 保存简短的模型正文及其来源信息。`version_id` 和 `input_key` 组合唯一。同一版本和输入键复用已保存的结果，文字稿或模型配置变更形成新记录。读取或写入前核对当前有效用户、素材归属和文字稿，模型请求在事务外执行。

`version_processing_options` 以版本和选项为主键，和原确认快照合并成当前阶段计划。`model_call_reservations` 以任务尝试 ID 作为本地模型调用 ID。`usage_events` 每个预占、状态最多记一条事件。预占、过期和结算事务由同一个额度锁串行化，单次 HTTP 请求在事务外执行。

`video_chapter_outlines` 按素材版本保存章节、生成器版本和原字幕引用。章节与任务终态一起提交，文字稿片段的 ID 仍由字幕入库决定。`video_progress_heads` 串行分配同一素材版本的序号，`video_progress_events` 按该序号保存任务状态和补选变化。状态与进度事件同事务提交，重连从 MySQL 按序读取。

`video_frames` 保存素材版本、实际帧时间、尺寸和 JPEG 内容摘要，同版本同帧时间唯一。JPEG 在本地存储的 `frames/` 下按内容摘要原子发布，图片接口通过帧记录检查当前授权。

`video_chapter_selections` 保存同版本章节到原帧的关联、略过原因和选图算法版本。逻辑引用在有执行权的任务事务中发布。图片可在事务前按内容摘要准备，重试可复用同一份 JPEG。

`video_frame_analyses` 保存原始帧引用、操作类型、输入键及模型结果，绑定独立处理任务和用量记录。同一截图的 OCR 与画面解释分别提交，并沿用该帧的原视频时间。

`video_illustrated_notes` 保存版本化生成基线和修订号。端点返回结构化章节与稳定内容块。生成事务按素材版本回查证据，确认每条字幕和原帧的身份与时间后发布。

## 合集、导入与固定源文件

- 创建批次时锁定合集行，从 next_position 按请求顺序预留一段位置。确认项使用 first_position + ordinal − 1，将后完成的项放回原顺序。重排只使用已出现成员的位置，保留未完成项的位置。取消或失败留下的空位可略过。批次计数从逐项明细计算。
- 本地存储把已验证的临时对象原子发布到独立路径。确认前重新读取校验大小、SHA-256 与媒体信息，再用硬链接给同一不可覆盖的文件建立固定源路径。临时签名仅授予临时对象写入权。数据库提交失败时，重试可复用该上传 ID 对应的固定路径。
- 在同一个事务中锁定上传和导入项，重新检查归属、确认或取消状态，写入素材、处理版本、固定源绑定、合集成员、阶段任务和 Outbox。上传意图最多确认到一个素材，多个处理版本可以复用同一已确认源。版本的内容摘要与上传摘要在确认时一并写入并校验。
- 确认阶段创建 `ingest_prepare` 任务及 `ingest.requested` Outbox 事件，以任务 ID 作为聚合 ID。事件包含任务 ID 和版本 ID，由后续 Worker 根据数据库状态取得执行权。
- 复合外键限制同一所有者的合集、素材和上传关联。数据库限制批次内位置、单一上传归属以及状态与版本必需条件。Go 仍负责验证当前授权、重复确认时的请求内容、对象字节、产物枚举和合法状态转换。

## Milvus首版集合

每套Embedding维度/模型配置对应集合。字段：主键`vector_id`（buildID与segmentID组成）、`segment_id`、`owner_id`、`version_id`、`index_build_id`、`modality`、`vector`。dimension由真实模型测试确认；环境模板1024是占位参数，烟测使用4维合成向量，不用于语义效果评价。

索引构建重启时复用Embedding产物；新执行权使用新build空间，旧请求即使迟到也不能写入新命名空间。发布后不再覆盖该构建的向量。

## 待实施的数据增量

- 网页查询、抓取和结果写入由联网工具链记录。
- 笔记修改提案绑定基础 revision 和目标内容，用户确认后才尝试应用。合集导出固定成员顺序、笔记 revision 与图片清单。

- 证据：evidences/evidence_links统一字幕、截图、OCR和视觉描述，记录原始来源、父链、版本、时间与实际观察范围；生成笔记不是原视频的原始证据。
- 笔记：结构化NoteDocument与Markdown分开，块包含evidence_ids和source_grounded/supplementary_explanation/user_edit属性；生成基线与人工稿通过revision关联。
- 配置：config_revisions及阶段/run的有效配置快照，冻结模型、提示词、检索、模板、图和评分器版本，排除密钥。
- 尝试：run_attempts及accepted_checkpoint_ref，Redis空间按run+epoch+graph隔离；Go的条件提交决定当前有效检查点与业务结果。
- 用量：model_call_reservations/usage_events的幂等预占、结算和unknown对账；旧epoch的已发生费用仍可结算。
- 运维：清理任务、失败归档、限期检索轨迹；人工修改/反馈保留审核和授权标记，不自动转成训练标签。

新增字段、索引与外键在对应里程碑形成迁移和集成验证。独立向量库不会提供跨库原子性；证据、配置和发布指针仍以MySQL为准。
