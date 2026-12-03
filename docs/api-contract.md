# API 与跨服务契约

机器可读规范为 [OpenAPI 3.1](../contracts/openapi.json)，当前已覆盖合集、批量导入和上传确认。其余 [v0.5](architecture-v0.5.md) 行为随对应功能更新机器契约和测试。

## 公共约定

- `/api/v1`，UTF-8 JSON，外部 UUID，时间戳 ISO 8601 UTC，媒体时间为原文件轴上的毫秒。
- 登录获得有效期 30 分钟的 Bearer access token。受保护接口校验签名、签发方、受众、到期时间与当前账号状态。内部服务凭证与用户 token 分开。
- 资产不存在与不可访问统一返回 404；登录无效 401；范围/额度策略拒绝使用稳定错误码。
- 列表使用 cursor/limit，默认20、最大100，排序包含稳定 ID。游标属于用户与过滤条件，不能跨范围复用。
- 创建合集、上传、确认视频、创建会话、提问、发起分析、数据集导入、创建实验、重跑任务携带 `Idempotency-Key`。键使用 1 至 191 个无空格的可打印 ASCII 字符。
- 幂等键作用域为用户+接口+Key，绑定规范化请求摘要。相同内容返回原逻辑资源；不同内容返回409。有效期后重用规则需明确，首版默认按24小时保留记录。
- 返回202的接口表示已接受任务，使用 run/task查询最终状态；HTTP成功不代表模型已完成。
- 健康检查位于 `/health/live` 和 `/health/ready`。后者检查数据库连通性，故障时返回 503。

错误结构：`{request_id, error: {code, message, details?}}`。稳定错误码候选：VALIDATION_ERROR、UNAUTHENTICATED、NOT_FOUND、IDEMPOTENCY_CONFLICT、REVISION_CONFLICT、CONVERSATION_BUSY、CAPABILITY_NOT_READY、QUOTA_EXCEEDED、DEPENDENCY_UNAVAILABLE、RUN_CANCELLED。

笔记 PATCH 必须携带读取时的 revision；过期返回409与最新revision，不静默合并或覆盖。导出是ZIP内的Markdown+截图，不依赖临时图片链接。

## 上传确认

上传授权返回 upload_id、临时上传地址、所需请求头和过期时间。直接向 upload_url 发 PUT，按返回的 Content-Type 发送原始文件字节。签名仅限这一个上传意图，有效期为 30 分钟。视频受配置的大小和时长上限约束，字幕的默认附加上限为 10 MiB。

确认请求用 upload_id 指向上传意图。Go 校验归属、大小、媒体类型和 SHA-256。有效的字节写入临时对象，后续 PUT 只能重传相同字节。确认后处理任务读取固定源对象，具体提交边界见 [数据约定](data-model.md)。独立 SRT/VTT 仅提供文字能力。

`POST /videos` 支持直接确认一个上传。省略处理选项时默认准备问答索引，便于沿用原字幕检索链路。批量导入要求逐项提供选项，必要依赖由 Go 规划。索引验证发布后才开放检索能力。

## 删除素材

`DELETE /videos/{video_id}` 需要 Bearer 授权。提交删除标记和清理任务后返回空的 204。重复删除自己的同一素材也返回 204，保留同一清理任务。未知 ID 或其他账号的素材返回 404。

删除提交后，素材、播放链接、任务及原始证据按当前权限规则失去访问资格，受影响合集的修订号随事务递增。后台按素材归属、版本和构建清理原文件、临时上传、独占截图和向量。共用截图保留到最后一个可用素材删除。文件或向量服务暂时失败时由清理 Worker 自动重试。

## 素材文字状态

`GET /videos/{video_id}` 的 `transcript` 返回版本 ID、片段数和文字状态。有活动版本时读取该版本，首次导入使用导入版本。可用时返回已知来源 `subtitle_file`、`embedded_subtitle` 或 `asr`。有语言或模型记录时同时返回，多语言用 `languages` 列表。

