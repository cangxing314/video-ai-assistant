# 第三门课逐题复核（10 题）

对象：`course-evaluation-20f958baae36`（headline 口径）。方法：按 rubric 对照 `output.evidence` 与 `output.collaboration.frames` 的原字幕/帧 OCR 逐条核对；claim 是否被其引用证据支持单独判断。

复核状态：**AI 二次核对完成；作者抽检/签字待做**。未签字前，对外写“作者评分 + 二次核对”，不要写 `human_verified`。

| # | 题目 | 模型结论（摘要） | 关键证据 | 判定 |
|---|---|---|---|---|
| 1 | hash function 叫什么 | 把 key 转成 index 的机制叫 hash function | 00:05–00:11 “called a hash function” | ✅ correct |
| 2 | 没有子节点的末端节点叫什么 | 叫 leaf | 04:24–04:28 “no further branches or children, is called a leaf” | ✅ correct |
| 3 | BST 全称 | binary search tree | 05:31–05:42 “binary search tree or BST” | ✅ correct |
| 4 | set 为什么自动去重（两点） | 去重、每个元素只保留一次 | 01:59 “removes all duplicates”；01:42 “keeps each item only once”；**缺** 01:48 “keys only, no values” 和 01:54 “same key cannot exist twice” | ⚠️ partial → 记 0 |
| 5 | 家谱为什么不能排成数组 | 关系是 hierarchical；需要新的结构 | 02:41 “hierarchical or layer based”；02:19 “new type”；**缺** 03:34 “tangled and meaningless” | ⚠️ partial → 记 0 |
| 6 | BST 规则 + 1–100 猜数 | 左子节点规则（表述混乱）+ 猜 50 | 05:36 “left child smaller / right child greater”；05:58 “middle number 50”；claim 1 把左右规则说成 “less than or greater than the number you said”，且缺右子树 | ⚠️ partial → 记 0 |
| 7 | 04:25 顶部标签 | ROOT | 帧 OCR `ROOT / PARENT / LEAF...`；claim 引用 `kind=frame` | ✅ correct |
| 8 | 05:45 顶部数字 | 50 | 帧 OCR `50 / BST / 30 / 20 / 40 / 70 / 60 / 80`；claim 引用 `kind=frame` | ✅ correct |
| 9 | 红黑树插入复杂度 | 明确拒答 | 视频未讲红黑树 | ✅ correct（abstained） |
| 10 | 最大二叉树有多少节点 | 明确拒答 | 视频未数节点 | ✅ correct（abstained） |

## 汇总

- accuracy：**7/10 = 0.70**
- claim support：**10/11 = 0.909**（Q6 第一条 claim 不被证据支持）
- false answer：**0/2**
- false refusal：**0/8**

## 需要作者抽检的 4 题

1. **Q4**：模型只答“去重”，没答“set 只存 key、不存 value；同一 key 不能存在两次”。你认可 partial 吗？
2. **Q5**：模型答了“分层/需要新结构”，没答“排成直线会 tangled and meaningless”。你认可 partial 吗？
3. **Q6**：模型把 BST 规则说成“less than or greater than the number you said”，明显是病句；左/右规则不完整。你认可 0 分吗？
4. **Q10**：baseline 拒答正确；但 +hybrid+context 那轮它答了 “one massive living tree”。如果你要把混合检索当默认，这题会变成 false answer。

你确认这 4 条后，`reviewed.json` 就是最终口径；不确认就告诉我改哪条，我重算。
