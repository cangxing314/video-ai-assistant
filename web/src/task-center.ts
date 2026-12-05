export type UploadGrant = {id: string; upload_url: string; headers: Record<string, string>};
export type BatchItem = {
  id: string; upload_id: string; ordinal: number; title: string; status: string; error_code: string | null;
  video_id: string | null; version_id: string | null;
};
export type Batch = {id: string; collection_id: string; items: BatchItem[]; counts: Record<string, number>};
type BatchSummary = {id: string; collection_title: string; item_count: number; created_at: string};
type Task = {
  id: string; video_id: string; version_id: string; video_title: string; stage: string; status: string;
  attempt_count: number; error_code: string | null;
};
type Attempt = {attempt_no: number; status: string; error_code: string | null; started_at: string; finished_at: string | null};
type LinkImport = {id: string; source_url: string; video_id: string | null; title: string | null; status: string; error_code: string | null};
type Page<T> = {items: T[]; next_cursor: string | null};
type TaskCenterDependencies = {
  json<T>(path: string, token: string, init?: RequestInit): Promise<T>;
  upload(file: File, grant: UploadGrant, signal: AbortSignal): Promise<void>;
  error(error: unknown): string;
  openBatch(id: string): void;
};

const statusLabels: Record<string, string> = {
  awaiting_upload: "待上传或确认", queued: "已排队", running: "运行中", retry_wait: "等待重试",
  succeeded: "成功", failed: "失败", cancel_requested: "正在取消", cancelled: "已取消", downloading: "正在下载",
};
const stageLabels: Record<string, string> = {
  ingest_prepare: "媒体入库", summary: "摘要", chapters: "章节", chapter_frames: "章节选图",
  build_transcript_index: "构建问答索引", publish_transcript_index: "发布问答索引",
  illustrated_note: "图文笔记", frame_ocr: "截图 OCR", frame_description: "画面解释",
};
const errorLabels: Record<string, string> = {
  UPLOAD_INCOMPLETE: "原文件还未上传完成，可补传原文件后确认。",
  UPLOAD_EXPIRED: "上传授权已过期，请重新导入文件。",
  INVALID_MEDIA: "媒体内容无效，请重新导入可用的原文件。",
  MEDIA_TOO_LONG: "视频超过当前配置的时长上限。",
  LINK_IMPORT_DISABLED: "服务端尚未配置 B 站下载器。",
  LINK_IMPORT_BUSY: "另一条链接正在下载，请稍后重试。",
  LINK_DOWNLOADER_UNAVAILABLE: "服务端找不到下载器。",
  LINK_LOGIN_REQUIRED: "平台要求登录或相应的访问资格。",
  LINK_ACCESS_RESTRICTED: "平台限制了链接访问。",
  LINK_VIDEO_UNAVAILABLE: "平台视频不可用或已删除。",
  LINK_NETWORK_ERROR: "连接 B 站或媒体服务器失败。",
  LINK_TIMEOUT: "链接下载超过试接入的时间上限。",
  LINK_INTERRUPTED: "下载在确认素材前中断，可以重新提交链接。",
  LINK_TOO_LARGE: "下载的视频超过文件大小上限。",
  LINK_DOWNLOAD_FAILED: "下载器未取得可导入的 MP4。",
  LINK_IMPORT_FAILED: "视频暂未导入，请重试或使用本地文件。",
};

export function canCancel(status: string): boolean {
  return ["awaiting_upload", "queued", "running", "retry_wait"].includes(status);
}

export function groupBatchTasks(items: BatchItem[], tasks: Task[]): Map<string, Task[]> {
  const grouped = new Map<string, Task[]>();
  for (const item of items) {
    if (item.version_id) grouped.set(item.version_id, []);
  }
  for (const task of tasks) grouped.get(task.version_id)?.push(task);
  return grouped;
}

function element<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string, className?: string): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
}

function videoLink(id: string, title: string): HTMLAnchorElement {
  const link = element("a", title);
  link.href = "/?video=" + encodeURIComponent(id);
  return link;
}

function statusText(status: string): string { return statusLabels[status] ?? status; }

function statusPill(status: string): HTMLSpanElement {
  const pill = element("span", statusText(status), "pill");
  pill.dataset.state = status;
  return pill;
}

function errorText(code: string): string { return errorLabels[code] ?? code; }

function announce(target: HTMLElement, text: string, error = false) {
  target.textContent = text;
  target.dataset.error = String(error);
}