文字状态为 `pending`、`available`、`unavailable`、`failed` 或 `cancelled`。不可用原因包括 `no_speech`、`no_audio_track`、`asr_not_configured` 和 `no_subtitle`。失败保留任务错误码。文字稿搜索在字幕片段就绪后即可使用，语义检索依赖索引发布。

`GET /videos/{video_id}/transcript` 按当前版本的片段序号分页。每段包含稳定的 `id`、`ordinal`、`start_ms`、`end_ms` 和纯文本 `text`。时间范围用原素材的毫秒时间轴。版本尚无片段时返回 `items: []`，具体处理状态见素材详情。

每页默认 20 条，最多 100 条。把响应中的 `next_cursor` 用于下一次请求，到最后一页时该字段为 `null`。游标绑定账号、素材和版本。版本切换时使用旧游标会返回 `409 VERSION_CHANGED`，此时重新读取第一页。响应使用 `Cache-Control: no-store`。

传 `q` 可在当前文字稿里找包含关键词的片段，例如 `?q=预习&limit=20`。查询忽略字母大小写，区分重音，`%` 和 `_` 按字面匹配。关键词最多 120 个字符，首尾空白会去除，空关键词返回普通分页。命中沿用原序号与时间范围。翻页时传入同一个关键词，换词时从第一页开始。

## 读取已保存摘要

`GET /videos/{video_id}/summary` 返回与当前版本、当前文字稿匹配的最近一条已保存摘要。版本选择与素材详情一致。成功响应包括 `version_id`、`input_key`、`model`、`prompt_revision`、`segment_count` 和纯文本 `summary`。`Cache-Control: no-store` 阻止缓存摘要正文。

接口只读 MySQL。未保存匹配摘要、素材已删除或归其他用户所有时，统一返回 `404 NOT_FOUND`。

## 素材工作区

- `GET /videos/{video_id}/playback` 返回当前版本的 `version_id`、同源相对播放 `url` 与 `expires_at`。授权有效期为 15 分钟，每次 GET 或 HEAD 重新核对归属、账号状态和版本。范围请求成功返回 `206 Partial Content`；超出文件范围返回 `416`。授权失效或仅上传字幕时返回 `404`。媒体响应使用 `Cache-Control: private, no-store`。
- `GET /videos/{video_id}/chapters` 返回已保存的当前版本章节。每章包含稳定 ID、标题、起止毫秒和一到三个带原文片段 ID 的摘录。生成器 `transcript-outline/v1` 根据原时间轴与停顿划分章节。没有已保存章节时返回 `404`。
- `GET /videos/{video_id}` 在已有可见版本时返回 `products`。播放、文字稿、摘要、章节、要点、问答索引、画面证据和图文笔记各自记录状态。已建任务时提供 `task_id`，存在阻塞或失败原因时提供 `reason`。`planned` 表示已选择、依赖已满足，仍未有可执行任务或可读结果。已保存且匹配当前输入的产物显示为 `available`。

### 处理进度

`GET /videos/{video_id}/progress` 接受 Bearer 授权并返回 SSE。无游标的连接收到 `progress.ready`，其 ID 指向当时的进度序号。客户端同时用素材详情读取当前快照。带 `Last-Event-ID` 重连时，服务按顺序补发之后已提交的 `task.changed` 和 `options.changed`。处理 SSE 帧时按 `version_id:seq` 记录最后一个已收到的 ID。一次连接最长 45 秒，空闲时发送心跳。

素材版本更换时，已建立的连接收到 `progress.reset`。已过期版本的游标在重连时返回 `409 VERSION_CHANGED`。这两种情况都清除游标并重新读取当前快照。已确认任务由 Worker 独立执行，浏览器关闭或断线不影响任务。

### 截图

`POST /videos/{video_id}/frames` 接收当前 `version_id` 和原视频时间轴上的整数 `at_ms`。时间从 0 起且小于视频时长。服务在原文件定位该时刻正在显示的帧并生成 JPEG。响应返回帧 ID、版本、实际帧的 `timestamp_us`、宽高和 JPEG 的 `sha256`。实际帧时间使用微秒，适用于可变帧率素材。重复定位到同一版本的同一帧时复用原 ID。

