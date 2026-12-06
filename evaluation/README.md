# 评测用例与报告

`datasets/preparation-smoke.jsonl` 的 8 条用例与 `fixtures/cache-basics.srt` 均为自编合成材料，用于导入格式、引用范围、字幕无画面等链路检查。尚未执行真实 Agent 或模型评分，不代表产品准确率。

约束由 [用例契约](../contracts/eval-case.schema.json) 定义。导入时按 `asset_ref` 解析为当前用户素材，固定当时的视频版本、已发布字幕索引及已完成的原帧分析 ID。开发集和留出集按素材隔离。

[路线回归集](datasets/route-regression.jsonl) 有 30 条自编用例。字幕素材包括访谈、操作演示和英文图表讲解。前两项用于开发，英文素材用于留出验证。用例逐条标有预期原文、范围或拒答条件，来源均为 `synthetic_fixture`。真实授权素材的人工核验另行积累，人工核验后可用 `human_verified` 标注来源。

## 阶段 0：本地验收基线

在仓库根目录激活已准备好的项目环境，启动本机 Docker 和 Ollama，然后运行：

```powershell
. ./scripts/activate.ps1
python scripts/local_baseline.py
```

运行前需要缓存仓库 Compose 中锁定的镜像和 Go 依赖，并准备好 Go、FFmpeg、项目 Python 虚拟环境及 Ollama 的 `qwen2.5vl:3b`、`nomic-embed-text:latest`。验收命令直接使用本机镜像、缓存依赖和已安装的模型权重。

验收为每轮创建独立的 MySQL、Redis、Milvus、etcd、MinIO 和素材目录。它从自编 MP4 的内嵌字幕生成向量索引，让本地文本模型根据字幕回答并引用 500 毫秒处的原文，检查对应版本的授权播放范围请求，并生成摘要。模型端点固定为本机 Ollama，搜索与云端接口关闭，应用使用独立配置。结束时清理该轮 Docker 服务和卷。

结果写入被 Git 忽略的 `evaluation/reports/local-baseline-*.json`，记录 Git 版本和工作区状态、模型权重摘要、索引配置、Agent 图版本、提示词来源和各检查耗时。诊断日志位于 `.local/local-baseline/`。失败时命令返回非零退出码。此基线验证字幕、检索、问答和引用播放接口能否串起来。中文课程准确率、无字幕 ASR 和浏览器播放器的实际点击跳转需要各自的验证。

## 运行路线回归

1. 导入 [素材清单](fixtures/assets.json) 中的三个路线回归字幕，构建并发布各自的字幕索引。 [索引命令](../backend/README.md#构建发布和查询模型索引)
2. 在评测页导入 `route-regression.jsonl`，将 `library-interview`、`meter-demonstration` 和 `market-chart` 映射到对应素材 ID。
3. 为同一用例范围选择「三路对照」。每条路线使用相同的证据工具、检索及模型预算。初次回归可关闭联网。画面与联网开关可分别做单变量比较。
4. 逐例查看问答、引用和尝试，按用例评分条件保存回答正确性和引用支持度。可下载 CSV。

单 Agent 顺序运行一条决策路径。固定流程按顺序读取字幕和画面，动态协作按意图与时间线索委派并按需补查。三路共用摘录生成和模型补充配置。报告保留每项状态、用量和排队及执行时间。时间窗口覆盖和关键词匹配是诊断指标，正确性和证据支持度由人工审核记录。没有供应商价格或结算数据时，报告使用调用数和 token 分项。

