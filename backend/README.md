# Go 后端实施入口

Go 模块为 `videoassistant/backend`。当前提供存活与就绪检查、注册登录、合集与成员管理。视频上传、批量确认和 Worker 位于后续步骤。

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

默认读取仓库根目录 `.env`，进程环境变量优先。默认仅监听 `127.0.0.1`，端口来自 `API_PORT`。迁移命令在空库依次执行所有版本，在 Compose 已初始化的 000001 库中登记基线后应用后续版本。迁移历史记录校验和及执行状态，遇到中途失败应先核对数据库状态，再处理该版本。

## 请求怎样执行

1. Gin 路由读取 JSON，为每个请求生成 `X-Request-ID`。访问日志记录路由、状态和耗时。
2. 注册保存密码哈希。登录校验密码，签发短期 JWT。合集请求先验证 JWT 签名、有效期和当前账号状态。
3. 合集服务验证标题、分页和幂等键。Repository 把用户 ID 带入查询，查不到自己的资源就返回 404。成员写入同时核实视频归属。
4. 修改排序时锁定合集行，检查 `revision`，在事务中搬移占用的位置后更新版本。旧版本返回 409，保留批量导入预留的空位。

接口路径和数据结构见 [OpenAPI](../contracts/openapi.json)。数据库集成测试使用独立的本机 MySQL 实例。在 `backend` 目录设置 `API_TEST_MYSQL_PORT`，按需设置 `API_TEST_MYSQL_USER` 与 `API_TEST_MYSQL_PASSWORD`，再运行 `go test ./...`。测试账户需能创建并清理随机命名的测试库。

