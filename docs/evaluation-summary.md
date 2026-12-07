# 真实课程评测摘要（阶段 1–2）

> 目的：用可复现的对照说明“检索、上下文、模型选择”各自带来多少收益，而不是只展示功能。
> 范围：3 门 B 站公开课程，共 30 题（2 门中文 + 1 门英文；含 2 道画面题），按课程隔离开发集/留出集；本地 ASR + 本地 Ollama 模型，未调用云端模型。
> 详细方法与逐题产物见 [评测说明](../evaluation/README.md)。
> Headline 口径：第三门课、dense 检索 + 相邻字幕上下文、不开 hybrid、`qwen3.5:4b` + `qwen2.5vl:3b`；定义见 [评测口径](evaluation-protocol.md)，逐题复核见 [复核表](evaluation-review.md)。

## 数据与口径

| 项 | 值 |
|---|---|
| 开发集 | `BV1Bvem6WERT`（GitHub 使用讲解，中文），10 题，其中 2 题应拒答 |
| 留出集 | `BV1HW4y1n7BF`（Go 入门，中文），10 题，其中 2 题应拒答；开发期未使用 |
| 英文开发集 | `BV1GYas6zEhu`（freeCodeCamp Tree，P25，6:28），10 题：3 术语 + 3 多段 + 2 画面 + 2 拒答 |
| 题目来源 | `transcript_derived`：按本地 ASR 转写编题，未做逐段人工校对 |
| 转写 | `faster-whisper-small`，本机 CPU |
| 模型 | `qwen2.5vl:3b`、`qwen3.5:4b`（Ollama），`nomic-embed-text` |
| 检索 | Milvus 稠密检索；混合检索为 BM25 + 稠密 RRF，最多扫描 4000 条已发布字幕 |
| 评分 | 作者按固定 rubric 逐题评 `correct/partial/incorrect`；claim 级标注 `supported` 与 `evidence_ids` |

指标定义：

- **Hit@K**：前 K 条结果中是否至少命中一段标注证据区间。
- **Recall@K**：命中的标注证据区间占该题全部参考区间的比例。
- **MRR@5**：首个相关结果排名的倒数均值。
- **claim support**：回答中每条主张是否被其引用证据支持的比例。
- **false answer**：应拒答题却给出答案的比例。

## 结果

### 1. 稠密检索 vs 混合检索（开发集，n=10）

| 指标 | 稠密 | 混合 | 变化 |
|---|---:|---:|---:|
| Hit@1 | 0.125 | 0.625 | +0.500 |
| Hit@5 | 0.625 | 0.750 | +0.125 |
| Recall@5 | 0.4375 | 0.5625 | +0.125 |
| MRR@5 | 0.2917 | 0.6667 | +0.375 |
| 完整正确 | 0 | 1 | +1 |

说明：这一轮使用 `qwen2.5vl:3b`，稠密运行 4/10、混合运行 6/10 生成失败（JSON/schema 兼容问题），因此**回答质量列只作参考，检索列才是主结论**。换 `qwen3.5:4b` + grounded JSON schema + no-think 后生成失败降为 0，但那是另一组变量，未合并进本表。

### 2. 相邻字幕扩展（单变量）

开发集：

| 指标 | 不扩展 | 扩展 | 变化 |
|---|---:|---:|---:|
| 可答题完整回答 | 2/8 | 5/8 | +3 |
| 应拒答正确拒答 | 2/2 | 2/2 | 0 |
| 总正确 | 4/10 | 7/10 | +3 |
| 参考区间覆盖 | 0.5625 | 0.8125 | +0.250 |
| 平均送入字幕条数 | 5 | 14.25 | +9.25 |
| 执行 P50 / P95 (ms) | 1688 / 2059 | 2136 / 2853 | +26% / +39% |

留出集（`BV1HW4y1n7BF`，开发期未使用）：

