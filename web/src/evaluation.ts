import {requestKey} from "./protocol.js";

import {workspaceLink} from "./collection-workspace.js";
import {timeLabel} from "./protocol.js";

type Dataset = {version_id: string; name: string; revision: number; case_count: number};
type Snapshot = {
  agent_mode: string; split: string; graph_revision: string; dataset_sha256: string; scorer_revision: string;
  visual_enabled: boolean; web_enabled: boolean;
  runtime: {id: string; text_model: string; embedding: string; model_calls: number; web_configured: boolean};
  search: {member_limit: number; hits_per_member: number}; tool_calls: number;
};
type Experiment = {id: string; dataset_version_id: string; status: string; counts: Record<string, number>; config_snapshot: Snapshot};
type Rating = {correct: boolean; evidence_supported: boolean; notes: string};
type Cite = {video_id: string; version_id: string; text: string; start_ms: number; end_ms: number};
type Frame = {video_id: string; version_id: string; text: string; timestamp_us: number};
type RunOutput = {
  status: string; answer: {message: string; excerpts: {text: string}[]};
  evidence: Cite[]; collaboration?: {frames: Frame[]; conflicts: unknown[]};
  additions?: {supplement_status?: string; supplementary_explanation?: string;
    transcript_context?: Cite[]; web_grounded?: {title: string; url: string; excerpt: string}[]};
};
type CaseResult = {
  id: string; status: string; error_code: string | null;
  case: {case_id: string; split: string; provenance: string; input: {instruction: string}; expected: {rubric: string}};
  material: {version_id: string; transcript_index?: {build_id: string} | null};
  queue_ms: number | null; execution_ms: number | null; tool_calls: number; web_queries: number;
  usage: Record<string, {calls: number; tokens: number}>;
  attempts: {execution_epoch: number; status: string; started_at: string; finished_at: string | null}[];
  output: RunOutput | null; human: Rating | null;
  diagnostics: {reference_coverage: number | null; keyword_matches: number; keyword_total: number;
    abstained: boolean; expected_abstain: boolean; frame_count: number; conflict_count: number} | null;
};
type Report = Experiment & {results: CaseResult[]; metrics: {
  total: number; reviewed: number; correct: number; evidence_supported: number; coverage_mean: number | null;
  coverage_scored: number; queue_p50_ms: number | null; queue_p95_ms: number | null;
  execution_p50_ms: number | null; execution_p95_ms: number | null;
  tool_calls: number; web_queries: number; model_calls: number; actual_tokens: number;
  estimated_tokens: number; unknown_tokens: number; reserved_tokens: number;
}};
type Comparison = {reports: Report[]; controlled: boolean; differences: string[]};
type Page<T> = {items: T[]; next_cursor: string | null};
type Dependencies = {
  json<T>(path: string, bearer: string, init?: RequestInit): Promise<T>;
  request(path: string, bearer: string, init: RequestInit): Promise<Response>;
  error(error: unknown): string;
  download(path: string, filename: string, bearer: string, signal: AbortSignal): Promise<void>;
};

const modes: Record<string, string> = {single: "单 Agent", fixed: "固定流程", multi: "动态协作", planned: "模型规划"};
const splits: Record<string, string> = {development: "开发集", holdout: "留出集", all: "全部用例"};
const provenanceLabels: Record<string, string> = {
  synthetic_fixture: "合成用例", human_verified: "人工核验素材", transcript_derived: "转写派生用例",
};
const usageLabels: Record<string, string> = {actual: "实测", estimated: "估算", reserved: "预占", unknown: "待核对"};
const statuses: Record<string, string> = {
  queued: "排队", running: "运行中", succeeded: "成功", partially_succeeded: "部分成功",
  failed: "失败", timed_out: "超时", cancelled: "已取消", completed_with_failures: "已完成，有未成功用例",
  lease_expired: "租约过期",
};

function status(value: string): string { return statuses[value] ?? value; }
function mode(value: Experiment): string { return modes[value.config_snapshot.agent_mode] ?? value.config_snapshot.agent_mode; }
function elapsed(value: number | null): string { return value === null ? "—" : value + " ms"; }
function rate(value: number | null): string { return value === null ? "—" : Math.round(value * 100) + "%"; }

