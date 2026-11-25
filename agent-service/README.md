# Python Agent 服务实施入口

四角色：协调、内容研究、视觉、知识整理。FastAPI 接收 Go 下发的 run、epoch、素材快照、限额和内部凭证，LangGraph 管图执行，Go 管业务生命周期。

准备阶段通过 `scripts/smoke_integrations.py` 验证 Redis 检查点与 Milvus 的基础能力；不需要真实模型密钥。依赖以仓库的 `requirements-dev.lock.txt` 记录本次实际安装结果。

后续实现 `app/api`、`graphs`、`agents`、`tools`、`schemas`、`evaluation`。模型调用通过供应商适配器接入，不能把所有供应商视作同一种请求/响应格式。

