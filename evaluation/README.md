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

## 阶段 1：课程评测基线

沿用阶段 0 的独立环境和本地模型。在准备好的项目环境里用合成课程跑通评测链路：

```powershell
python scripts/local_course_evaluation.py --regression --split development
python scripts/local_course_evaluation.py --regression --split holdout
```

开发集选取现有中文合成题，留出集选取英文合成题。首轮固定当前动态路线，搜索关闭。JSON 报告保存在 `evaluation/reports/course-evaluation-*.json`，保存版本、实际模型、逐题输出、索引发布、排名、漏掉的区间、负例和排队、执行耗时。已完成的实验可能含失败或部分成功，查看 `experiment_status` 和逐题状态。运行脚本通过说明结果已成功采集。

### 接入真实素材

把有本地处理授权的课程文件、题目和素材清单放在 Git 忽略的 `evaluation/local/`。先收集约三条课程和十题。可以按「中文讲解」「代码、图表或演示」「中英混合」选素材，并覆盖术语定位、多段归纳、需要看原帧、视频没有答案四种题。课程 ID 可用 B 站 BV 号。同一课程的相似题留在同一集合。题目里用 `rubric` 写参考答案及可接受表述，证据用 `reference_ranges`，应拒答题用 `must_abstain`。用例结构沿用 [评测契约](../contracts/eval-case.schema.json)。

素材清单示例。路径相对于清单所在目录。先核实并填写实际授权再启用：

```json
{
  "version": 1,
  "cases": "courses.jsonl",
  "assets": {
    "course-a": {
      "path": "course-a.mp4",
      "source": "填写稳定的课程原始链接或 BV 号",
      "duration_ms": 120000,
      "permission": {
        "local_evaluation": false,
        "basis": "记录谁允许本地处理及展示范围"
      },
      "frame_times_ms": []
    }
  }
}
```

用例的 `input.asset_ref` 填清单中的别名。人工校对完成后标记 `human_verified`。评测接受有内嵌字幕的本地 MP4 或已校对的 SRT。仅提供 SRT 时可测字幕检索与问答。画面题使用 MP4，并在 `frame_times_ms` 标出对应原帧，运行器会用本机模型对这些原帧做 OCR。问题中写明要看原画面，标注时间区间应覆盖所需证据。报告衡量给定候选帧后的证据使用，自动找帧能力需要独立评测。无字幕视频可先用本地工具转写，评分时保留未校对的转写文本和人工参考。

直接根据本地 ASR 转写编题时，在素材清单和每条用例中写 `"provenance": "transcript_derived"`。这类报告衡量系统能否检索和使用当前转写证据。逐段对照原音完成校对后，可将确认过的用例另存为 `human_verified`。中文字符错误率需要独立的人工参考文本。

```powershell
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split development
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split holdout
```

### 读报告和人工评分

- **检索**。字幕问答用当前发布索引取前五条。Recall@K 是命中的标注证据区间比例，Hit@K 表示是否至少命中一段，MRR@5 使用首个相关结果的倒数排名。区间按毫秒半开重叠计算。画面题和应拒答题不进字幕召回分母。检索失败后保留错误和未测数量。
- **回答**。同名 `.review.json` 是逐题评分底稿。对照问题、参考答案和输出填 `correct`。用 `answer_state` 记录 `answered`（给了答案）、`abstained`（明确说明证据不足）或 `no_answer`（没有回答问题，例如模型失败后只展示无关摘录）。回答中的每条事实拆成一个 `claims` 项，填 `text`、`supported` 和 `evidence_ids`。引用 ID 可查输出的字幕或原帧。命中时间段和语义支持各自核验。
- **转写**。准备一份 JSON 数组。每项含 `sample_id`、人工真值文本路径 `reference`、原始转写文本路径 `hypothesis`、`duration_ms`、`elapsed_ms` 和 `terms`。两份文本取同一音频区间。CER 以归一化参考字符总数为分母，归一化应用 NFKC、忽略大小写、标点与空白。术语以归一化后的文本匹配计算。记录实际转写模型和设备以供对照。