export function parseEvaluationInput(raw: string, bindings: string) {
  const cases: unknown[] = [];
  for (const [index, line] of raw.split(/\r?\n/).entries()) {
    if (!line.trim()) continue;
    try { cases.push(JSON.parse(line)); }
    catch { throw new Error("JSONL 第 " + (index + 1) + " 行格式有误。"); }
  }
  if (!cases.length || cases.length > 1000) throw new Error("用例文件需要 1 到 1000 条记录。");
  const entries = new Map<string, string>();
  for (const line of bindings.split(/\r?\n/)) {
    if (!line.trim()) continue;
    const split = line.indexOf("=");
    const alias = line.slice(0, split).trim(), id = line.slice(split + 1).trim();
    if (split < 1 || !alias || entries.has(alias) || !/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(id)) {
      throw new Error("每条素材映射应包含唯一别名和有效素材 ID。");
    }
    entries.set(alias, id);
  }
  return {cases, assets: Object.fromEntries(entries)};
}

export function comparisonRows(reports: Report[]): {key: string; results: (CaseResult | undefined)[]}[] {
  const tables = reports.map(report => new Map(report.results.map(result => [result.case.case_id, result])));
  const keys = new Set(reports.flatMap(report => report.results.map(result => result.case.case_id)));
  return Array.from(keys, key => ({key, results: tables.map(table => table.get(key))}));
}

function node<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  if (text !== undefined) el.textContent = text;
  return el;
}

function pill(value: string): HTMLSpanElement {
  const tag = node("span", status(value));
  tag.className = "pill";
  tag.dataset.state = value;
  return tag;
}

function timeReference(video: string, version: string, time: number, label: string) {
  const link = node("a", label);
  link.className = "time";
  link.href = workspaceLink(new URL(location.origin), video, version, time).href;
  return link;
}

function safeLink(input: string): string | undefined {
  try {
    const url = new URL(input);
    if (["http:", "https:"].includes(url.protocol) && !url.username && !url.password) return url.href;
  } catch {
    return;
  }
}

function sourceBlock(kind: "answer" | "evidence" | "model" | "web", title: string): HTMLElement {
  const block = node("section");
  block.className = "answer-source";
  block.dataset.source = kind;
  block.append(node("h4", title));
  return block;
}

function field(labelText: string, control: HTMLElement, id: string): HTMLElement {
  const wrapper = node("div");
  wrapper.className = "review-field";
  const label = node("label", labelText);
  label.htmlFor = id;
  control.id = id;
  wrapper.append(label, control);
  return wrapper;
}

