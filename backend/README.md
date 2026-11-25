# Go 后端实施入口

模块名暂为 `videoassistant/backend`，远程仓库地址确定后可统一调整。

首个里程碑：字幕文件上传确认 → MySQL任务/Outbox → Go Worker → 片段 → Milvus构建验证与发布 → 基础搜索。随后接自动摘要与当前视频问答。

目录按 `cmd/api`、`cmd/worker`、`internal/{auth,assets,ingest,search,runs,notes,evaluation,queue,outbox,storage,modelclient}` 分模块。准备阶段先提供迁移、契约与依赖锁；业务代码尚未实现。

迁移 `000001_initial.up.sql` 只用于新建开发数据库，已有数据库通过版本化迁移升级。不要靠修改旧迁移来升级已初始化的数据库，不自动执行回滚/删除数据卷。