| 指标 | 不扩展 | 扩展 | 变化 |
|---|---:|---:|---:|
| 可答题完整回答 | 1/8 | 5/8 | +4 |
| 应拒答正确拒答 | 1/2 | 2/2 | +1 |
| 总正确 | 2/10 | 7/10 | +5 |
| 正确率 | 0.20 | 0.70 | +0.50 |
| claim support | 0.5625 | 0.9412 | +0.379 |
| false answer | 0.50 | 0.00 | −0.50 |
| 检索参考覆盖 | 0.75 | 0.75 | 0 |
| 模型可见上下文覆盖 | 0.75 | 0.875 | +0.125 |
| 平均送入字幕条数 | 5 | 12.875 | +7.875 |
| token | 3289 | 4950 | +50.5% |
| 执行 P50 / P95 (ms) | 1653 / 2109 | 2149 / 3150 | +30% / +49% |

关键点：**检索覆盖没变（0.75），变的是模型实际看到的上下文（0.75→0.875）**。收益来自“把相邻证据送进模型”，不是“检索变准了”。留出集上错答从 4 题降到 0 题，说明扩展同时改善了“该拒答时拒答”。

### 3. 模型对照（同一开发集与检索配置）

| 配置 | 生成失败 | 完整正确 | 正确拒答 |
|---|---:|---:|---:|
| `qwen2.5vl:3b`（一次运行） | 6/10 | 1 | 0/2 |
| `qwen2.5vl:3b`（另一次运行） | 0/10 | 2 | 0/2 |
| `qwen3.5:4b` + JSON schema + no-think | 0/10 | 2 | 2/2 |

结论：小视觉模型在结构化回答上不稳定；换文本模型 + 强制 JSON schema 后，生成失败和误答都消失。模型选择本身就是一个独立变量，不能和检索/上下文混在一起报。

### 4. 第三门课：英文 + 画面（development，n=10）

课程：freeCodeCamp《Tree》P25（6:28，1080p，内嵌英文字幕）。文本模型 `qwen3.5:4b` + JSON schema + no-think，视觉 OCR 用 `qwen2.5vl:3b`。

| 指标 | 值 |
|---|---:|
| 完整正确 | 9/10 |
| 准确率 | 0.90 |
| claim support | 11/11 = 1.0 |
| 误答（应拒答却回答） | 0/2 |
| 误拒（可答却拒答） | 0/8 |
| 生成失败 | 0/10 |

本表是 **headline 配置**：dense 检索 + 相邻字幕上下文，不开 hybrid。复跑两次均为 **0.90 / 1.0**，claim 逐字一致。只加 context、不动 hybrid 后，Q5（tangled/meaningless）和 Q6（左小右大 + 猜数）被补全，从 0.70 升到 0.90；Q4 仍缺“set 只存 key、不存 value”，是 partial。hybrid+context 的对照结果是 0.70 / 0.923 / false answer 0.5（Q10），不作为 headline，原因和可比性规则见 [评测口径](evaluation-protocol.md)。

画面链路：两帧 OCR 都正确（`ROOT / PARENT / LEAF...` 与 `50 / BST / 30 / 20 / 40 / 70 / 60 / 80`），`visual` 角色均为 `completed`，`frame_count=1`。修复后第 7 题（04:25 顶部标签）答“root”、第 8 题（05:45 顶部数字）答“50”，两条 claim 都引用 `kind=frame` 的帧证据；organizer 现在把帧 OCR 作为 excerpt 送入 grounded 生成，Go 侧再校验该帧属于本轮。**画面证据已参与作答**。

补充：这门课作为开发集使用，不与前两门的留出集直接比较；拒答从上一轮的 0/2 提升到 2/2，说明模型选择（`qwen2.5vl:3b` → `qwen3.5:4b`）是独立且关键的变量。

### 5. 三路对照（no-context，n=10）

