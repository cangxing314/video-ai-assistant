# Go 后端实施入口

Go 模块为 `videoassistant/backend`。当前提供存活与就绪检查、注册登录、合集与成员管理，以及 MP4、SRT、VTT 的上传与确认。确认会创建待执行任务和 Outbox 记录。

## 启动

在 GoLand 中从仓库根目录打开项目，使用 `backend` 作为 Run Configuration 的工作目录。MySQL 运行后，在该目录执行：

```powershell
go run ./cmd/api -migrate-only
go run ./cmd/api
```

完成素材工作区的 TypeScript 构建后，API 根地址提供播放器、文字稿搜索、截图、图文笔记、问答、任务管理和评测。已有数据库需先运行迁移，应用到 `000022`。页面入口与操作见 [素材工作区](../web/README.md)。

配置 `VIDEO_YTDLP_PATH` 并重启 API 后，素材工作区可以导入 B 站和 YouTube 的公开单视频。已有部署也可继续使用 `BILIBILI_YTDLP_PATH`。链接处理最长 90 秒，遵循素材大小和时长上限。格式合并使用 FFmpeg。YouTube 下载需要可执行的 Node.js 和包含 EJS 脚本的 yt-dlp 发行包。 [yt-dlp 安装说明](https://github.com/yt-dlp/yt-dlp#installation) · [YouTube 运行时说明](https://github.com/yt-dlp/yt-dlp/wiki/EJS)

导入时并行尝试获取公开的中文或英文字幕轨，优先使用中文。可用的 SRT 或 WebVTT 字幕会封装进 MP4，文字稿显示为「平台字幕」。字幕缺失、获取失败或来不及封装时，素材沿用原有的内嵌字幕和语音转写流程。

Go API 使用独立的评测执行池处理 Python Agent 实验，`EVAL_CONCURRENCY` 默认为 1。交互问答与评测分开领取 MySQL 队列。配置 Agent 服务后可创建实验。 [用例与运行说明](../evaluation/README.md)

配置 `INTERNAL_SERVICE_TOKEN` 后，Go API 会处理持久化的问答轮次。Agent 地址默认根据 `AGENT_PORT` 指向本机，也可通过 `AGENT_BASE_URL` 指定。Python 侧使用同一凭证并通过 `GO_TOOLS_BASE_URL` 指回 Go。启动方式见 [Agent 服务](../agent-service/README.md)。

问答默认关闭联网。配置 `BRAVE_SEARCH_API_KEY` 后，逐轮开启时，Go 会把有界的提问文本发给搜索服务，并直接读取最多三个公开结果页。配置 `TEXT_MODEL_*` 后，模型使用检索到的字幕及可用的网页摘录组织回答。服务端核对模型引用的编号，界面展示原字幕时间戳及网页链接。问答的查询向量和文本模型共用现有模型用量账本，每轮最多 `MAX_MODEL_CALLS` 次。Go 将核验后的取证结果保存在配置的 Redis，过期接管时复查并恢复该阶段。供应商接口参见 [Brave Web Search](https://api-dashboard.search.brave.com/documentation/services/web-search)。

笔记选段改写和带要求的按章重生成使用现有 `TEXT_MODEL_*`，调用计入统一模型用量账本。文本模型留空时仍可编辑、保存、加入问答，以及按原始证据重新生成章节提案。

单帧 OCR 和画面解释共享可选的 `VISION_MODEL_BASE_URL`、`VISION_MODEL_API_KEY` 和 `VISION_MODEL_NAME` 配置。API 与 Worker 使用同一组值。Base URL 指向兼容 API 前缀（如 `/v1`），模型需要支持 JPEG 图片输入和 JSON 对象响应。用量通过现有账本预占和结算。 [图像输入协议](https://developers.openai.com/api/docs/guides/images-vision?api-mode=chat)

服务启动后，从另一个终端查看数据库就绪状态。

```powershell
Invoke-RestMethod http://127.0.0.1:8080/health/ready
```

Redis 可用后，从 `backend` 启动处理进程。默认运行投递、巡检、删除清理和入库 Worker。分别启动可使用 `-role dispatch` 与 `-role ingest`。

```powershell
go run ./cmd/worker
```

默认读取仓库根目录 `.env`，进程环境变量优先。默认仅监听 `127.0.0.1`，端口来自 `API_PORT`。迁移命令在空库依次执行所有版本，在 Compose 已初始化的 000001 库中登记基线后应用后续版本。迁移历史记录校验和及执行状态，遇到中途失败应先核对数据库状态，再处理该版本。

## 请求怎样执行

1. Gin 路由读取 JSON，为每个请求生成 `X-Request-ID`。访问日志记录路由、状态和耗时。
2. 注册保存密码哈希。登录校验密码，签发短期 JWT。合集请求先验证 JWT 签名、有效期和当前账号状态。
3. 合集服务验证标题、分页和幂等键。Repository 把用户 ID 带入查询，查不到自己的资源就返回 404。成员写入同时核实视频归属。
4. 修改排序时锁定合集行，检查 `revision`，在事务中搬移占用的位置后更新版本。旧版本返回 409，保留批量导入预留的空位。

## 上传和确认

1. 登录后发 `POST /api/v1/uploads`，提交文件名、MIME 类型、字节数与 SHA-256。
2. 对返回的 `upload_url` 发 PUT，使用返回的请求头和原始文件字节。
3. 单文件使用 `POST /api/v1/videos` 确认。合集导入先注册批次，再用批次整体确认或逐项确认接口。查看批次详情可看到每项排队、上传未完成或失败原因。

当前使用本地文件存储，默认路径为仓库的 `.local/assets`。可通过 `ASSET_STORAGE_DIR` 配置本地路径，临时上传和固定源路径位于同一个文件系统。签名地址默认使用 API 的本机地址，转发时可配置 `PUBLIC_API_URL`。MP4 元数据检查使用 `ffprobe`，可通过 `FFPROBE_PATH` 指定程序。

确认 MP4 时会记录音轨和内嵌字幕轨的流编号、编码、文件语言标签和默认轨标记。结果保存在该视频版本的 `source_media` 产物中，并关联固定源文件的 SHA-256。没有音轨或内嵌字幕轨时，对应列表为空。

入库 Worker 校验固定源文件后，用 FFmpeg 提取 MP4 的 `mov_text` 字幕。多个文字轨时优先使用默认轨，提取后沿用 SRT 的时间范围校验和片段入库流程。选中的轨号与语言标签写入 `source_verified` 产物，字幕片段通过它关联原文件。FFmpeg 默认从 PATH 查找，可用 `FFMPEG_PATH` 指定。

找不到可复用的字幕时，已配置 ASR 的 Worker 会从原文件生成临时 WAV 并转写。转写片段关联同一视频版本，模型、识别语言、原音轨及 `transcribed`、`no_speech` 或 `no_audio_track` 结果存入 `source_verified`。处理结束后会清理临时 WAV。长音频全部转写完成才写入字幕，任何一段失败时任务进入失败状态，可以手动重试。全部 ASR 配置留空时，Worker 继续原有的字幕复用和源文件校验流程。

独立 SRT 和 WebVTT 都能写入带起止时间的字幕片段。确认 WebVTT 上传时会校验字幕块，Worker 按文件顺序入库。WebVTT 的注释、样式和定位设置留在原文件，检索使用有时间范围的正文。

用 `GET /api/v1/videos/{video_id}` 查看素材的 `transcript` 字段。它返回当前版本的文字状态、片段数和已知来源。静音、无音轨、未配置 ASR 和处理失败都有明确原因。字段定义见 [素材文字状态](../docs/api-contract.md#素材文字状态)。

确认时按导入选项保存版本的 `processing_plan`，并在素材详情返回。只选摘要时，计划包含准备和摘要两个阶段，摘要要求有效文字稿。带图笔记会加入章节和画面证据。纯文字笔记（`text_note`）也生成章节，但直接用文字稿编排笔记，适用于字幕文件和视频。选择问答索引后，已配置索引服务的 Worker 在字幕入库后自动构建、核验和发布。已有文字稿的素材可在页面补选。 [处理计划](../docs/api-contract.md#处理计划)

API 和入库 Worker 需要读取同一个本地文件目录。确认返回的 `task_ids` 可用于查询、取消和重试。当前 Worker 启动第一个源文件验证阶段，并把验证结果和任务终态一并提交。运行真实投递故障测试时，在 MySQL 测试配置之外设置 `TASK_TEST_REDIS_PORT`，指向独立的本机测试 Redis。

`DELETE /api/v1/videos/{video_id}` 返回 204 后，素材立即停止对外读取。负责删除清理的进程需要同一个 `ASSET_STORAGE_DIR`。已登记构建按写入时的 Milvus 地址清理，旧构建使用 `MILVUS_HOST` 与 `MILVUS_PORT`。可用素材 ID 在 `video_cleanup_jobs` 查询后台尝试及最近错误。

接口路径和数据结构见 [OpenAPI](../contracts/openapi.json)。数据库集成测试使用独立的本机 MySQL 实例。在 `backend` 目录设置 `API_TEST_MYSQL_PORT`，按需设置 `API_TEST_MYSQL_USER` 与 `API_TEST_MYSQL_PASSWORD`，再运行 `go test ./...`。测试账户需能创建并清理随机命名的测试库。

## 验证转写音频

在 `backend` 目录用本地 MP4 生成一份可供转写的 WAV。

```powershell
go run ./cmd/audio-preview -input $videoPath -output $wavPath
```

命令优先选默认音轨，输出 16 kHz 单声道 16 位 PCM WAV，并打印轨号和文件语言标签。音轨晚于画面开始时会补齐开头静音，保留音频与视频时间轴的对应关系。输出路径应指向所在目录已存在的新文件名。没有音轨时会报告原因。命令从 PATH 查找 FFmpeg 和 ffprobe，也可显式传入 `-ffmpeg` 和 `-ffprobe`。

## 验证语音转写

`asr-preview` 和入库 Worker 读取同一份 ASR 配置。使用 OpenAI 兼容转写服务时，`ASR_MODEL_BASE_URL` 填 API 前缀（例如 `/v1`），模型需要支持 `verbose_json` 和片段时间戳。

```powershell
go run ./cmd/asr-preview -input $wavPath
```

命令接收前一步生成的 WAV。OpenAI 兼容服务的 25 MB 以内音频直接发送，超过时按每段最多 10 分钟顺序转写并对齐原视频时间戳。全零 PCM 在本地跳过，全部无文字时返回 `no_speech`。命令和入库任务都使用 10 分钟的执行超时。

### 阿里云百炼录音转写

将 `ASR_MODEL_NAME` 设为 `qwen-audio-3.1-asr-flash-filetrans`，北京地区可使用 `https://dashscope.aliyuncs.com/api/v1`。使用一份仅授予该模型权限的百炼 Key。Windows 可通过 `ASR_MODEL_KEY_FILE` 指向用 DPAPI `CurrentUser` 加密的二进制文件，路径相对配置文件。其他部署可通过服务进程的 `ASR_MODEL_API_KEY` 环境变量提供密钥。

Worker 将无内嵌字幕的视频音轨提取为 WAV，上传到阿里云私有临时存储，再下载转写结果。单次最多 30 分钟音频。Worker 使用 HTTPS 并拒绝重定向，只有模型 API 请求携带百炼 Key。失败后由用户决定是否重试已提交的请求。启用后重新导入缺少文字稿的视频即可生成带时间戳的文字稿。 [阿里云转写接口](https://help.aliyun.com/zh/model-studio/qwen-audio-asr-filetrans-http-api)

## 预览摘要

字幕入库后，在 `backend` 目录运行。`$ownerId` 取注册响应里的用户 `id`，`$versionId` 取素材详情里的 `transcript.version_id`。以下示例使用已经安装 `qwen2.5vl:3b` 的本机 Ollama，配置只作用于当前 PowerShell。使用其他 OpenAI 兼容服务时，把 Base URL 填到 API 前缀（例如 `/v1`），按服务要求填写 `TEXT_MODEL_API_KEY`。

```powershell
$env:TEXT_MODEL_BASE_URL = 'http://127.0.0.1:11434/v1'
$env:TEXT_MODEL_NAME = 'qwen2.5vl:3b'
go run ./cmd/summary-preview -owner $ownerId -version $versionId
```

命令从 MySQL 读取该版本已有的文字稿，把有正文的片段和起止时间按顺序送给文本模型。终端输出版本 ID、输入键、模型名、提示词版本、片段数和摘要。编码后的文字稿单次最多 96 KiB，超过时返回错误。

用 `-input-only` 可以先查看本次输入的版本、文字稿指纹、模型和输入键，这个模式只查询 MySQL。把 `input_key` 交给 `-expect-input-key` 后，命令会重新计算并比对输入键，文字稿或模型配置变化时会在调用模型前返回错误。

```powershell
$input = go run ./cmd/summary-preview -owner $ownerId -version $versionId -input-only | ConvertFrom-Json
go run ./cmd/summary-preview -owner $ownerId -version $versionId -expect-input-key $input.input_key
```

用 `-save` 保存摘要。首次使用前运行 `go run ./cmd/api -migrate-only`，应用摘要表迁移。

```powershell
go run ./cmd/summary-preview -owner $ownerId -version $versionId -expect-input-key $input.input_key -save
```

第一次保存时返回 `reused: false`。再次用同一版本、文字稿和模型配置运行时，命令直接读取 MySQL 中已保存的摘要并返回 `reused: true`。字幕或配置变化会生成新输入键，旧记录保留。模型返回后，保存事务会重新核对素材归属和文字稿。两个首次请求并发时可能都调用模型，先保存的摘要会被另一请求复用。

登录后，可用素材 ID 请求 `GET /api/v1/videos/{video_id}/summary`。接口返回当前文字稿最近保存的摘要，无匹配记录时返回 `404`。字段见 [读取已保存摘要](../docs/api-contract.md#读取已保存摘要)。

API 和 Worker 使用同一组 `TEXT_MODEL_BASE_URL`、`TEXT_MODEL_NAME` 和可选密钥。导入时勾选摘要后，符合单次输入上限的文字稿入库时会自动派发摘要，结果可从摘要接口读取。已入库的素材可用补选接口复用当前版本的文字稿。更多字段见 [处理计划](../docs/api-contract.md#处理计划)。

使用阿里云百炼时，兼容接口的 Base URL 填到 `/compatible-mode/v1`，摘要模型可用 `qwen-flash`。Windows 可通过 `TEXT_MODEL_KEY_FILE` 指向使用 DPAPI `CurrentUser` 加密的文件。相对路径从环境配置文件所在目录解析。其他部署可通过服务进程的 `TEXT_MODEL_API_KEY` 环境变量提供密钥。两种方式选其一。

入库、在线问答和评测由 `INGEST_CONCURRENCY`、`INTERACTIVE_CONCURRENCY` 和 `EVAL_CONCURRENCY` 分别控制。模型调用通过 MySQL 预占额度。`MODEL_INTERACTIVE_RESERVE` 从全局 `MODEL_MAX_INFLIGHT` 中为在线问答和笔记预留并发槽，默认预留一个。全局只有一个槽时默认预留零个，显式填 `0` 也可关闭预留。`MODEL_DAILY_TOKENS` 和 `MODEL_USER_DAILY_TOKENS` 设置 UTC 每日 token 额度。

响应中断的预占保留供应商请求 ID（如有）和本地调用 ID，按估算量计入预算。在 `backend` 运行以下命令列出待对账用量，并按供应商记录补录实际 token 数。

```powershell
go run ./cmd/model-usage
go run ./cmd/model-usage -reservation $reservationId -actual-tokens $confirmedTokens
```

API 的 `X-Request-ID` 随新建的处理任务、问答和评测轮次保存，Worker 日志记录对应任务或轮次及执行代次。历史迁移记录的请求 ID 可以为空。故障注入与性能复测见 [第 17 步工程验收](../docs/engineering-step-17.md)。

## 自动发布问答索引

在 API 和 Worker 使用相同的 `EMBEDDING_BASE_URL`、`EMBEDDING_MODEL_NAME`、`EMBEDDING_DIMENSION`、`MILVUS_HOST` 和 `MILVUS_PORT`。百炼的 `text-embedding-v4` 默认输出 1024 维向量。鉴权可通过 `EMBEDDING_API_KEY` 或 Windows 的 `EMBEDDING_KEY_FILE` 提供，配置方式同摘要。构建阶段逐条向量化已保存字幕并通过后台模型额度结算。发布阶段复核同一构建，在持有执行权的事务中更新首次发布指针。已有索引继续按现有发布修订提供检索。

本地复试可将 `QA_INDEX_SYNTHETIC=true`，并留空 Embedding 配置。此模式使用确定性测试向量，适合验证构建、发布和证据回查。工作区显示构建和发布状态。暂时性故障由任务队列重试，失败后还可从任务管理单独重试对应阶段。

## 预览字幕索引输入

字幕入库任务成功后，在 `backend` 目录运行。`$ownerId` 取注册响应里的用户 `id`。批量导入从对应导入项读取 `$versionId`。单文件确认可用返回的任务 ID 在 MySQL 的 `processing_tasks` 表查 `version_id`。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId
```

命令读取 MySQL 并按字幕顺序输出片段 ID 和四维测试向量。相同正文会生成相同向量。向量用来核对片段与索引的对应关系，语义效果由后续接入的 Embedding 模型评估。

Milvus 就绪后，显式传入地址可将同一批输入写到 `transcript_synthetic_v1` 测试集合。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url http://127.0.0.1:19530
```

写入成功后命令输出集合名、本次 `build_id` 和写入条数。每次运行生成新的 `build_id`，后续可用它筛出这一批向量。分批写入中途失败时，错误带上失败的构建 ID，便于定位已经写入的批次。

把写入回执的 `build_id` 传给同一个命令，可以读回核对这一批向量。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url http://127.0.0.1:19530 -build-id $buildId
```

命令等待测试集合加载完成，先核对该构建的记录数，再按主键逐条比对向量、片段 ID、归属和版本。随后用第一条字幕的测试向量搜索一次，只在指定构建、用户、版本和模态内找最相似的片段。全部相符时返回 `verified_count` 和 `search_hit_segment_id`。同方向的向量相似度并列，命中任一条都能通过。

需要保留核验通过的构建时，加 `-record`。命令在 MySQL 的 `index_builds` 写入 `verified` 记录，包括向量配置、配置摘要和有序片段清单，并返回 `recorded: true`。同一构建 ID 重跑时复用内容一致的记录。手动测试构建使用执行代次 `0`。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url http://127.0.0.1:19530 -build-id $buildId -record
```

用 `-publish` 发布已登记的测试构建。首次发布时使用 `-revision 0`，命令返回新发布记录的 `revision`。替换构建时，传入 `index_publications` 中当前的 `revision`。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url http://127.0.0.1:19530 -build-id $buildId -publish -revision 0
```

发布前会重跑 Milvus 核验，并在 MySQL 事务中校验构建清单和当前 revision。切换成功时 revision 加一，重复发布当前构建会返回现有记录。核验失败或 revision 过期时，保留当前发布指针。

用 `-query` 查询该版本当前发布的测试索引。`$query` 可以先用一条字幕的原文，方便核对命中和跳转时间。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url http://127.0.0.1:19530 -query $query -limit 5
```

结果包含已发布构建及其 `revision`，以及按 Milvus 排名返回的字幕正文和毫秒时间范围。每条命中都通过 MySQL 的版本、归属和构建清单校验。搜索期间素材被删除或发布指针变化时，命令返回错误。测试向量用于验证链路，语义检索效果需用真实模型评估。

## 验证 Embedding 模型

`embedding-smoke` 用固定样例验证 OpenAI 兼容的 Embedding 接口。配置使用 `EMBEDDING_BASE_URL`、`EMBEDDING_MODEL_NAME`、`EMBEDDING_DIMENSION` 和按供应商要求填写的 `EMBEDDING_API_KEY`。Base URL 填到 API 前缀，例如 `/v1`，命令会拼接 `/embeddings`。维度填写模型的实际输出长度。

若本机 Ollama 已有 `nomic-embed-text`，可在 `backend` 目录用当前终端的配置验证。

```powershell
$env:EMBEDDING_BASE_URL = 'http://127.0.0.1:11434/v1'
$env:EMBEDDING_MODEL_NAME = 'nomic-embed-text:latest'
$env:EMBEDDING_DIMENSION = '768'
$env:EMBEDDING_API_KEY = ''
go run ./cmd/embedding-smoke
```

通过时输出供应商返回的模型名和向量维度。命令会检查响应只含一条有效向量，并在维度不符时返回错误。

### 构建、发布和查询模型索引

字幕入库完成后，用已验证的 Embedding 配置运行以下命令。

```powershell
$milvusUrl = 'http://127.0.0.1:19530'
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url $milvusUrl -embedding
```

命令按字幕顺序生成向量，用模型和维度等配置确定 Milvus 集合。分批写入后，逐条核对向量和归属，并用一条已核对的向量试搜。通过后把字幕与向量摘要登记到 MySQL，回执含 `build_id` 和 `recorded: true`。

将回执里的 `build_id` 赋给 `$buildId`。首次发布时用 `-revision 0`，替换已有索引时用当前发布记录的 revision。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url $milvusUrl -embedding -build-id $buildId -publish -revision 0
```

发布前按构建清单再次核验 Milvus 和字幕，随后在 MySQL 事务内更新发布指针。替换失败时，上一版仍可查询。以旧版启动的查询若在返回前检测到发布切换或素材删除，会返回错误。

```powershell
go run ./cmd/index-preview -owner $ownerId -version $versionId -milvus-url $milvusUrl -embedding -query $query -limit 5
```

查询使用当前已发布构建的集合，与构建时保持相同的模型和维度配置。结果包含字幕正文、`start_ms`、`end_ms` 和相似度，每条命中都通过 MySQL 的归属、版本和构建清单校验。