只传字幕或素材不可访问时返回 `404`，版本已切换时返回 `409`，指定时刻还无可解码画面时返回 `422 FRAME_UNAVAILABLE`。截图以已密封的 MP4 为输入，可在字幕或模型处理开始前使用。

`GET /videos/{video_id}/frames` 返回当前版本最近保存的最多 20 张截图。`GET /videos/{video_id}/frames/{frame_id}/image` 使用 Bearer 授权读取 JPEG 并禁止缓存，读取时重新检查账号、素材归属及当前版本。

`GET /videos/{video_id}/chapter-frames` 按章节顺序返回已保存的自动选图。每章关联一个授权帧，或给出略过原因 `no_frame`、`near_duplicate` 或 `sampling_limit`。每章最多取样三处，最多覆盖 48 章。章节数超过预算时，采样均匀覆盖时间轴首尾。选图复用相同原帧时间的截图记录。

`POST /videos/{video_id}/frames/{frame_id}/analyses` 接收 `version_id` 和 `kind`。值 `ocr` 提取可见文字，值 `describe` 解释画面。任务只发送该授权帧的 JPEG。相同帧、操作及模型输入复用任务。未配置视觉模型时返回 `503 VISION_MODEL_NOT_CONFIGURED`。

`GET /videos/{video_id}/frames/{frame_id}/analyses` 返回该帧 ID、实际时间和两种操作各自最新的状态或结果。OCR 无文字时可返回空正文，不清晰或存在不确定观察时返回 `uncertain: true`。两种结果均以单张截图为观察范围。

### 读取图文笔记

`GET /videos/{video_id}/illustrated-note` 读取当前素材版本已发布的结构化 `NoteDocument`。文档包含稳定 ID、生成器、修订号和按时间排序的章节。字幕摘录块的证据提供原片段 ID 与起止毫秒，图片块的证据提供原帧 ID 和微秒时间。章节可能记录选图略过原因。图片沿用授权截图接口。

### 可编辑笔记与提案

- `GET /notes/{note_id}` 通过结构化笔记 ID 读取固定素材版本的可编辑 Markdown、章节、证据、附加问答和修订号。初次读取从生成基线渲染修订 1。原字幕和原帧使用 `/notes/{note_id}/evidence/{kind}/{evidence_id}` 回查，图片使用 `/notes/{note_id}/frames/{frame_id}/image`。
- `PATCH /notes/{note_id}` 接收 `title`、`body_markdown` 和客户端读取的 `revision`。章节标记 `<!-- note-chapter:<chapter_id> -->` 维持生成基线的身份和顺序。保存仅更新可编辑稿，旧修订返回 `409 REVISION_CONFLICT` 和 `current_revision`。
- `POST /notes/{note_id}/proposals` 接收 `kind`、`chapter_id`、`revision` 和可选的 `instruction`，并要求 `Idempotency-Key`。选段改写使用 `rewrite_selection`，需提供相对当前章节正文的 `start_offset` 和 `end_offset`，按 Unicode 码点计数，起点包含、终点排除。按章重生成使用 `regenerate_chapter`。启用文本模型时会发送选段或目标章节及该章证据。无模型时可以按原始证据生成无附加要求的章节提案。
- `GET /notes/{note_id}/proposals/{proposal_id}` 读取提案的原文和替换预览。仅在用户调用 `POST /notes/{note_id}/proposals/{proposal_id}/apply` 并传入同一 `revision` 时更新草稿。应用同时核对目标篇章和原文，逐字节保留其他章节。
- `PUT /notes/{note_id}/answers/{run_id}` 接收当前修订，将已发布问答的原问题及结构化答案作为独立快照加入笔记。同一轮次可幂等重放。素材版本须在问答冻结范围内且仍获授权。答复保留原视频、模型和网页各自的来源，读取时重新核对访问权限。

