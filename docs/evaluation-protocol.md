# 评测口径（2026-12-07 冻结）

后续换模型、换检索、换 prompt，都按这份口径对比；不要在同一张表里混不同配置。

## 1. Headline 配置

| 项 | 值 |
|---|---|
| 数据集 | `BV1GYas6zEhu`（freeCodeCamp《Tree》P25，6:28，英文），10 题，development |
| 文本模型 | `qwen3.5:4b`（Ollama，grounded JSON schema，no-think） |
| 视觉模型 | `qwen2.5vl:3b`（Ollama，帧 OCR） |
| 检索 | Milvus dense top-5；**不启用** hybrid；**不启用** transcript context |
| 帧证据 | Go 侧最多 3 帧，`kind=frame`，并校验帧属于本轮 |
| 评分 | 作者按固定 rubric 逐题；AI 二次核对；尚无第二人签字 |
| 报告 | `course-evaluation-20f958baae36.json` / `.reviewed.json` / `.metrics.json` |

**Headline 数字**：accuracy **0.70（7/10）**，claim support **10/11 = 0.909**，false answer **0/2**，false refusal **0/8**。

## 2. 为什么冻结这个配置

- **可复现**：文本、视觉、embedding、ASR 全本地（Ollama + nomic + faster-whisper），不依赖云端模型版本。
- **单变量**：数据集、prompt、检索、上下文全部固定；以后换模型只改一个变量。
- **混合检索+上下文在同课程上没有提高总体准确率**（仍是 0.70），并引入了 1 个误答；它保留为可选实验，不做默认。
- 中文留出集上上下文扩展有明确收益（0.2 → 0.7），说明它是**语言/语料相关**，不能默认全开。
- **Agent 路线按题分流**：简单题默认 `single`；隐式视觉/多跳题走 `planned`（协调者只决定是否取画面、是否改写检索、是否补查一次，程序校验，失败回退规则）。协作压力集上 planned 0.80 vs single/规则 0.40；`fixed` 0.80 但多 4 次工具调用、3 题 partial。详见 [三路对照与多 Agent 规划](evaluation-routes.md)。

## 3. 对照实验（不作为 headline）

| 配置 | accuracy | claim support | false answer |
|---|---:|---:|---:|
| baseline（dense，无 context） | 0.70 | 0.909 | 0 |
| + hybrid + transcript context | 0.70 | 0.923 | **0.5（Q10）** |

这次变化里：Q5 从 partial 变 complete，但 Q4 的 top-5 覆盖从 0.5 掉到 0，Q10 把 “one massive living tree” 当成答案。**不能把这组变化归因于模型**，它同时变了检索和上下文两个变量。

## 4. 指标定义

- **accuracy** = correct / 10；partial 和 incorrect 都记 0。
- **claim support** = supported claims / 全部 claims。
- **false answer** = 应拒答题中回答了的比例（分母 2）。
- **false refusal** = 可答题中拒答的比例（分母 8）。

## 5. 可比性规则

- 同一数据集、split、prompt、检索配置、评分口径；**一次只改一个变量**。
- 新模型 = 新 report + 新 review；不要和旧数字混在同一列。
- 记录 model、日期、revision、report id；云端模型记录版本/日期，避免供应商升级后无法复现。
- 换 ASR 要重转写 + 重建索引；换 embedding 要重建集合；只换文本模型不用重建。

## 6. 已知失败模式

- **Q4**：claims 给出了“去重”的结论，但缺 “only keys / no values” 和 “same key cannot exist twice” 的机制；检索覆盖 0.5。
- **Q6**：BST 规则只答了左子树，缺右子树和 50 折半；partial。
- **Q10**：baseline 正确拒答；+hybrid+context 误答 “one massive living tree”；拒答对 prompt 和模型都敏感。
- **视觉**：帧 OCR 正确，Q7/Q8 都引用 `frame`；自动找帧、长视频多图推理未评测。

## 7. 不声称

- 不是 `human_verified`；没有第二人签字；没有 CER。
- 6:28 的短片不等于长视频；默认上限 30 分钟 / 500 MiB，45 分钟未测。
- 3B/4B 本地模型不能外推到生产级模型；cloud A/B 还没做。
