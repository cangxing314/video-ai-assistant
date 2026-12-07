# 三路对照与多 Agent 规划（阶段 3）

## 3a：简单题上没有协作收益（headline 10 题）

对象：`BV1GYas6zEhu` 第三门课 headline 10 题，dense、无 hybrid/context、`qwen3.5:4b` + `qwen2.5vl:3b`。

| 路线 | accuracy | claim support | false answer | 运行状态 | tool calls | tokens | 执行 P50/P95 (ms) |
|---|---:|---:|---:|---|---:|---:|---:|
| `single` | 0.70 | 0.909 | 0/2 | 10 succeeded | 12 | 3729 | 1205 / 2759 |
| `fixed` | 0.70 | 0.909 | 0/2 | 3 succeeded + **7 partial** | **20** | 3759 | 1032 / 2453 |
| `multi`（规则） | 0.70 | 0.909 | 0/2 | 10 succeeded | 12 | 3729 | 1015 / 2662 |

结论：这组题只有 2 道画面题、0 个冲突，协作路径没有被考到；`fixed` 多 8 次工具调用且 7 题 partial，没有质量收益。**简单题应走 `single` 短路径。** 本节是 no-context 对照；新 headline 改为 context-only 后是 0.90 / 1.0，见 [评测摘要](evaluation-summary.md)。

## 3b：协作压力集上，planned 明显优于 single / 规则

为考“什么时候该取画面”，另建 10 题压力集（同课程）：

- **5 道隐式视觉题**：题面有 `At 05:45` 时间点，但**不含** “frame / 画面 / 图表”字样；答案只在 BST 帧里（30、80、50、20、70），字幕没有。
- 2 道文本题（BST 规则、leaf）。
- 1 道显式视觉题（framed top node）。
- 2 道应拒答题（红黑树、B+ 树）。

`planned` 路线让文本模型只做三个受限决策：`use_visual`、`rewrite_query`、`follow_up`；程序校验 JSON，失败回退规则；Go 仍控制检索范围、工具和预算。Web 评测页的路线选择已加入“模型规划”，可与单 Agent / 固定流程 / 动态协作一起跑。

| 路线 | accuracy | false refusal | 运行状态 | tool calls | tokens | 执行 P50/P95 (ms) |
|---|---:|---:|---|---:|---:|---:|
| `single` | **0.40** | 1/8 | 10 succeeded | 11 | 3496 | 1342 / 3565 |
| `fixed` | **0.80** | 0/8 | 7 succeeded + **3 partial** | **20** | 3721 | 1629 / 2933 |
| `multi`（规则） | **0.40** | 1/8 | 10 succeeded | 11 | 3496 | 1474 / 2621 |
| `planned` | **0.80** | 0/8 | **10 succeeded** | 26 | 7247 | 2128 / 4346 |

`planned` 早期两次是 0.70 / 0.80，且有 3 题 `partially_succeeded`：planner 把“BST 规则”“红黑树复杂度”也判成需要画面，visual 角色报 `no_saved_frame_observations`。收紧 prompt（定义/规则/复杂度不取帧）后，最后一次 **10/10 成功、0.80**；表中用这次干净运行，同时保留早期 partial 的记录，不隐藏。

### 逐题看协作到底值在哪

| 题 | single / 规则 | planned | 说明 |
|---|---|---|---|
| 5 道隐式视觉（30/80/50/20/70） | **0/5** | **4/5**（另一次 3/5） | planned 主动取帧；single/规则只看字幕，答“值比 50 小”“未提及” |
| BST 规则 | 0 | 0 | 两边都只答左子树，缺右子树；模型能力限制 |
| leaf | 1 | 1 | 文本题，不需要画面 |
| 显式 frame | 1 | 1 | 题面有 frame，规则也会取帧 |
| 2 道拒答 | 2 | 2 | 两边都正确拒答 |

