# Python Agent 服务实施入口

四个角色在同一个服务中运行，分别负责协调、内容研究、视觉和知识整理。Go 管理轮次和素材权限，FastAPI 接收 Go 的执行交接，LangGraph 负责图执行。

## 本地验证

通过进程环境传入与 Go 相同的 `INTERNAL_SERVICE_TOKEN`。在仓库根目录执行以下命令，启动仅监听本机的服务。

```powershell
Push-Location agent-service
..\.venv\Scripts\python.exe -m uvicorn app.main:create_app --factory --host 127.0.0.1 --port 8000
Pop-Location
```

`GET /health/live` 检查服务进程。Go 从 MySQL 读取轮次并通过 `POST /internal/v1/runs/validate` 校验交接。参见 [内部执行契约](../docs/api-contract.md#内部执行与工具契约)。

Python 的 `GoToolsClient` 使用同一凭证调用 Go 字幕检索，返回按素材组织的检索覆盖和命中。调用接受轮次交接、稳定步骤键和检索词。Go 从已保存的轮次确定素材、索引和预算。

`POST /internal/v1/runs/execute` 根据轮次保存的图版本执行。`text-fact-v1` 返回检索覆盖和证据，`text-fact-v2` 同时组织摘录式回答。`collaborative-qa-v1` 由协调、内容研究、视觉、知识整理四角色按问题需要分工，利用 Go 已保存的画面分析进行图文对照。明确的同名数值冲突最多触发一轮补查。当前回答为摘录和已保存观察。Python 使用 `GO_TOOLS_BASE_URL` 指向 Go 服务，默认值为 `http://127.0.0.1:8080`。

在本目录运行 `..\.venv\Scripts\python.exe -m unittest discover -s tests`，可验证鉴权、角色依赖和图结果。Go 集成测试在设置 `AGENT_TEST_PYTHON` 为虚拟环境 Python 的绝对路径后会启动临时 Python 服务，验证从提交问题到结果发布的完整路径。设置 `AGENT_TEST_URL` 和同一凭证可单独联调 Go 的交接校验客户端。依赖的已验证版本记录在 [锁文件](../requirements-dev.lock.txt)。