export function createEvaluationPage(deps: Dependencies) {
  const byID = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;
  const importForm = byID<HTMLFormElement>("evaluation-import");
  const createForm = byID<HTMLFormElement>("evaluation-create");
  const datasetSelect = byID<HTMLSelectElement>("evaluation-dataset");
  const web = byID<HTMLInputElement>("evaluation-web");
  const message = byID("evaluation-message");
  const availability = byID("evaluation-availability");
  const experiments = byID("evaluation-experiments");
  const detail = byID("evaluation-report");
  const compareButton = byID<HTMLButtonElement>("evaluation-compare");
  const createButton = createForm.querySelector("button")!;
  let active: {controller: AbortController; token: string} | undefined;
  let shown: string[] = [];
  let timer: number | undefined;
  let busy = false;
  let reportPending = false;
  let lastImport: {body: string; key: string} | undefined;
  const chosen = new Set<string>();
  const creationKeys = new Map<string, string>();
  const say = (text: string, error = false) => {
    message.textContent = text;
    message.dataset.error = String(error);
  };

  function button(label: string, action: (state: NonNullable<typeof active>) => Promise<void>) {
    const control = node("button", label);
    control.className = "secondary";
    control.type = "button";
    control.addEventListener("click", () => void perform(control, action));
    return control;
  }

  async function perform(control: HTMLButtonElement, action: (state: NonNullable<typeof active>) => Promise<void>) {
    const state = active;
    if (!state) return;
    control.disabled = true;
    say("");
    try { await action(state); }
    catch (error) {
      if (!state.controller.signal.aborted) say(deps.error(error), true);
    } finally { if (state === active) control.disabled = false; }
  }

  function updateCompare() { compareButton.disabled = chosen.size < 2 || chosen.size > 4; }

  async function refreshLists(state: NonNullable<typeof active>, prefer = "") {
    const {token, controller: {signal}} = state;
    const [data, history, profile] = await Promise.all([
      deps.json<Page<Dataset>>("/eval/datasets?limit=100", token, {signal}),
      deps.json<Page<Experiment>>("/eval/experiments?limit=100", token, {signal}),
      deps.json<{enabled: boolean; runtime: Snapshot["runtime"]}>("/eval/profile", token, {signal}),
    ]);
    if (signal.aborted) return;
    const savedChoice = prefer || datasetSelect.value;
    const names = new Map(data.items.map(item => [item.version_id, item.name]));
    datasetSelect.replaceChildren(...data.items.map(item => new Option(item.name + " · v" + item.revision + " · " + item.case_count + " 条", item.version_id)));
    if (names.has(savedChoice)) datasetSelect.value = savedChoice;
    createButton.disabled = !profile.enabled || data.items.length === 0;
    web.disabled = !profile.runtime.web_configured;
    if (web.disabled) web.checked = false;
    availability.textContent = !profile.enabled ? "配置 Agent 服务后可以创建实验。" : data.items.length ? "" : "请先导入用例。";
    experiments.replaceChildren(...history.items.map(item => {
      const row = node("li");
      const checkbox = node("input");
      checkbox.type = "checkbox";
      checkbox.checked = chosen.has(item.id);
      checkbox.setAttribute("aria-label", "选择对照 " + mode(item) + " " + item.id);
      checkbox.addEventListener("change", () => {
        if (checkbox.checked && chosen.size < 4) chosen.add(item.id);
        else { chosen.delete(item.id); checkbox.checked = false; }
        updateCompare();
      });
      const actions = node("div");
      actions.className = "task-line";
      actions.append(checkbox, button(mode(item) + " · " + (names.get(item.dataset_version_id) ?? item.dataset_version_id),
        async state => { shown = [item.id]; await loadReport(state); }),
        pill(item.status), node("span", splits[item.config_snapshot.split]));
      row.append(actions);
      return row;
    }));
    if (!history.items.length) experiments.append(node("li", "暂无实验。"));
    updateCompare();
  }

  function outputDetails(result: CaseResult) {
    const view = node("details");
    const summary = node("summary");
    summary.className = "result-summary";
    summary.append(node("strong", result.case.case_id), pill(result.status), node("span", elapsed(result.execution_ms)));
    const facts = node("dl");
    facts.className = "metrics";
    const fact = (term: string, value: string) => { facts.append(node("dt", term), node("dd", value)); };
    fact("用例", splits[result.case.split] + " · " + (provenanceLabels[result.case.provenance] ?? result.case.provenance));
    fact("问题", result.case.input.instruction);
    fact("评分标准", result.case.expected.rubric);
    fact("素材", "版本 " + result.material.version_id + " · 索引 " + (result.material.transcript_index?.build_id ?? "无已发布索引"));
    fact("耗时", "排队 " + elapsed(result.queue_ms) + " · 证据工具 " + result.tool_calls + " · 网页查询 " + result.web_queries);
    view.append(summary, facts);
    if (result.error_code) view.append(node("p", result.error_code));
    if (result.attempts.length) {
      const attempts = node("ul");
      attempts.className = "task-list task-attempts";
      for (const attempt of result.attempts) {
        const row = node("li", undefined);
        row.className = "task-attempt";
        row.append(node("span", "执行代次 " + attempt.execution_epoch + " · " +
          new Date(attempt.started_at).toLocaleString() + (attempt.finished_at ? " 至 " + new Date(attempt.finished_at).toLocaleString() : "")),
          pill(attempt.status));
        attempts.append(row);
      }
      view.append(attempts);
    }
    const usage = Object.entries(result.usage);
    if (usage.length) {
      view.append(node("p", "模型用量 · " + usage.map(([key, value]) =>
        (usageLabels[key] ?? key) + " " + value.calls + " 次 / " + value.tokens + " token").join(" · ")));
    }
    if (result.output) {
      const output = result.output;
      const answer = sourceBlock("answer", "回答");
      const answerText = output.additions?.supplement_status === "insufficient_evidence"
        ? "当前资料没有提供回答这个问题所需的信息。"
        : [output.answer.message, ...output.answer.excerpts.map(item => item.text)].join("\n");
      answer.append(node("p", answerText));
      view.append(answer);
      const frames = output.collaboration?.frames ?? [];
      const transcripts = [...output.evidence, ...(output.additions?.transcript_context ?? [])];
      if (transcripts.length || frames.length) {
        const evidence = sourceBlock("evidence", "原视频依据");
        for (const quote of transcripts) {
          const p = node("p");
          p.append(timeReference(quote.video_id, quote.version_id, quote.start_ms, timeLabel(quote.start_ms)), " · ", quote.text);
          evidence.append(p);
        }
        for (const frame of frames) {
          const p = node("p");
          p.append(timeReference(frame.video_id, frame.version_id, Math.floor(frame.timestamp_us / 1000), "画面 " + timeLabel(frame.timestamp_us / 1000)),
            " · ", frame.text);
          evidence.append(p);
        }
        view.append(evidence);
      }
      if (output.additions?.supplementary_explanation) {
        const model = sourceBlock("model", "模型补充");
        model.append(node("p", output.additions.supplementary_explanation));
        view.append(model);
      }
      const grounded = output.additions?.web_grounded ?? [];
      if (grounded.length) {
        const web = sourceBlock("web", "网页依据");
        for (const source of grounded) {
          const p = node("p");
          p.append(node("strong", source.title), node("br"));
          const href = safeLink(source.url);
          if (href) {
            const link = node("a", source.url);
            link.href = href;
            link.target = "_blank";
            link.rel = "noopener noreferrer";
            p.append(link);
          } else p.append(source.url);
          p.append(node("br"), source.excerpt);
          web.append(p);
        }
        view.append(web);
      }
    }
    if (result.diagnostics) {
      const d = result.diagnostics;
      view.append(node("p", "诊断 · 时间范围命中 " + rate(d.reference_coverage) + " · 关键词 " + d.keyword_matches + "/" + d.keyword_total +
        " · 画面证据 " + d.frame_count + " · 冲突 " + d.conflict_count +
        " · " + (d.abstained ? "已拒答" : "已回答") + (d.expected_abstain ? " · 预期拒答" : "")));
    }
    return view;
  }

  function reviewForm(report: Report, result: CaseResult) {
    const form = node("form");
    const select = (value?: boolean) => {
      const control = node("select");
      control.required = true;
      control.append(new Option("请选择", ""), new Option("是", "yes"), new Option("否", "no"));
      control.value = value === undefined ? "" : value ? "yes" : "no";
      return control;
    };
    const correct = select(result.human?.correct);
    const support = select(result.human?.evidence_supported);
    const notes = node("textarea");
    notes.maxLength = 4000;
    notes.rows = 2;
    notes.placeholder = "记录判定理由，便于复核";
    notes.value = result.human?.notes ?? "";
    const save = node("button", "保存人工评分");
    form.append(
      field("回答正确", correct, "review-correct-" + result.id),
      field("引用支持回答", support, "review-support-" + result.id),
      field("评分备注", notes, "review-notes-" + result.id),
      save);
    form.addEventListener("submit", event => {
      event.preventDefault();
      void perform(save, async ({token, controller: {signal}}) => {
        await deps.request("/eval/experiments/" + report.id + "/results/" + result.id + "/review", token, {
          method: "PUT", signal, body: JSON.stringify({
            correct: correct.value === "yes", evidence_supported: support.value === "yes", notes: notes.value,
          }),
        });
        if (!signal.aborted) {
          say("人工评分已保存。");
          if (active) await loadReport(active);
        }
      });
    });
    return form;
  }

  function metrics(report: Report): HTMLElement {
    const m = report.metrics;
    const list = node("dl");
    list.className = "metrics";
    const add = (term: string, value: string) => { list.append(node("dt", term), node("dd", value)); };
    add("人工已评", m.reviewed + " / " + m.total);
    add("正确", String(m.correct));
    add("引用支持", String(m.evidence_supported));
    add("时间范围命中", rate(m.coverage_mean) + "（" + m.coverage_scored + " 条）");
    add("排队 P50 / P95", elapsed(m.queue_p50_ms) + " / " + elapsed(m.queue_p95_ms));
    add("执行 P50 / P95", elapsed(m.execution_p50_ms) + " / " + elapsed(m.execution_p95_ms));
    add("证据工具", String(m.tool_calls));
    add("网页查询", String(m.web_queries));
    add("模型调用", String(m.model_calls));
    add("token 实测 / 估算 / 未知 / 预占", [m.actual_tokens, m.estimated_tokens, m.unknown_tokens, m.reserved_tokens].join(" / "));
    return list;
  }

  function renderReport(report: Report) {
    reportPending = report.counts.queued + report.counts.running > 0;
    const header = node("div");
    header.className = "panel-heading";
    const heading = node("h2");
    heading.append(mode(report) + " · ", pill(report.status));
    header.append(heading, button("导出 CSV", async state => {
      await deps.download("/eval/experiments/" + report.id + "/export", "experiment-" + report.id + ".csv", state.token, state.controller.signal);
    }));
    if (report.status === "queued" || report.status === "running") {
      header.append(button("取消未完成用例", async state => {
        await deps.json("/eval/experiments/" + report.id + "/cancel", state.token, {method: "POST", signal: state.controller.signal});
        await refreshLists(state);
        await loadReport(state);
      }));
    }
    const config = report.config_snapshot;
    const frozen = node("details");
    frozen.append(node("summary", "冻结配置"), node("pre", JSON.stringify(config, null, 2)));
    const list = node("ol");
    list.className = "evaluation-results";
    for (const result of report.results) {
      const row = node("li");
      const expanded = outputDetails(result);
      if (result.output) expanded.append(reviewForm(report, result));
      row.append(expanded);
      list.append(row);
    }
    detail.replaceChildren(header, node("p", Object.entries(report.counts).filter(([, count]) => count).map(([state, count]) => status(state) + " " + count).join(" · ")),
      metrics(report), node("p", splits[config.split] + " · " + config.graph_revision + " · " + config.scorer_revision +
        " · 画面" + (config.visual_enabled ? "开" : "关") + " · 联网" + (config.web_enabled ? "开" : "关") +
        " · 模型调用上限 " + config.runtime.model_calls + " · 证据工具上限 " + config.tool_calls), frozen, list);
    detail.hidden = false;
  }

  function renderComparison(data: Comparison) {
    reportPending = data.reports.some(report => report.counts.queued + report.counts.running > 0);
    const table = node("table");
    const caption = node("caption", "同一用例在不同实验下的回答、耗时与人工评分");
    caption.className = "sr-only";
    const header = node("tr");
    const caseHeader = node("th", "用例");
    caseHeader.scope = "col";
    header.append(caseHeader);
    for (const report of data.reports) {
      const toggles = report.config_snapshot;
      const cell = node("th", mode(report) + " · 画面" + (toggles.visual_enabled ? "开" : "关") +
        " · 联网" + (toggles.web_enabled ? "开" : "关"));
      cell.scope = "col";
      header.append(cell);
    }
    const head = node("thead");
    head.append(header);
    const body = node("tbody");
    for (const {key, results} of comparisonRows(data.reports)) {
      const row = node("tr");
      const rowHeader = node("th", key);
      rowHeader.scope = "row";
      row.append(rowHeader);
      for (const result of results) {
        const cell = node("td");
        if (result) {
          const status_ = node("p");
          status_.className = "result-summary";
          status_.append(pill(result.status), node("span", elapsed(result.execution_ms)),
            node("span", result.human ? result.human.correct ? "人工判定正确" : "人工判定错误" : "待人工评分"));
          cell.append(status_, outputDetails(result));
        } else cell.append("无记录");
        row.append(cell);
      }
      body.append(row);
    }
    table.append(caption, head, body);
    const scroll = node("div");
    scroll.className = "evaluation-table";
    scroll.append(table);
    const variables: Record<string, string> = {agent_mode: "执行路线", visual_enabled: "画面开关", web_enabled: "联网开关", runtime: "运行配置"};
    const summary = data.reports.map(report => {
      const row = node("div");
      row.append(node("strong", mode(report)), metrics(report));
      return row;
    });
    detail.replaceChildren(node("h2", "逐例对照"), node("p", (data.controlled ? "控制变量对照" : "多个配置同时变化") +
      (data.differences.length ? " · " + data.differences.map(value => variables[value] ?? value).join("、") : "")), ...summary, scroll);
    detail.hidden = false;
  }

  async function loadReport(state: NonNullable<typeof active>, polling = false) {
    const query = shown.join(",");
    if (!query) return;
    const {token, controller: {signal}} = state;
    if (shown.length === 1) {
      const report = await deps.json<Report>("/eval/experiments/" + shown[0], token, {signal});
      if (!signal.aborted && query === shown.join(",")) {
        if (polling && detail.querySelector("details[open]") && report.counts.queued + report.counts.running > 0) return;
        renderReport(report);
      }
    } else {
      const data = await deps.json<Comparison>("/eval/compare?experiment_ids=" + encodeURIComponent(query), token, {signal});
      if (!signal.aborted && query === shown.join(",")) {
        if (polling && detail.querySelector("details[open]") && data.reports.some(r => r.counts.queued + r.counts.running > 0)) return;
        renderComparison(data);
      }
    }
  }

  importForm.addEventListener("submit", event => {
    event.preventDefault();
    void perform(importForm.querySelector("button")!, async state => {
      const form = new FormData(importForm);
      const file = form.get("cases");
      if (!(file instanceof File) || file.size > 8 << 20) { say("请选择不超过 8 MiB 的 JSONL 文件。", true); return; }
      let input: ReturnType<typeof parseEvaluationInput>;
      try { input = parseEvaluationInput(await file.text(), String(form.get("materials") ?? "")); }
      catch (error) { say((error as Error).message, true); return; }
      const body = JSON.stringify({name: String(form.get("name") ?? "").trim(), ...input});
      if (lastImport?.body !== body) lastImport = {body, key: requestKey()};
      const dataset = await deps.json<Dataset>("/eval/datasets/import", state.token, {
        method: "POST", body, headers: {"Idempotency-Key": lastImport.key}, signal: state.controller.signal,
      });
      if (state.controller.signal.aborted) return;
      lastImport = undefined;
      importForm.reset();
      say("已导入 " + dataset.case_count + " 条用例。");
      await refreshLists(state, dataset.version_id);
    });
  });

  createForm.addEventListener("submit", event => {
    event.preventDefault();
    void perform(createButton, async state => {
      const form = new FormData(createForm);
      const selected = String(form.get("mode"));
      const options = {dataset_version_id: datasetSelect.value, split: form.get("split"),
        visual_enabled: form.has("visual"), web_enabled: form.has("web")};
      const ids: string[] = [];
      for (const route of selected === "all" ? Object.keys(modes) : [selected]) {
        const body = JSON.stringify({...options, agent_mode: route});
        if (!creationKeys.has(body)) creationKeys.set(body, requestKey());
        const experiment = await deps.json<Experiment>("/eval/experiments", state.token, {
          method: "POST", body, headers: {"Idempotency-Key": creationKeys.get(body)!}, signal: state.controller.signal,
        });
        ids.push(experiment.id);
      }
      if (state.controller.signal.aborted) return;
      creationKeys.clear();
      chosen.clear();
      for (const id of ids) chosen.add(id);
      shown = ids;
      say("实验已进入评测队列。");
      await refreshLists(state);
      await loadReport(state);
    });
  });

  compareButton.addEventListener("click", () => void perform(compareButton, async state => {
    shown = Array.from(chosen);
    await loadReport(state);
  }));
  const refresh = byID<HTMLButtonElement>("evaluation-refresh");
  refresh.addEventListener("click", () => void perform(refresh, async state => {
    await refreshLists(state);
    await loadReport(state);
  }));

  function close() {
    active?.controller.abort();
    active = undefined;
    window.clearInterval(timer);
    shown = [];
    chosen.clear();
    lastImport = undefined;
    creationKeys.clear();
    busy = false;
    reportPending = false;
    detail.hidden = true;
    detail.replaceChildren();
    experiments.replaceChildren();
    datasetSelect.replaceChildren();
    importForm.reset();
    createForm.reset();
    createButton.disabled = true;
    updateCompare();
    availability.textContent = "";
    say("");
  }

  return {close, show(token: string) {
    close();
    const state = {token, controller: new AbortController()};
    active = state;
    void perform(refresh, refreshLists);
    timer = window.setInterval(async () => {
      if (active !== state || busy || !reportPending || !shown.length || detail.querySelector("form :focus")) return;
      busy = true;
      try { await loadReport(state, true); }
      catch (error) { if (!state.controller.signal.aborted) say(deps.error(error), true); }
      finally { if (active === state) busy = false; }
    }, 6000);
  }};
}
