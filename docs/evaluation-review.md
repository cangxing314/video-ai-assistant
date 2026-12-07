# 第三门课逐题复核（10 题，context-only headline）

对象：`course-evaluation-05c865a1165b`（headline 口径：dense + 相邻字幕上下文，不开 hybrid）。方法：按 rubric 对照 `output.evidence` 与 `output.collaboration.frames` 的原字幕/帧 OCR 逐条核对；claim 是否被其引用证据支持单独判断。

复核状态：**AI 二次核对完成；作者抽检/签字待做**。未签字前，对外写“作者评分 + 二次核对”，不要写 `human_verified`。

| # | 题目 | 模型结论（摘要） | 关键证据 | 判定 |
|---|---|---|---|---|
| 1 | hash function 叫什么 | 把 key 转成 index 的机制叫 hash function | 00:05–00:11 “called a hash function” | ✅ correct |
| 2 | 没有子节点的末端节点叫什么 | 叫 leaf | 04:24–04:28 “no further branches or children, is called a leaf” | ✅ correct |
| 3 | BST 全称 | BST 全称是 binary search tree | 05:31–05:42 “binary search tree or BST” | ✅ correct |
| 4 | set 为什么自动去重（两点） | 去重；同一元素不能存在两次 | 01:59 “removes all duplicates”；01:54 “same item cannot exist twice”；**缺** 01:48 “keys only, no values” | ⚠️ partial → 记 0 |
| 5 | 家谱为什么不能排成数组 | 排成直线会 tangled and meaningless；关系是 hierarchical | 03:34 “tangled and meaningless”；02:41 “hierarchical or layer based” | ✅ correct |
| 6 | BST 规则 + 1–100 猜数 | 左子树更小、右子树更大；猜数时据此判断高低 | 05:36 “left child smaller / right child greater”；05:58 “middle number 50” | ✅ correct |
| 7 | 04:25 顶部标签 | ROOT | 帧 OCR `ROOT / PARENT / LEAF...`；claim 引用 `kind=frame` | ✅ correct |
| 8 | 05:45 顶部数字 | 50 | 帧 OCR `50 / BST / 30 / 20 / 40 / 70 / 60 / 80`；claim 引用 `kind=frame` | ✅ correct |
| 9 | 红黑树插入复杂度 | 明确拒答 | 视频未讲红黑树 | ✅ correct（abstained） |
| 10 | 最大二叉树有多少节点 | 明确拒答 | 视频未数节点 | ✅ correct（abstained） |

## 汇总

- accuracy：**9/10 = 0.90**（复跑两次一致）
- claim support：**11/11 = 1.0**
- false answer：**0/2**
- false refusal：**0/8**

## 和上一版的差异

- 上一版 `20f958baae36`（dense、无 context）是 **0.70 / 0.909**；Q5、Q6 都是 partial。
- 这一版只加“相邻字幕上下文”、不动 hybrid：Q5 补出 “tangled and meaningless”，Q6 补全右子树和猜数，升到 **0.90 / 1.0**。
- Q4 仍是 partial：模型答了“去重”和“同一元素不能存在两次”，但没答“set 只存 key、不存 value”。这是还剩的一个真实缺口。
- hybrid + context 那轮是 0.70 / 0.923 / false answer 0.5（Q10 误答“one massive living tree”）；所以 hybrid 不做默认。

## 需要作者抽检的题

1. **Q4**：仍只答“去重 + 同一元素不能存在两次”，没答“只存 key、不存 value”。你认可 partial 吗？
2. **Q5**：本轮答出了 “tangled and meaningless”；你认可从 partial 改为 correct 吗？
3. **Q6**：本轮答全了左小右大 + 猜数；你认可从 0 改为 correct 吗？
4. **Q10**：context-only 正确拒答；但 hybrid+context 那轮会误答。不要把 hybrid 写成默认。

你确认这 4 条后，`reviewed.json` 就是最终口径；不确认就告诉我改哪条，我重算。
