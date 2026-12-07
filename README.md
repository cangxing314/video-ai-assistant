# 通用视频 AI 助手

Go 后端优先的视频助手。当前已实现素材导入、后台处理、字幕检索、摘要、原帧分析与初版图文笔记。后续四角色多 Agent 将支持视频和合集证据问答。 [视频素材工作区](web/README.md)

支持目标包括合集与批量导入、按需生成摘要/要点/章节和图文笔记、带原始证据的单视频或合集问答、Markdown 与图片导出，以及数据管理和评测。

产品范围以 [v0.5 架构](docs/architecture-v0.5.md) 为准，后端可靠性沿用 [v0.4 设计](docs/architecture-v0.4.md)，交付遵循 [后端与多 Agent 验收标准](docs/engineering-quality.md)。

## 开工入口

1. 阅读 [准备工作与当前状态](docs/preparation.md)、[实施顺序](docs/implementation-plan.md)。
2. 用 GoLand 打开仓库根目录，Go 模块位于 `backend`。按 [接口说明](docs/api-contract.md) 和 [数据说明](docs/data-model.md) 对照 [当前 OpenAPI](contracts/openapi.json) 与初始化迁移，在对应功能实现前补齐机器契约和增量迁移。
3. PowerShell 执行 `./scripts/setup.ps1`，创建本地配置，不覆盖现有 `.env`。
4. 在当前 PowerShell 执行 `. ./scripts/activate.ps1`，启用项目内工具与缓存路径。
5. 执行 `python scripts/check_preparation.py` 验证准备材料。
6. Docker 引擎可用后执行 `./scripts/infra.ps1 -Action up`；使用 `-Action smoke` 核验基础设施。
7. 在 `backend` 目录迁移并启动 API。命令见 [Go 后端启动说明](backend/README.md)。

模型密钥只填写本地 `.env`，不要提交。没有真实模型时，先使用仓库自带的合成字幕完成第一条入库链路。

基础设施启动不等于业务系统完成。验收依据见 [验收清单](docs/acceptance.md)；当前执行结果见 [环境报告](docs/environment-report.md)。

预发布使用完整提交 SHA 构建应用镜像，并在隔离的 Compose 项目中运行。操作和回滚见 [发布演练](docs/release.md)。
