# 视频 AI 助手

面向长视频的“可追溯”问答与笔记服务：每条结论都能回到原视频的字幕或原帧；视频删除、移出合集或权限撤销后，旧引用立即失效。

## 实测结果（3 门真实课程，30 题）

- **混合检索**（开发集 n=10）：Hit@1 `0.125 → 0.625`，MRR@5 `0.29 → 0.67`。
- **相邻字幕扩展**（留出课程 n=10）：完整回答 `1/8 → 5/8`，引用支持率 `0.56 → 0.94`，错答率 `0.5 → 0`。
- **英文 + 画面**（第三门，10 题）：准确率 `0.70`，引用支持率 `0.91`，误答 `0`，拒答 `2/2`；两道画面题的 claim 都引用 `kind=frame` 的帧证据。
- **三路对照**（headline 10 题）：简单题上单 Agent / 固定流程 / 规则协作质量相同（0.70）；固定流程多 8 次工具调用、7 题 partial。
- **多 Agent 规划**（10 题协作压力集）：`planned` 0.80（10/10 成功），单 Agent / 规则 0.40；固定流程 0.80，但 20 次工具调用、3 题 partial；planned 26 次工具调用 / 7247 tokens。简单题仍走单 Agent，隐式视觉题由协调者决定取帧。详见 [三路对照与多 Agent 规划](docs/evaluation-routes.md)。
- **冲突处理**：10 秒合成样本里字幕 20%、画面 25%；`planned` 检出冲突并把两边写进答案，`single` 在没提“画面”的问法下只保留 20%。
- **代价**：执行 P50 `+30%`，token `+50%`；`qwen2.5vl:3b` 有一次运行 `6/10` 生成失败，换 `qwen3.5:4b` + JSON schema 后为 `0/10`。

方法与边界见 [真实课程评测摘要](docs/evaluation-summary.md)；headline 配置与可比性规则见 [评测口径](docs/evaluation-protocol.md)，逐题复核见 [复核表](docs/evaluation-review.md)。逐题报告和原始素材按设计留在本地，不进 git。

## 它解决什么问题

长视频不缺“总结”，缺的是三件事：这句话到底在哪一秒、哪一帧；视频删了以后旧答案还能不能引用；模型答不出来时会不会硬编。项目把这三件事做成后端不变量：

- **版本化证据**：每轮问答冻结索引清单、素材版本和成员顺序；引用按版本回查，删除/移出合集/撤权即时阻断，缓存和旧快照不能绕过。
- **发布前核验**：索引在隔离构建空间写入，核验 `expected_count` 后才切换发布指针；构建失败保留旧版本。
- **可靠任务**：事务 Outbox + 幂等键 + `SKIP LOCKED` 领取 + epoch fencing + deadline/租约续期/最大尝试次数；取消、迟到结果和 worker 中断都有明确边界。
- **成本治理**：模型调用做全局/用户/run 三级预占与结算，未知结果进入 `unknown` 对账状态。
- **受限外部访问**：联网默认关闭；搜索/抓取经服务端适配器，DNS 解析后逐 IP 校验，禁私网、环回和保留段。

## 架构

Go API + Go Worker + Python Agent（LangGraph）+ MySQL + Redis/Asynq + Milvus + 对象存储。Go 负责权限、范围、预算、发布与证据核验；Python 只在 Go 下发的素材范围和预算内做检索、视觉与作答。

详见 [v0.5 架构](docs/architecture-v0.5.md) 与 [v0.4 可靠性设计](docs/architecture-v0.4.md)；故障矩阵与混合负载证据见 [第 17 步工程验收](docs/engineering-step-17.md)。

## 快速开始

```powershell
./scripts/setup.ps1
. ./scripts/activate.ps1
./scripts/infra.ps1 -Action up

cd backend
go run ./cmd/api -migrate-only
go run ./cmd/api
# 另开一个终端处理入库任务
go run ./cmd/worker
```

浏览器打开 `http://127.0.0.1:8080`。模型密钥只写本地 `.env`；没有真实模型时，可以先用仓库自带的合成字幕跑通第一条入库链路。

演示配置建议在 `.env` 中打开：

```dotenv
TRANSCRIPT_HYBRID_SEARCH=true
TRANSCRIPT_CONTEXT_EXPANSION=true
TEXT_MODEL_GROUNDED_JSON_SCHEMA=true
```

## 验证

```powershell
cd backend
go test ./... -count=1 -timeout=20m
```

CI 会起 MySQL 8.4 + Redis 8.2 跑全量，并在 release job 里构建镜像、部署、smoke、演练 worker 接管。视频删除、迟到写入、撤权、额度对账等边界场景都有对应的集成测试。

## 状态

个人项目，未商用，没有真实用户数据；评测使用公开课程，原始字幕与逐题输出仅本地保存。项目按 Go 后端 / AI 应用后端两条线维护，范围与取舍见 [项目定位](docs/architecture-v0.5.md)。

## 技术栈

Go 1.27 / Gin / GORM / Asynq / MySQL 8.4 / Redis 8.2 / Milvus / Python 3.14 / FastAPI / LangGraph / Ollama / TypeScript。