**净效果：planned 用 +15 次工具调用、约 +3.7k tokens，把 5 道隐式视觉题从 0/5 提到 4/5；`fixed` 也能到 4/5，但只用 20 次工具调用、3 题 partial。** planned 不是“更便宜”，它买到的是“按需取帧 + 可解释的计划 + 10/10 成功”；`fixed` 是“全部取帧”的上界。

## 3c：冲突样本，planned 检出 single 漏掉的 20% vs 25%

另造一个 10 秒合成样本：字幕写 `Conversion rate: 20%`，画面写 `Conversion rate: 25%`，帧在 4s / 6s。4 道题：冲突问法、显式画面问法、纯字幕问法、应拒答。

| 路线 | `conflict-rate` 取帧 | conflicts | 答案 |
|---|---|---:|---|
| `single` | 否（题面没提“画面”） | **0** | 只有 20% |
| `planned` | 是 | **1** | 20% + “字幕 20%，画面 25%” |

planned 的 visual 角色拿到 25%，`compare_observations` 检出冲突；Go 侧再把冲突写成一条带 `transcript + frame` 两个来源的 claim。single 不取帧时只看得到 20%，冲突根本不会出现。

注意：`conflict-slide` 因为题面有 “screen”，single 也会取帧、也能检出冲突；差距只在“没提画面但需要看画面”的问法。早期 `conflict-narration` 上 planner 误取了帧，产生了多余冲突；加入“narration / 字幕 / 口播 → 不取帧”的程序校验后，最后一次 `frames=0、conflicts=0`，多余冲突消失。`follow_up` 在这组题里没有被 planner 触发；`follow_up=true` 的补查路径由单测覆盖（26 项 Python 测试）。这是链路验证，不是准确率基准。

## 为什么这不是“模型变强了”

`single`、`fixed`、`multi`、`planned` 用**同一个** `qwen3.5:4b`、同一检索、同一证据池、同一预算；唯一变量是**编排决策**：

- `single` / 规则 `multi`：题干没有 “frame” 关键词 → 不取帧 → 缺证据；
- `fixed`：所有题都取帧 → 有证据，但文本题也取，浪费且 3 题 partial；
- `planned`：模型判断“50 的左子节点”需要看树图，“leaf 是什么”不需要 → 只在该取的时候取。planner 现在是 Go 的内部工具，模型调用走 Go 的配额和计量；Python 只接收校验后的计划。

## 边界

- n=10，单门英文课；压力集是**为协作构造**的，不是随机样本。
- 评分为**关键词自动判分**，用于路线对照；headline 的 10 题仍是人工 rubric。
- `planned` 的 planner 已收进 Go：`POST /internal/v1/runs/:id/tools/plan`，模型调用走 Go 的配额/计量，Python 只拿计划；计划校验失败时回退规则。
- planned 早期 3 题 `partially_succeeded` 的原因是“定义/复杂度题误取帧”；收紧 prompt 后最后一次 10/10 成功。早期 partial 保留在记录里，不覆盖。
- 纯口播题（narration / 字幕 / 口播）由程序强制 `use_visual=false`，不依赖 4B planner 的判断。
- Q3 只答 “parent is root” 没给 50，Q6 只答左子树；这是 4B 模型的能力上限，不是编排问题。
- 规划决策有波动（Q5 曾答“root is at the top”）；最后一次干净运行是 0.80，不把单次最好值当稳定值。

## 结论

- **简单题**：`single`，不付协作成本。
- **隐式视觉 / 多跳 / 需要判断“要不要看图”的题**：`planned`，用模型规划把 0.40 提到 **0.80**；代价是 26 次工具调用 / 7247 tokens。
- **`fixed` 不是默认**：它是“所有题都取帧”的上界，20 次工具调用、3 题 partial；`planned` 质量相同但更贵，买到的是 10/10 成功和按需取帧。
- 这条 `planned` 路线就是视频助手要展示的“多 Agent 作用”：不是四个角色都调一遍，而是**协调者决定谁上场、什么时候上场**。
