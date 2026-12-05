# 单机预发布与回滚

GitHub Actions 在推送和 PR 上运行 Go、TypeScript、Python 检查。发布验证作业再从同一提交构建应用镜像，在干净的 Compose 项目中测试上传、后台处理、带证据问答和笔记导出。 [检查工作流](../.github/workflows/verify.yml)

## 部署

在仓库根目录运行。预发布使用独立的 Compose 项目名和环境文件。可以从 `.env.example` 创建该文件，填入独立凭证和未占用的 API、MySQL、Redis、Milvus、MinIO 宿主端口。若更改 `API_PORT`，同时设置匹配的 `PUBLIC_API_URL`。应用通过 Compose 网络连接依赖，端口映射仅监听本机。

```powershell
$revision = git rev-parse HEAD
$releaseEnv = '.local/rehearsal.env'
python scripts/release.py build $revision
python scripts/release.py deploy $revision --env-file $releaseEnv --project video-rehearsal --migrate
```

镜像使用提交快照，工作区里的未提交文件不会进入镜像。两个应用镜像包含相同的提交标签，Go 镜像提供 API、投递和入库进程。Agent 与 API 共享网络命名空间，通过回环地址通信。API 与 Worker 在同一主机使用同一个 Compose 素材卷。通过 `--workers 2` 启动两个入库 Worker。

首次部署或升级数据库时使用 `--migrate`。应用切换前会用目标镜像检查迁移记录。数据库迁移应先在预发布验证。已有环境涉及迁移时应另行安排备份、兼容性验证和停机窗口。

## 回滚演练

在独立的预发布环境启用 `QA_INDEX_SYNTHETIC=true`。主机需有 FFmpeg。以下烟测会创建一次性账号和一条 24 秒合成视频，状态文件保留测试账号凭证，放在忽略跟踪的本地目录。

```powershell
$origin = 'http://127.0.0.1:8080'
$state = '.local/rehearsal-smoke.json'
python scripts/release_smoke.py $origin --state $state
```

保留已验证版本的两个镜像及完整 SHA。使用另一个具有相同数据库迁移历史的修订部署，再切回先前的 SHA。回滚时省略 `--migrate`，复用该项目的数据库和素材卷。目标镜像不兼容当前数据库迁移历史时，脚本会在替换应用容器前终止。

```powershell
python scripts/release.py deploy $previousRevision --env-file $releaseEnv --project video-rehearsal
python scripts/release_smoke.py $origin --state $state --verify-saved
```

如果故障版本已经执行了旧镜像无法识别的迁移，可发布兼容当前数据库的修复版本。需要还原数据库时，按备份恢复流程处理数据库和对应素材状态。镜像切换不会反向执行迁移。

## 双 Worker 故障演练

在独立预发布中先部署一个常规入库 Worker，并完成上面的烟测。演练将额外启动一个可控的入库 Worker，让它领取 MP4 后停在 FFmpeg，再恢复常规 Worker，提交一批字幕和一次在线问答，最后强制终止测试 Worker。检查租约到期后另一个 Worker 接管、源文件校验产物只写入一份，并记录问答排队时间。脚本会移除临时 Worker 并恢复常规 Worker。

```powershell
$env:RELEASE_REVISION = $revision
python scripts/worker_rehearsal.py $origin --env-file $releaseEnv --project video-rehearsal --state $state
```

脚本使用预发布 Compose 默认的 9092 指标端口。实际扩容时用 `deploy --workers 2` 启动两个常规入库 Worker。 [运行观测](operations.md)