`single`（一个 graph 节点 + 同一套工具）、`fixed`（固定 research→visual，所有题取画面）、`multi`（规则触发 + 一次冲突补查）三路的 accuracy 都是 0.70、claim support 都是 0.909、误答都是 0。`fixed` 多 8 次工具调用、7 题 `partially_succeeded`，没有质量收益；`multi` 与 `single` 成本相同（12 次工具调用、3729 tokens），因为本题集只有 2 道画面题、0 个冲突。

结论：**简单题默认 `single` 短路径**；`fixed` 只作“所有题都取画面”的上界；规则 `multi` 在这组题上没有收益。

### 6. 多 Agent 规划（协作压力集，n=10）

另建一组 10 题压力集：5 道题面有 `At 05:45`、但**不含** “frame / 画面 / 图表”字样的隐式视觉题，2 道文本题，1 道显式 frame 题，2 道应拒答题。

| 路线 | accuracy | false refusal | 运行状态 | tool calls | tokens |
|---|---:|---:|---|---:|---:|
| `single` | 0.40 | 1/8 | 10 succeeded | 11 | 3496 |
| `fixed` | 0.80 | 0/8 | 7 succeeded + 3 partial | 20 | 3721 |
| `multi`（规则） | 0.40 | 1/8 | 10 succeeded | 11 | 3496 |
| `planned` | **0.80** | 0/8 | 10 succeeded | 26 | 7247 |

同一模型、同一检索、同一预算，唯一变量是编排。planned 用 +15 次工具调用、约 +3.7k tokens，把 5 道隐式视觉题从 0/5 提到 4/5；fixed 也能到 4/5，但只用 20 次工具调用并产生 3 题 partial。planned 早期曾因 planner 对“定义/复杂度”题误取帧出现 3 题 partial，收紧 prompt 后最后一次 10/10 成功；早期 partial 保留在记录里，不覆盖。

结论：**隐式视觉 / 多跳题走 `planned`，简单题走 `single`**。这组评分是关键词自动判分，只用于路线对照，不是 headline 的人工评分。详见 [三路对照与多 Agent 规划](evaluation-routes.md)。

另有一个 10 秒合成冲突样本：字幕 20%、画面 25%。`planned` 检出 1 个冲突，并把“字幕 20%、画面 25%”写成带两个来源的 claim；`single` 在题面没提“画面”时只看得到 20%。这是链路验证，不是准确率基准。

## 边界与限制

- **样本小**：每门课 10 题，共 30 题；只能当方向性结论，不能当产品准确率。
- **标注口径**：题目由转写编成，尚未做逐段人工校对；CER 未完成（缺少人工参考，不用 ASR 冒充人工真值）；评分为作者 rubric + AI 二次核对，尚无第二人签字。
- **题材有限**：前两门是中文技术课；第三门是英文 6:28 短片，补了画面题但还没补代码/图表类；画面题已验证“帧 OCR 进入 grounded 回答”，但自动找帧、长视频和多图推理仍未覆盖。
- **模型小**：3B/4B 本地模型，不能外推到生产级模型。
- **时长**：未测 45 分钟视频；当前默认上限 30 分钟 / 500 MiB。
- **报告位置**：逐题报告和原始字幕在本地 `evaluation/reports/`、`evaluation/local/`，按设计不进 git；本文件只保留聚合指标。

## 复现

```powershell
# 需要有本地课程清单与已校对/已转写素材（私有）
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split development --hybrid-search --grounded-json-schema --text-model qwen3.5:4b --grounded-no-think
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split holdout --hybrid-search --grounded-json-schema --text-model qwen3.5:4b --grounded-no-think --transcript-context

# 第三门（英文 + 画面）：文本 qwen3.5:4b，视觉 qwen2.5vl:3b
$env:VISION_MODEL_NAME = "qwen2.5vl:3b"
python scripts/local_course_evaluation.py --manifest evaluation/local/BV1GYas6zEhu/course.json --split development --grounded-json-schema --grounded-no-think --text-model qwen3.5:4b

python scripts/course_metrics.py --review <报告路径> <已填写的评分文件路径>
```