选择图文笔记后，章节与选图依次完成即派发生成任务。初版笔记从原字幕摘录与原始截图构建。OCR 和画面解释可以在截图中单独读取。未保存笔记或越权时统一返回 `404`。

## 处理计划

素材详情的 `processing_plan` 与 `transcript` 对应同一版本。`stages` 给出阶段及其前置条件，`depends_on` 指明依赖的阶段，`requires` 指明所需输入 `transcript` 或 `video`。新确认的版本随处理选项保存计划快照。只保存过选项的旧版本会按原选项返回计划预览。

摘要、要点、章节和索引构建各自依赖有效文字稿。索引发布依赖已核验的构建，图文笔记加入章节与画面证据阶段。确认时投递 `ingest_prepare`。文字稿入库后分别投递已选择且具备依赖的摘要、章节及问答索引构建。`task_ids` 返回当前版本的产物任务。单帧分析任务在帧接口中列出。

问答索引先运行 `build_transcript_index`，再运行 `publish_transcript_index`。发布成功后 `products.qa_index.status` 为 `available`，失败时按对应阶段提供任务 ID 与错误码。缺少索引配置时，已选索引且文字稿可用的素材返回 `unavailable` 和 `index_provider_not_configured`。更新当前版本的处理选项可为已有文字稿补选索引。

`PUT /videos/{video_id}/versions/{version_id}/processing-options` 接收 `processing_options`，可在当前版本补选产物并返回更新后的素材。相同选项可以重复提交，原有任务和入库文字稿可复用。版本已切换时返回 `409 VERSION_CHANGED`。未启用文本模型时可以先补选，配置后重试同一请求即可生成摘要任务。

## 合集与批量导入

`GET /collections/{collection_id}/overview` 返回合集修订以及按位置排列的可访问素材、当前素材版本、已生成的章节要点和笔记修订。尚无笔记时 `note_id` 和 `note_revision` 为 `null`。

`GET /collections/{collection_id}/export` 和 `GET /notes/{note_id}/export` 返回 `application/zip` 下载。可选 `revision` 限定当前合集或笔记修订，过期返回 `409 REVISION_CONFLICT`。合集 ZIP 包含 `README.md` 目录，每篇笔记的 `note.md` 和 `assets/`，以及记录顺序、素材版本、笔记修订、图片路径和 SHA-256 的 `manifest.json`。单篇导出将 `note.md` 和 `assets/` 放在根目录。超过 256 MiB 的未压缩内容返回 `413 EXPORT_TOO_LARGE`。并发导出占满时返回 `503 EXPORT_BUSY`。

Markdown 中的时间链接使用 `PUBLIC_API_URL`，打开工作区后需登录。`GET /videos/{video_id}/playback?version_id=…` 为指定素材版本签发播放授权，播放请求仍检查当前素材归属、账号状态和删除状态。

合集列表按 UUID 分页，成员列表按位置分页。游标绑定当前账号与查询范围，成员游标的合集版本过期时返回 409。

- 合集成员按 position 分页。重命名与移动要求当前 revision，过期返回 409。移动时填写目标成员及其新的后继，后继为 null 表示移到末尾。成员增减和实际重排更新 revision。移出成员只改变合集关系。
- `POST /collections/{collection_id}/import-batches` 注册 1 至 10 项并保留请求顺序。上传 ID 必须互异、归当前用户所有且未被直接确认或其他批次使用。批次注册、整批确认和逐项确认携带 `Idempotency-Key`，同一键与请求重放返回原资源的当前状态。重复上传 ID 返回 409。
- 整批确认依次尝试接受其中符合条件的项，各项独立提交。如果上传尚未完成，该项保留 `awaiting_upload`，可在完成传输后发起新的确认请求。无效输入记录具体失败，其余项继续。确认和取消都返回逐项状态，通过批次详情轮询恢复。已确认的单项也可在素材工作区订阅进度。
- 单文件和批次明细都会返回 `task_ids`。可查询 `GET /tasks/{task_id}`，取消使用 `POST /tasks/{task_id}/cancel`。已失败任务可以用 `Idempotency-Key` 发起重试，复用原任务 ID 并建立新的投递记录。
- 批次只取消未完成的当前项，重复取消具有相同效果。已接受的处理项通过 task_ids 定位失败阶段并重试。因源文件非法导致的确认失败，重新上传并新建导入项。

