# 开工准备包

## 当前阶段与依据

产品范围以 [v0.5](architecture-v0.5.md) 为准，可靠任务和发布机制沿用 [v0.4](architecture-v0.4.md)。本准备包包含基线契约、迁移、配置、基础设施与验证入口。各项设计增量随对应功能进入机器契约、数据库迁移和测试。

准备入口：

| 材料 | 用途 |
| --- | --- |
| [实施计划](implementation-plan.md) | 里程碑顺序、依赖与退出标准 |
| [数据模型](data-model.md) | 数据归属、约束、跨存储发布规则 |
| [接口约定](api-contract.md) | 身份、幂等、错误、分页、SSE、内部调用 |
| [任务状态](task-states.md) | 状态流转、取消、恢复与执行权 |
| [验收清单](acceptance.md) | 每条设计怎样提供证据 |
| [OpenAPI](../contracts/openapi.json) | 外部接口请求/响应结构，当前仅为契约 |
| [数据库迁移](../backend/migrations/000001_initial.up.sql) | 空开发数据库的首版表结构 |
| [评测准备](../evaluation/README.md) | 合成字幕、用例与评分边界 |
| [环境报告](environment-report.md) | 本次实际检查结果与待办 |

## 本地工具和基础设施

PowerShell 在仓库根目录执行：

```powershell
./scripts/setup.ps1
. ./scripts/activate.ps1
python scripts/check_preparation.py
./scripts/infra.ps1 -Action validate
./scripts/infra.ps1 -Action up
./scripts/infra.ps1 -Action smoke
python scripts/smoke_integrations.py
Push-Location backend
go run ./cmd/preparation-smoke
Pop-Location
```

工具未安装时，可执行 `python scripts/bootstrap_tools.py --go --ffmpeg`。脚本从 Go 官方和 Gyan 的 FFmpeg Windows 构建下载，并校验公布的 SHA256，只解压到 `.tools`，不修改系统 PATH。本次安装记录在 `deploy/toolchain-lock.json`。

准备工具安装：`python -m venv .venv`，随后 `.venv/Scripts/python.exe -m pip install -r requirements-prep.txt -r agent-service/requirements.txt`。本次实装版本由 `requirements-dev.lock.txt` 记录；重建可直接安装该锁文件。Python 版本与平台兼容性仍以实际安装结果为准。

`setup.ps1` 为开发环境生成随机密码和内部密钥，不覆盖已有 `.env`。模型供应商、模型名、Base URL 与 API Key 由用户在本地填写，不通过聊天粘贴密钥。不同供应商的转写、视觉、Embedding 与生成接口分别适配，不能仅填一个 URL 就假定全部兼容。

端口：MySQL 主机 13306（容器内 3306），Redis 6379，Milvus 19530/9091，MinIO 9000/9001，均只绑定 127.0.0.1。数据使用当前 Compose 项目的命名卷。停止用 `./scripts/infra.ps1 -Action down`，默认保留数据，不自动执行删卷或数据库回滚。

Compose 使用 MinIO 同时提供 Milvus 的独立内部存储桶与应用的 `video-assets` 桶。二者逻辑隔离；应用层删除不得操作 Milvus 内部桶。当前为本机开发部署，云端部署时另做网络、身份与资源配置。

## 下一阶段首条链路

先使用自带合成 SRT。注册用户后从合集导入项确认上传，事务写入 MySQL 任务与 Outbox。Go Worker 解析字幕，以固定测试向量构建 Milvus 索引。核验发布后，搜索结果回查 MySQL 权限。

测试向量只用于链路与故障测试，不能作为真实语义检索效果。开发时先接真实 Embedding，再补摘要/章节；实际运行时有效字幕就绪后，摘要/章节与索引构建分别执行，摘要不依赖 Milvus 成功。随后增加视频转写、视觉和多 Agent。

合集与导入契约验证可运行 `python scripts/build_contracts.py --check` 和 `python -m unittest discover -s scripts -p test_import_contract.py`。迁移测试使用隔离的本机 MySQL 实例。设置 `IMPORT_TEST_MYSQL_PORT`，需要时设置 `IMPORT_TEST_MYSQL_USER` 和 `IMPORT_TEST_MYSQL_PASSWORD`，再执行 `python -m unittest discover -s scripts -p test_import_migration.py`。该测试仅创建、使用和清理随机命名的测试库。

## 范围冻结

首版顺序遵循 [实施计划](implementation-plan.md)。本地上传闭环完成后试接 B 站单视频链接。全库综合问答和多平台导入属于后续增强。