export function createTaskCenter(staff: TaskCenterDependencies) {
  const byID = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;
  const batches = byID<HTMLUListElement>("batch-history");
  const processing = byID<HTMLUListElement>("processing-history");
  const links = byID<HTMLUListElement>("link-history");
  const batchDetails = byID("batch-details");
  const filter = byID<HTMLSelectElement>("task-filter");
  const linkForm = byID<HTMLFormElement>("link-import-form");
  const linkInput = byID<HTMLInputElement>("bilibili-url");
  const message = byID("history-message");
  const linkMessage = byID("link-import-message");
  const availability = byID("link-availability");
  const say = (text: string, error = false) => announce(message, text, error);
  const sayLink = (text: string, error = false) => announce(linkMessage, text, error);
  const batchMore = byID<HTMLButtonElement>("batch-history-more");
  const taskMore = byID<HTMLButtonElement>("processing-history-more");
  const linkMore = byID<HTMLButtonElement>("link-history-more");
  let active: {controller: AbortController; token: string; batch: string; loading: boolean} | undefined;
  let snapshot = "";
  let poll: number | undefined;
  const retryKeys = new Map<string, string>();

  function action(label: string, perform: (signal: AbortSignal) => Promise<void> | void) {
    const button = element("button", label, "secondary");
    button.type = "button";
    button.addEventListener("click", async () => {
      const signal = active?.controller.signal;
      if (!signal) return;
      button.disabled = true;
      say("");
      try { await perform(signal); }
      catch (error) { if (!signal.aborted) say(staff.error(error), true); }
      finally { button.disabled = false; }
    });
    return button;
  }

  function get<T>(path: string, signal: AbortSignal): Promise<T> {
    return staff.json<T>(path, active?.token ?? "", {signal});
  }

  async function post<T>(path: string, signal: AbortSignal, idempotent: boolean, body?: string): Promise<T> {
    const key = path + (body ?? "");
    if (idempotent && !retryKeys.has(key)) retryKeys.set(key, crypto.randomUUID());
    const headers = idempotent ? {"Idempotency-Key": retryKeys.get(key)!} : undefined;
    const result = await staff.json<T>(path, active?.token ?? "", {method: "POST", headers, body, signal});
    retryKeys.delete(key);
    return result;
  }

  function renderTask(task: Task, includeVideo: boolean): HTMLElement {
    const wrapper = element("div", undefined, "task-rows");
    const title = element("div", undefined, "task-line");
    title.append(element("strong", stageLabels[task.stage] ?? task.stage), statusPill(task.status));
    wrapper.append(title);
    if (includeVideo) wrapper.append(videoLink(task.video_id, task.video_title));
    if (task.error_code) wrapper.append(element("span", errorText(task.error_code), "task-error"));
    const controls = element("div", undefined, "actions");
    if (task.status === "failed") {
      controls.append(action("重试阶段", async signal => {
        await post("/tasks/" + task.id + "/retry", signal, true);
        await refresh();
      }));
    } else if (canCancel(task.status)) {
      controls.append(action("取消阶段", async signal => {
        await post("/tasks/" + task.id + "/cancel", signal, false);
        await refresh();
      }));
    }
    if (controls.childElementCount) wrapper.append(controls);
    const history = element("details");
    history.append(element("summary", "尝试记录 · " + task.attempt_count));
    const attempts = element("ul", undefined, "task-list task-attempts");
    history.append(attempts);
    history.addEventListener("toggle", async () => {
      const signal = active?.controller.signal;
      if (!history.open || !signal) return;
      try {
        const response = await get<{items: Attempt[]}>("/tasks/" + task.id + "/attempts", signal);
        if (signal.aborted) return;
        attempts.replaceChildren(...response.items.map(attempt => {
          const row = element("li", undefined, "task-attempt");
          row.append(element("span", "第 " + attempt.attempt_no + " 次 · " + new Date(attempt.started_at).toLocaleString()),
            statusPill(attempt.status));
          if (attempt.error_code) row.append(element("span", errorText(attempt.error_code), "task-error"));
          return row;
        }));
        if (!attempts.childElementCount) attempts.append(element("li", "尚未执行。", "meta task-empty"));
      } catch (error) {
        if (!signal.aborted) attempts.replaceChildren(element("li", staff.error(error), "task-error"));
      }
    });
    wrapper.append(history);
    return wrapper;
  }

  function renderBatch(batch: Batch, stages: Task[]) {
    const path = "/import-batches/" + batch.id;
    const grouped = groupBatchTasks(batch.items, stages);
    const heading = element("div", undefined, "task-line");
    heading.append(element("h3", "批次详情"));
    const controls = element("div", undefined, "actions");
    if (batch.items.some(item => item.status === "awaiting_upload")) {
      controls.append(action("确认已上传项", async signal => {
        await post(path + "/confirm", signal, true);
        await refresh();
      }));
    }
    if (batch.items.some(item => canCancel(item.status))) {
      controls.append(action("取消未完成项", async signal => {
        await post(path + "/cancel", signal, false);
        await refresh();
      }));
    }
    heading.append(controls);
    const counts = Object.entries(batch.counts).filter(([, count]) => count > 0)
      .map(([status, count]) => statusText(status) + " " + count).join(" · ");
    const list = element("ol", undefined, "task-list");
    for (const item of batch.items) {
      const row = element("li");
      const header = element("div", undefined, "task-line");
      const title = item.ordinal + ". " + item.title;
      header.append(item.video_id ? videoLink(item.video_id, title) : element("strong", title), statusPill(item.status));
      row.append(header);
      if (item.error_code) row.append(element("p", errorText(item.error_code), "task-error"));
      const itemActions = element("div", undefined, "actions");
      if (canCancel(item.status)) {
        itemActions.append(action("取消此项", async signal => {
          await post(path + "/items/" + item.id + "/cancel", signal, false);
          await refresh();
        }));
      }
      if (item.status === "awaiting_upload") {
        const file = element("input");
        file.type = "file";
        file.accept = ".mp4,.srt,.vtt";
        file.setAttribute("aria-label", "补传原文件 " + item.title);
        itemActions.append(file, action("补传并确认", async signal => {
          const selected = file.files?.[0];
          if (!selected) { say("请选择这一项原来使用的文件。", true); return; }
          const grant = await get<UploadGrant>("/uploads/" + item.upload_id, signal);
          await staff.upload(selected, grant, signal);
          await post(path + "/items/" + item.id + "/confirm", signal, true);
          await refresh();
        }));
      }
      if (item.status === "failed" && !item.version_id) {
        const retry = element("a", "重新导入");
        retry.href = "/?collection=" + encodeURIComponent(batch.collection_id) + "#upload-panel";
        itemActions.append(retry);
      }
      if (itemActions.childElementCount) row.append(itemActions);
      const related = item.version_id ? grouped.get(item.version_id) ?? [] : [];
      for (const task of related) row.append(renderTask(task, false));
      list.append(row);
    }
    batchDetails.hidden = false;
    batchDetails.replaceChildren(heading, element("p", counts, "meta"), list);
  }

  async function loadBatch(state: NonNullable<typeof active>) {
    const signal = state.controller.signal;
    if (!state.batch) return;
    const [batch, first] = await Promise.all([
      get<Batch>("/import-batches/" + state.batch, signal),
      get<Page<Task>>("/tasks?limit=100&batch_id=" + state.batch, signal),
    ]);
    const stages = first.items;
    let cursor = first.next_cursor;
    while (cursor && !signal.aborted) {
      const page = await get<Page<Task>>("/tasks?limit=100&batch_id=" + state.batch + "&cursor=" + encodeURIComponent(cursor), signal);
      stages.push(...page.items);
      cursor = page.next_cursor;
    }
    const next = JSON.stringify([batch, stages]);
    if (!signal.aborted && next !== snapshot) {
      snapshot = next;
      renderBatch(batch, stages);
    }
  }

  function writePage<T>(list: HTMLElement, more: HTMLButtonElement, page: Page<T>, render: (item: T) => HTMLElement, append: boolean, empty: string) {
    if (!append) list.replaceChildren();
    if (!page.items.length && !list.childElementCount) list.append(element("li", empty, "meta task-empty"));
    for (const item of page.items) list.append(render(item));
    more.dataset.cursor = page.next_cursor ?? "";
    more.hidden = !page.next_cursor;
  }

  async function loadBatches(signal: AbortSignal, cursor = "") {
    const page = await get<Page<BatchSummary>>("/import-batches" + (cursor ? "?cursor=" + encodeURIComponent(cursor) : ""), signal);
    if (signal.aborted) return;
    writePage(batches, batchMore, page, batch => {
      const row = element("li");
      row.append(action(batch.collection_title + " · " + batch.item_count + " 项", () => staff.openBatch(batch.id)),
        element("div", new Date(batch.created_at).toLocaleString(), "meta"));
      return row;
    }, Boolean(cursor), "暂无导入批次。");
  }

  async function loadTasks(signal: AbortSignal, cursor = "") {
    const status = filter.value;
    const query = new URLSearchParams();
    if (status) query.set("status", status);
    if (cursor) query.set("cursor", cursor);
    const page = await get<Page<Task>>("/tasks?" + query, signal);
    if (signal.aborted || filter.value !== status) return;
    writePage(processing, taskMore, page, task => {
      const row = element("li");
      row.append(renderTask(task, true));
      return row;
    }, Boolean(cursor), "暂无对应处理阶段。");
  }

  async function loadLinks(signal: AbortSignal, cursor = "") {
    const page = await get<Page<LinkImport> & {enabled: boolean}>("/link-imports" + (cursor ? "?cursor=" + encodeURIComponent(cursor) : ""), signal);
    if (signal.aborted) return;
    linkForm.hidden = !page.enabled;
    availability.textContent = page.enabled ? "支持可公开下载的 BV 或 av 单视频链接。" : "服务端尚未启用 B 站下载器。";
    writePage(links, linkMore, page, entry => {
      const row = element("li");
      const header = element("div", undefined, "task-line");
      header.append(entry.video_id ? videoLink(entry.video_id, entry.title ?? entry.source_url) : element("strong", entry.title ?? entry.source_url),
        statusPill(entry.status));
      row.append(header);
      if (entry.error_code) row.append(element("p", errorText(entry.error_code), "task-error"));
      if (entry.status === "failed" && page.enabled) row.append(action("重新填写链接", () => {
        linkInput.value = entry.source_url;
        linkInput.focus();
      }));
      return row;
    }, Boolean(cursor), "暂无链接导入记录。");
  }

  async function refresh() {
    const state = active;
    if (!state) return;
    const signal = state.controller.signal;
    const checks = await Promise.allSettled([loadBatches(signal), loadTasks(signal), loadLinks(signal), loadBatch(state)]);
    const failure = checks.find(result => result.status === "rejected");
    if (!signal.aborted && failure?.status === "rejected") say(staff.error(failure.reason), true);
  }

  async function pollBatch() {
    const state = active;
    if (!state || state.loading || !state.batch) return;
    state.loading = true;
    try { await loadBatch(state); }
    catch (error) { if (!state.controller.signal.aborted) say(staff.error(error), true); }
    finally { state.loading = false; }
  }

  function handlePage(button: HTMLButtonElement, load: (signal: AbortSignal, cursor?: string) => Promise<void>) {
    button.addEventListener("click", async () => {
      const signal = active?.controller.signal;
      if (!signal || !button.dataset.cursor) return;
      button.disabled = true;
      try { await load(signal, button.dataset.cursor); }
      catch (error) { if (!signal.aborted) say(staff.error(error), true); }
      finally { button.disabled = false; }
    });
  }

  handlePage(batchMore, loadBatches);
  handlePage(taskMore, loadTasks);
  handlePage(linkMore, loadLinks);
  byID("history-refresh").addEventListener("click", () => void refresh());
  filter.addEventListener("change", () => {
    const signal = active?.controller.signal;
    if (signal) void loadTasks(signal).catch(error => { if (!signal.aborted) say(staff.error(error), true); });
  });
  linkForm.addEventListener("submit", async event => {
    event.preventDefault();
    const signal = active?.controller.signal;
    if (!signal) return;
    const form = new FormData(linkForm);
    const options = form.getAll("option");
    if (!options.length) { sayLink("请至少选择一种产物。", true); return; }
    const submit = linkForm.querySelector("button")!;
    submit.disabled = true;
    sayLink("正在从 B 站下载并校验视频…");
    try {
      const entry = await post<LinkImport>("/link-imports", signal, true,
        JSON.stringify({url: linkInput.value.trim(), processing_options: options}));
      if (signal.aborted) return;
      sayLink(entry.error_code ? errorText(entry.error_code) :
        entry.status === "succeeded" ? "已确认素材，处理阶段已排队。" : "下载仍在进行，可刷新查看状态。", Boolean(entry.error_code));
      if (entry.status === "succeeded") linkForm.reset();
      await refresh();
    } catch (error) {
      if (!signal.aborted) sayLink(staff.error(error), true);
    } finally { submit.disabled = false; }
  });

  function close() {
    active?.controller.abort();
    active = undefined;
    window.clearInterval(poll);
    retryKeys.clear();
    snapshot = "";
    for (const list of [batches, processing, links, batchDetails]) list.replaceChildren();
    for (const button of [batchMore, taskMore, linkMore]) button.hidden = true;
    batchDetails.hidden = true;
    linkForm.hidden = true;
    linkForm.reset();
    availability.textContent = "";
    say("");
    sayLink("");
  }

  return {
    close,
    show(token: string, batch: string) {
      close();
      active = {controller: new AbortController(), token, batch, loading: false};
      void refresh();
      poll = window.setInterval(() => void pollBatch(), 6000);
    },
  };
}