## 任务管理与链接导入

- `GET /import-batches` 返回可见批次的合集、创建时间和项数。`GET /tasks` 返回可见处理阶段，可按 `batch_id`、`version_id` 或 `status` 过滤。列表按创建时间和 ID 倒序，使用 `next_cursor` 续页。
- `GET /tasks/{task_id}/attempts` 返回尝试序号、开始和完成时间、状态和错误码。`GET /uploads/{upload_id}` 读取未确认且未过期的原上传授权，补传时仍校验原大小和 SHA-256。
- `POST /link-imports` 携带 `Idempotency-Key`、B 站单视频 `url` 和 `processing_options`。同键同输入返回原导入记录。结果可为 `downloading`、`succeeded` 或 `failed`。`GET /link-imports` 返回本人记录及下载器启用状态。下载失败记录可区分平台登录、访问限制、网络、超时和媒体无效。

## 评测

- `POST /eval/datasets/import` 导入用例数组，并可提交 `assets` 将用例别名映射到当前用户素材 ID。导入固定素材版本、字幕构建和已完成画面分析，拒绝同一素材跨开发集和留出集。`GET /eval/datasets` 读取数据集版本。
- `POST /eval/experiments` 选择路线 `single`、`fixed` 或 `multi`，选择用例范围、画面与联网开关，返回已排队的实验。导入和创建均使用 `Idempotency-Key`。`GET /eval/profile` 返回当前评测运行配置和启用状态。
- `GET /eval/experiments/{experiment_id}` 返回保存的运行配置、逐例证据、自动诊断、用量、尝试和人工评分。`POST /eval/experiments/{experiment_id}/cancel` 停止未完成用例，保留已完成结果及已发生用量。
- `PUT /eval/experiments/{experiment_id}/results/{result_id}/review` 保存人工正确性、引用支持度和备注。`GET /eval/experiments/{experiment_id}/export` 导出包含失败用例的 CSV。
- `GET /eval/compare` 接收逗号分隔的 2 至 4 个实验 ID。数据集版本、划分和评分器须一致。报告逐例保留失败、超时和取消，并列出路线、运行配置及画面、联网开关差异。

## 回查原始视频证据

`GET /videos/{video_id}/versions/{version_id}/evidence/{kind}/{evidence_id}` 按素材 ID、当前版本 ID、证据类型和稳定证据 ID 读取原始证据。响应包含素材标题及内容的 SHA-256。字幕使用 `kind=transcript`，返回保存的原文和原时间轴的 `start_ms`、`end_ms`。截图使用 `kind=frame`，返回实际帧时间 `timestamp_us`、宽高和受 Bearer 保护的 JPEG 地址。

查询同时检查账号状态、素材归属、删除状态、当前版本与证据身份。两个素材处在相同时间点时，各自保留独立引用。证据身份不匹配、版本已切换或素材不可访问时返回 `404 NOT_FOUND`。响应使用 `Cache-Control: no-store`。

## 问答与SSE

`POST /videos/{video_id}/conversations` 接收 `version_id` 和 `Idempotency-Key`，校验当前素材版本后保存单视频范围。成功返回 `201` 和会话、素材及绑定版本的 ID。新请求指定旧版本时返回 `409 VERSION_CHANGED`。同一账号用相同键和相同内容重放时返回原会话，复用键提交不同范围返回 `409 IDEMPOTENCY_CONFLICT`。

