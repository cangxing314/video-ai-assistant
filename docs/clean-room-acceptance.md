# 干净环境试用

第 18 步要求未参与开发的使用者从工作区完成导入、图文笔记生成、问答、证据回看、编辑和导出。自动化技术验证和代理浏览器实操已通过。独立使用者试用待记录。

## 技术验证记录

2026-12-02 在独立 Docker Compose 项目、全新数据库及空素材目录中启动 Go API、入库 Worker 和 Python Agent。运行环境为 Windows 11、Go 1.27.4、Python 3.14.6、Node.js 24.16.0、MySQL 8.4、Redis 8.2 和 Milvus 3.0.5。视频为 24 秒的合成 H.264 MP4，包含两条 `mov_text` 内嵌字幕。使用真实 Milvus 和本地合成向量，联网及外部模型关闭。

| 检查 | 实际结果 |
| --- | --- |
| 启动和导入 | 空库迁移成功，工作区首页可打开，MP4 由真实队列处理 |
| 图文笔记 | 两章，两张可读取的 JPEG 原帧 |
| 索引和问答 | Milvus 发布 2 条向量。Python Agent 返回 2 条证据，逐条回查的时间与原字幕一致 |
| 编辑和导出 | 草稿从修订 1 更新至 2。ZIP 保留修改后的 Markdown、指向固定视频版本的时间链接以及两张逐字节一致的 JPEG |
| 删除和清理 | 删除后素材及笔记导出返回 404。后台一次清理成功，原文件移除，Milvus 对目标构建强一致查询为 0 条向量 |

[首次自动化检查记录](engineering-evidence/step-18-clean-room.json)

2026-12-03 用空库、真实 Redis 和 Milvus 3.0.5 重跑同一条链路。启用合成向量模式后，字幕入库自动创建索引构建任务，核验通过后自动投递发布任务。实测发布修订 1 含两条向量，问答回查两条原字幕证据，编辑后的 ZIP 保留两张原帧。删除后再次核验向量数为零。另用可控 Embedding 和 Milvus 夹具验证后台额度结算及发布重试。 [自动索引复测记录](engineering-evidence/step-18-automatic-index.json)

## 浏览器实操记录

2026-12-03 在同一台 Windows 电脑上使用独立的本机环境，真实运行 Redis、Milvus 和 Python Agent。临时账号由 API 准备，登录和用户操作通过浏览器页面执行。使用上节的 24 秒合成 MP4。

| 验收项 | 页面与结果 |
| --- | --- |
| 登录与导入 | 通过页面登录，选择本地 MP4，勾选图文笔记和问答索引，再点击「上传并确认」。播放器、两条内嵌字幕、两章图文笔记和问答索引均就绪 |
| 提问与追问 | 同一会话先提交 `Opening`，再提交 `Conclusion`。两轮分别显示对应的原字幕摘录 |
| 原始证据 | 问答引用和笔记结尾章节都能跳转到播放器的 22 秒。两张章节原帧在页面成功加载 |
| 编辑和刷新 | 修改标题和第一章正文，切换章节后输入仍保留。修复后，在进度流第一次结束约两秒后保存成功，接口返回 HTTP 200 并显示修订 2。刷新后重新读到修改，末章正文保留 |
| ZIP 导出 | 通过页面点击「导出笔记 ZIP」。实际下载含修订 2 的 `note.md`、`manifest.json` 和两张 JPEG。Markdown 保留修改、末章和固定版本的 22 秒跳转链接。JPEG 的 SHA-256 与本机原帧一致 |

首次保存得到 HTTP 503。日志显示同一 HTTP/1.1 连接中的进度流正常结束，复用该连接的请求却立刻取消。服务端此前为整个请求设置了读取期限，流结束时后台读取超时并取消了连接上下文。修复将读取期限限制在接收请求体时。回归测试覆盖空请求和读完请求体两种情形，确保流结束后复用同一连接仍可提交编辑。修复后在新建隔离环境中预置相同样片，通过页面完成重连、保存、刷新和导出复试。

```powershell
go test ./internal/apiserver -run '^TestRequestDeadlineKeepsHTTP11ConnectionUsable$' -count=1
```

## 复试准备

1. 使用独立检出、Docker Compose 项目名、空素材目录以及可用的独立端口。用项目脚本生成该检出下的 `.env`，配置 API、Agent、MySQL、Redis、Milvus 和 MinIO 的端口，设置共享的 `ASSET_STORAGE_DIR`。按后端说明迁移数据库、构建工作区，并启动 API、Worker 和 Python Agent。 [准备入口](preparation.md) [后端启动说明](../backend/README.md) [Agent 启动说明](../agent-service/README.md)
2. 用带内嵌字幕的 H.264 MP4 作为输入。可用下方命令生成与技术验证相同的两段素材。
3. 在 API 和 Worker 使用同一套索引配置。复试可显式设置 `QA_INDEX_SYNTHETIC=true` 并留空 Embedding 模型。导入时选择问答索引，字幕就绪后由队列构建并发布。 [自动索引配置](../backend/README.md#自动发布问答索引)

```powershell
. ./scripts/activate.ps1
$trial = Join-Path (Get-Location) '.local/acceptance-fixture'
New-Item -ItemType Directory -Force $trial | Out-Null
$captions = Join-Path $trial 'captions.srt'
@'
1
00:00:00,500 --> 00:00:01,500
Opening

2
00:00:22,000 --> 00:00:23,500
Conclusion
'@ | Set-Content -LiteralPath $captions -Encoding utf8
ffmpeg -nostdin -v error -f lavfi -i 'color=black:s=160x90:r=4:d=24' -i $captions `
  -map '0:v:0' -map '1:s:0' -vf "drawbox=x=0:y=0:w=iw:h=ih:color=white:t=fill:enable='gte(t,21)'" `
  -threads 2 -c:v libx264 -c:s mov_text (Join-Path $trial 'two-chapters.mp4')
```

## 试用任务

给使用者工作区地址、视频文件和任务列表。记录每步完成状态、实际耗时、求助点和可复现阻塞。使用者自行操作页面，准备人只记录。

1. 注册登录，从「导入素材」导入 MP4，选择图文笔记和问答索引，查看后台状态。
2. 打开已生成的图文笔记。点一条字幕或原帧的时间，核对播放位置。
3. 在当前素材问答输入 `Opening`，打开一个原视频依据，核对视频、原字幕和时间范围。
4. 打开「编辑笔记」，修改标题和第一章正文并保存。刷新，核对修改保留。
5. 下载「导出笔记 ZIP」。解压后打开 `note.md`，核对已保存修改、两张离线图片和带固定版本的时间链接。 [工作区说明](../web/README.md)