```powershell
python scripts/course_metrics.py --review <报告路径> <已填写的评分文件路径>
python scripts/course_metrics.py --asr evaluation/local/asr-samples.json
```

这些结果含题目、模型输出和字幕证据，只在本地保留。真实课程质量需要真实素材与人工评分。

### 对照字幕检索策略

在同一份清单和同一个集合上运行两轮。第一轮使用稠密向量搜索，第二轮增加关键词排名融合。报告的 `retrieval_mode` 和实验配置中的工具版本记录了这项差异。用逐题时间区间命中和答复核对衡量收益。

```powershell
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split development
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --split development --hybrid-search
```

混合检索为已有发布字幕计算 BM25，与同版本的向量结果做倒数排名融合。中文按相邻汉字、英文和数字按词元匹配。当前实现对最多 4000 个已发布字幕片段进行查询时扫描，更长的素材沿用向量检索。它使用现有索引的构建清单和授权快照。部署版实验可在 API 的环境配置中设置 `TRANSCRIPT_HYBRID_SEARCH=true`。

### 对照回答与引用

回答按陈述保存，每条陈述关联自己的字幕或网页引用。通过同一来源校验的引用才能发布。模型明确选择证据不足时，评测将其计为拒答。超时、无效 JSON 和未知引用仍归入模型失败。引用合法性由服务校验，陈述是否真的被引用支持需要逐题核对。

对已安装的本地文本模型做对照时，使用同一份字幕、题目和检索方式。下列命令在本机固定回答结构，并关闭推理型模型的思考输出。

```powershell
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --hybrid-search --grounded-json-schema
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --hybrid-search --grounded-json-schema --text-model qwen3.5:4b --grounded-no-think
```

服务环境可以按模型兼容性设置 `TEXT_MODEL_GROUNDED_JSON_SCHEMA=true` 或 `TEXT_MODEL_GROUNDED_NO_THINK=true`。这些设置只用于基于证据的问答。评测保留模型权重摘要和回答配置。

### 对照相邻字幕上下文

```powershell
python scripts/local_course_evaluation.py --manifest evaluation/local/courses.json --hybrid-search --grounded-json-schema --text-model qwen3.5:4b --grounded-no-think --transcript-context
```

在已有排序命中的前两条附近，最多往前、往后各补三条连续字幕。单段空白超过一秒或超出命中区间前后十秒时停止。对于两个窗口的重复字幕去重，新增上下文最多 12 条及 1800 字。补入的字幕沿用原证据编号和时间戳，引用可以回到原视频。系统从当前轮次固定的已发布构建中取出字幕，并复查素材权限。

报告保留 Top K 的原始排名和模型实际收到的字幕区间覆盖。两项分数分别比较。用相同命令去掉 `--transcript-context` 可作对照。在服务配置中可设置 `TRANSCRIPT_CONTEXT_EXPANSION=true` 启用。

## 运行路线回归

1. 导入 [素材清单](fixtures/assets.json) 中的三个路线回归字幕，构建并发布各自的字幕索引。 [索引命令](../backend/README.md#构建发布和查询模型索引)
2. 在评测页导入 `route-regression.jsonl`，将 `library-interview`、`meter-demonstration` 和 `market-chart` 映射到对应素材 ID。
3. 为同一用例范围选择「三路对照」。每条路线使用相同的证据工具、检索及模型预算。初次回归可关闭联网。画面与联网开关可分别做单变量比较。
4. 逐例查看问答、引用和尝试，按用例评分条件保存回答正确性和引用支持度。可下载 CSV。

单 Agent 顺序运行一条决策路径。固定流程按顺序读取字幕和画面，动态协作按意图与时间线索委派并按需补查。三路共用摘录生成和模型补充配置。报告保留每项状态、用量和排队及执行时间。时间窗口覆盖和关键词匹配是诊断指标，正确性和证据支持度由人工审核记录。没有供应商价格或结算数据时，报告使用调用数和 token 分项。