`GET /conversations/{conversation_id}` 读取会话范围。单视频会话返回已绑定的版本。素材切换活动版本后，原会话仍指向已保存的版本。读取和重放均检查当前账号及素材归属，素材被删除、访问权变化或会话不可访问时返回 `404 NOT_FOUND`。两种响应均使用 `Cache-Control: no-store`。

`GET /conversations/{conversation_id}/evidence/{kind}/{evidence_id}` 读取会话绑定版本的原始字幕或原帧，沿用原始证据的响应格式。截图的 `image_url` 指向 `GET /conversations/{conversation_id}/frames/{frame_id}/image`。两条接口均从会话取得素材和版本，分别复查当前账号、素材归属及删除状态。活动版本切换后，授权的原会话仍可回看旧版证据。其他素材、其他版本或已撤权的引用统一返回 `404 NOT_FOUND`。

`POST /collections/{collection_id}/conversations` 接收合集 `revision` 与 `Idempotency-Key`。Go 在同一事务中保存会话、当前成员的顺序和版本。新请求使用旧修订号时返回 `409 REVISION_CONFLICT` 及当前修订号。相同请求可重放，复用键提交不同合集或修订号返回 `409 IDEMPOTENCY_CONFLICT`。

合集会话在创建、重放与读取时返回 `scope_type: collection`、保存的 `collection_revision`、`current_collection_revision` 和 `scope_changed`。`members` 只包含当前仍可访问的原成员，按保存位置排序，创建时无素材版本的成员返回 `version_id: null`。新增、重排、修订号变化、素材版本变化或成员失去访问权限会使 `scope_changed` 为真。移出后重新加入的素材需要创建新的快照。响应通过 `snapshot_member_count` 和 `inaccessible_member_count` 显示原成员数和已失去访问权限的数量。两条合集会话接口的响应使用 `Cache-Control: no-store`。

合集会话同时返回 `ready_member_count` 和 `unready_member_count`，并为仍可访问的成员返回 `qa_index_status`。状态 `ready` 表示快照固定的版本已有通过核验并发布的字幕索引，`no_version` 表示创建快照时没有版本，`no_published_index` 表示固定版本缺少符合条件的发布索引。失去访问权限的成员只计入 `inaccessible_member_count`，三项数量之和等于 `snapshot_member_count`。索引状态随发布变化，实际检索覆盖由每轮问答记录。

`GET /conversations/{conversation_id}/videos/{video_id}/evidence/{kind}/{evidence_id}` 回查合集会话中指定素材的原始字幕或原帧。版本由快照确定，字幕返回毫秒区间，原帧返回微秒时间点。原帧的 `image_url` 指向 `GET /conversations/{conversation_id}/videos/{video_id}/frames/{frame_id}/image`，返回 `image/jpeg`。证据响应使用 `Cache-Control: no-store`，JPEG 响应使用 `Cache-Control: private, no-store`。

两条接口均需要登录，并在读取时核对会话归属、快照版本、素材归属和快照中对应的成员资格。合集重排或素材切换活动版本后，仍有权限的成员可以回看保存的版本。快照外的素材、创建快照时没有版本的成员、已删除或失去访问权限的成员、移出后重新加入的成员，以及与指定素材或版本不匹配的证据均返回 `404 NOT_FOUND`。

`GET /runs/{run_id}/web-sources/{source_id}` 从 MySQL 回查指定问答轮次发布的网页片段，返回 `kind: web`、轮次和来源 ID、HTTP(S) URL、标题、片段和 UTC 抓取时间，响应使用 `Cache-Control: no-store`。

回查需要登录并核对问答轮次和会话的归属。单视频会话的素材删除或失去权限，以及合集会话的任一快照成员失去权限时，该轮网页引用返回 `404 NOT_FOUND`。合集重排或仍获授权的素材切换活动版本后可继续回查。指定来源属于其他轮次时也返回 `404 NOT_FOUND`。

