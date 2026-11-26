# Go 后端实施入口

Go 模块为 `videoassistant/backend`。当前提供存活与就绪检查、注册登录、合集与成员管理，以及 MP4、SRT、VTT 的上传与确认。确认会创建待执行任务和 Outbox 记录。

## 启动

在 GoLand 中从仓库根目录打开项目，使用 `backend` 作为 Run Configuration 的工作目录。MySQL 运行后，在该目录执行：

```powershell
go run ./cmd/api -migrate-only
go run ./cmd/api
```

服务启动后，从另一个终端查看数据库就绪状态。

```powershell
Invoke-RestMethod http://127.0.0.1:8080/health/ready
```

Redis 可用后，从 `backend` 启动处理进程。默认运行投递、巡检和入库 Worker。分别启动可使用 `-role dispatch` 与 `-role ingest`。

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

API 和入库 Worker 需要读取同一个本地文件目录。确认返回的 `task_ids` 可用于查询、取消和重试。当前 Worker 启动第一个源文件验证阶段，并把验证结果和任务终态一并提交。运行真实投递故障测试时，在 MySQL 测试配置之外设置 `TASK_TEST_REDIS_PORT`，指向独立的本机测试 Redis。

接口路径和数据结构见 [OpenAPI](../contracts/openapi.json)。数据库集成测试使用独立的本机 MySQL 实例。在 `backend` 目录设置 `API_TEST_MYSQL_PORT`，按需设置 `API_TEST_MYSQL_USER` 与 `API_TEST_MYSQL_PASSWORD`，再运行 `go test ./...`。测试账户需能创建并清理随机命名的测试库。