`GET /runs/{run_id}/videos/{video_id}/evidence/{kind}/{evidence_id}` 从问答轮次保存的清单回查指定素材的原字幕或原帧。原帧的 `image_url` 指向 `GET /runs/{run_id}/videos/{video_id}/frames/{frame_id}/image`，返回原始 JPEG。两条接口需要登录并复查轮次归属、成员资格和固定版本。轮次或素材不可访问，以及证据不属于对应素材版本时返回 `404 NOT_FOUND`。证据和 JPEG 响应分别使用 `Cache-Control: no-store` 与 `Cache-Control: private, no-store`。

`POST /conversations/{conversation_id}/messages` 接收问题 `content` 和 `Idempotency-Key`，返回 `202`、`run_id`、当前状态及 `events_url`。每轮冻结已发布索引、素材清单和检索预算。可附上毫秒播放位置 `playback_ms`，合集需同时指定快照中的 `video_id`，单视频可从会话确定素材。相同请求重放返回同一轮次及当前状态。同一会话已有活动轮次返回 `409 CONVERSATION_BUSY`，合集范围变化返回 `409 SCOPE_CHANGED`。配置了服务间凭证后可以提交新问题。

`web_enabled` 默认 `false`，明确关闭和省略的请求具有相同幂等语义。开启后由协作图判断是否补查，Go 记录查询及状态，并在搜索、读取和保存前复查执行权与素材范围。

`GET /runs/{run_id}` 返回轮次状态、已发布的结构化回答和证据。字幕用毫秒区间，原帧用微秒时间，网页片段按来源 ID 回查。证据读取重新核对当前权限，已发布结果失去来源授权时返回 `404`。`GET /conversations/{conversation_id}/messages` 按序号分页读取消息，答复也会复查证据授权。

回答的原视频摘录使用 `source_grounded`。可选的 `result.additions` 单独记录 `supplementary_explanation`、`web_grounded` 和两类补充的完成状态。网页抓取失败或用量受限时，可核验的原视频回答继续可读。轮次的 `usage` 按 `actual`、`estimated`、`unknown`、`reserved` 返回调用次数和 token 数，结算后可再次读取。

`POST /runs/{run_id}/cancel` 返回 `202` 和当前轮次。排队轮次直接取消，运行轮次记录取消请求并结束，随后可以在同一会话继续提问。重复取消返回现有终态。

`GET /runs/{run_id}/events` 按序重放已持久化的事件，每次最多 100 条。事件 ID 为 `run_id:seq`，重连可携带同轮次的 `Last-Event-ID` 继续读取。关闭事件连接后，后台仍会处理轮次。事件格式参见 [事件 Schema](../contracts/events.schema.json)。

## 内部执行与工具契约

`POST /internal/v1/runs/validate` 是 Python Agent 服务的交接校验入口，使用共享 `INTERNAL_SERVICE_TOKEN` 作为 Bearer 凭证。Go 从已保存轮次组装 `run_id`、`execution_epoch`、`graph_revision`、`question`、`scope_manifest_ref` 和 `search_limits`。范围引用取自轮次 ID，实际素材权限和范围保存在 Go。预算包含 `member_limit` 和 `hits_per_member`。校验通过时返回 `status: validated` 和轮次、执行代次及图版本，供 Go 核对。凭证无效返回 `401`，请求结构无效返回 `422`。交接校验回执用于后续图执行入口的接入。

Go → Python：execute/resume，包含run_id、execution_epoch、graph_revision、输入快照、视频范围、已发布索引快照、限额和trace上下文。Python输出结构化事件/结果，Go验证epoch与引用后写业务表。请求断开不直接假设远端已经停止，恢复需先确认执行权。

`POST /internal/v1/runs/execute` 使用与交接校验相同的凭证和请求字段，执行代次必须为正。图使用整理首尾空白后的前 2000 个问题字符检索一次字幕。回执包含轮次、执行代次、图版本、按成员统计的覆盖及原字幕引用。引用带有素材和版本 ID、字幕 ID、毫秒区间、原文及授权回查路径。状态为 `evidence_found` 或 `insufficient_evidence`。执行权变化返回 `409`，范围不可访问返回 `404`，字幕工具故障返回 `502`。

`text-fact-v1` 返回检索到的原字幕证据。`text-fact-v2` 的 `answer` 包含 `kind: extractive`、提示语和 `excerpts`。摘录来自每个有命中素材的首条原字幕，保留原文和换行，以 `source_type: source_grounded` 标识并通过 `evidence_id` 关联对应引用。覆盖中的 `hit_count` 保留实际命中数，未覆盖成员仍各自报告状态。零命中与无素材完成检索使用不同提示语，摘录列表为空。

`collaborative-qa-v1` 同时返回 `collaboration`，包含角色、依赖、完成状态、已核验的画面观察、证据差异和补查轮数。明确的播放时间线索允许两个独立角色并行。需要定位时视觉角色使用字幕时间区间。同一素材版本且时间重叠的同名数值不一致时，图最多补查一轮，保留不同来源及各自引用。视觉工具故障后的有效字幕仍可用于回答。

Python → Go：search_transcript、get_context、get_frames、inspect_frame、get_evidence、reserve_model_call、report_usage。每次调用携带内部凭证、run_id、epoch和稳定step_key，工具再次查业务权限与取消状态。

`POST /internal/v1/runs/{run_id}/tools/search-transcript` 是 Go 的内部字幕工具。请求使用共享 `INTERNAL_SERVICE_TOKEN`，正文包含正整数 `execution_epoch`、1 至 191 个可打印 ASCII 字符的 `step_key` 和 1 至 2000 个字符的 `query`。Go 从问答轮次读取账号、已发布索引快照和检索预算。成功时返回素材覆盖和带毫秒时间区间的原字幕命中，响应禁止缓存。已取消、已结束或代次不匹配返回 `409 RUN_EXECUTION_CHANGED`，轮次不存在或失去访问权限返回 `404 NOT_FOUND`。

`POST /internal/v1/runs/{run_id}/tools/frame-observations` 使用相同凭证、轮次与执行代次。可按素材 ID 和毫秒区间读取已完成的画面分析，补查时可排除已观察的原帧。结果带有分析记录 ID、原帧 ID、微秒时间、OCR 或画面描述及不确定性。Go 在接受或发布 Python 结果时复查原字幕和原帧分析的归属、版本、时间与内容。

Go 接受的检查点保存已完成的协作图取证阶段。Redis 以轮次、代次和图版本隔离，MySQL 记录通过执行权与引用校验的内容摘要。新尝试复查前次检查点并在当前代次另存，缺少兼容检查点时重跑取证，事件记录 `restored` 或 `restarted`。

## v0.4契约增量（设计，尚未写入机器契约）

依据[v0.4架构](architecture-v0.4.md)，对应功能开发前补齐OpenAPI与内部Schema：

- 笔记生成选择版本化模板；返回结构化NoteDocument、证据及原始来源链，Markdown是其渲染结果。补充解释明确标注，保存保留revision与生成基线。
- 任务详情返回阶段/attempt、输入与配置摘要、耗时和失败类别；重跑默认原快照，显式改配置创建新版本。
- 后续图内恢复需支持兼容的完整 LangGraph 状态和 pending writes，并验证中间节点的副作用。
- P1增加授权的检索调试和版本化检索配置入口；候选、排名、扩展窗口与降级记录均限定用户素材范围。

上述增量随对应功能进入契约。已有操作继续遵循幂等、归属校验、会话范围与并发保存约束。

## 评测导入与实验快照

文件JSONL先在前端读取并按 `DatasetImport.cases` 提交JSON，逐条使用 [用例Schema](../contracts/eval-case.schema.json) 校验；格式正确后再校验素材所有权、参考片段和时间范围。所有用例通过后事务创建数据集版本，失败返回行号/字段，不出现半套已发布数据集。

合成样例asset_ref在导入准备阶段解析为实际注册素材版本。创建实验时冻结素材、索引、数据集、模型、提示词、检索、图和评分器版本。对照页显示所有不同配置；只有数据与评分标准相同的实验才直接比较。
