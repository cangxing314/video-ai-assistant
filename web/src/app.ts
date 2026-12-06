import {readEvents, requestKey, seekTime, timeLabel} from "./protocol.js";
import {canImportTranscript, transcriptReason, type TranscriptState} from "./transcript.js";
import {authResponseMessage, bindAuthForm, type AuthInput} from "./auth.js";
import {fileSHA256, videoLinkFromShare} from "./upload.js";
import {frameAnalysisControls, type FrameAnalysis} from "./frame-analysis.js";
import {canRequestQAIndex, chatActive, chatSections, type ChatRun} from "./chat.js";
import {loadNoteDocument, noteRewriteSelection, plainNoteMarkdown, readNoteDocument, renderNoteMarkdown,
  saveNoteDocument, type NoteDraft, type NoteProposal} from "./note-editor.js";
import {evidenceLocation, renderCollection, workspaceLink, type Collection, type CollectionPage, type EvidenceLocation, type Overview} from "./collection-workspace.js";
import {createTaskCenter, errorText as linkErrorText, type Batch, type LinkImport, type UploadGrant} from "./task-center.js";
import {createEvaluationPage} from "./evaluation.js";

type Product = TranscriptState;
type Video = {
  id: string; title: string; duration_ms?: number;
  transcript?: {version_id: string; segment_count: number; source?: string};
  products?: Record<string, Product>;
};
type Segment = {id: string; start_ms: number; end_ms: number; text: string};
type TranscriptPage = {version_id: string; items: Segment[]; next_cursor: string | null};
type Chapter = {id: string; title: string; start_ms: number; end_ms: number; key_points: {text: string}[]};
type Outline = {version_id: string; items: Chapter[]};
type Summary = {version_id: string; summary: string};
type Playback = {version_id: string; url: string};
type CapturedFrame = {id: string; timestamp_us: number};
type FramePage = {version_id: string; items: CapturedFrame[]};
type NoteBlock =
  | {kind: "excerpt"; text: string; evidence: {id: string; start_ms: number; end_ms: number}}
  | {kind: "image"; evidence: {id: string; timestamp_us: number}};
type NoteDocument = {
  id: string;
  version_id: string;
  chapters: {title: string; start_ms: number; end_ms: number; visual_reason?: string; blocks: NoteBlock[]}[];
};
type ChatState = {
  version: string; conversation?: string; run?: string; active: boolean; checking: boolean; submitting: boolean;
  retry?: {body: string; key: string};
  answerRun?: string;
};
type DraftEditor = {
  note: NoteDraft; chapter: string; originals: ReadonlyMap<string, string>; rendered: ReadonlyMap<string, string>;
  busy: boolean; dirty: boolean; selection?: ReturnType<typeof noteRewriteSelection>; proposal?: NoteProposal;
  retry?: {body: string; key: string};
};
type View = {
  id: string; token: string; controller: AbortController; version: string;
  video?: Video; cursor: string | null; query: string; transcriptRequest: number;
  refreshQueued: boolean; refreshing: boolean; playbackLoading: boolean; playbackRetry: boolean;
  seekMS?: number; resumePlayback: boolean; summaryLoaded: boolean; chaptersLoaded: boolean;
  framesRequested: boolean; frameBusy: boolean; frameRequest: number;
  noteLoaded: boolean;
  chat?: ChatState;
  editor?: DraftEditor;
};

function element<T extends HTMLElement>(id: string): T {
  const value = document.getElementById(id);
  if (!value) throw new Error("Missing workspace element " + id);
  return value as T;
}

const auth = element("auth");
const library = element("library");
const workspace = element("workspace");
const authForm = element<HTMLFormElement>("auth-form");
const uploadForm = element<HTMLFormElement>("upload-form");
const openForm = element<HTMLFormElement>("open-form");
const searchForm = element<HTMLFormElement>("search-form");
const signOut = element<HTMLButtonElement>("sign-out");
const keyword = element<HTMLInputElement>("keyword");
const nextPage = element<HTMLButtonElement>("next-page");
const player = element<HTMLVideoElement>("player");
const playerPlaceholder = element("player-placeholder");
const productList = element("products");
const transcriptList = element("transcript");
const chaptersList = element("chapters");
const selectChapters = element<HTMLButtonElement>("select-chapters");
const selectSummary = element<HTMLButtonElement>("select-summary");
const summaryText = element("summary");
const framePanel = element("frame-panel");
const frameList = element("frames");
const captureButton = element<HTMLButtonElement>("capture-frame");
const noteContent = element("note-content");
const noteBaseline = element<HTMLDetailsElement>("note-baseline");
const selectNote = element<HTMLButtonElement>("select-note");
const selectTextNote = element<HTMLButtonElement>("select-text-note");
const chatForm = element<HTMLFormElement>("chat-form");
const chatQuestion = element<HTMLInputElement>("chat-question");
const chatWeb = element<HTMLInputElement>("chat-web");
const chatSubmit = element<HTMLButtonElement>("chat-submit");
const chatCancel = element<HTMLButtonElement>("chat-cancel");
const chatRefresh = element<HTMLButtonElement>("chat-refresh");
const chatAnswer = element("chat-answer");
const selectQAIndex = element<HTMLButtonElement>("select-qa-index");
const chatAttach = element<HTMLButtonElement>("chat-attach-note");
const noteEditor = element("note-editor");
const noteAnswers = element("note-answers");
const draftForm = element<HTMLFormElement>("note-edit-form");
const draftTitle = element("draft-title");
const draftBody = element("draft-body");
const draftFormat = element("draft-format");
const draftCopy = element<HTMLButtonElement>("draft-copy");
const draftInstruction = element<HTMLInputElement>("draft-instruction");
const draftSave = element<HTMLButtonElement>("draft-save");
const draftReload = element<HTMLButtonElement>("draft-reload");
const draftRewrite = element<HTMLButtonElement>("draft-rewrite");
const draftRegenerate = element<HTMLButtonElement>("draft-regenerate");
const draftApply = element<HTMLButtonElement>("draft-apply");
const exportNote = element<HTMLButtonElement>("export-note");
const exportCollection = element<HTMLButtonElement>("export-collection");
const collectionSelect = element<HTMLSelectElement>("collection-select");
const collectionMore = element<HTMLButtonElement>("collection-more");
const collectionRefresh = element<HTMLButtonElement>("collection-refresh");
const collectionForm = element<HTMLFormElement>("collection-form");
const collectionMembers = element<HTMLOListElement>("collection-members");
const evidencePanel = element("evidence-playback");
const evidenceVideo = element<HTMLVideoElement>("evidence-video");
const mediaWorkspace = element("media-workspace");
const catalog = element("catalog");
const catalogBack = element<HTMLAnchorElement>("catalog-back");
const uploadProgress = element<HTMLProgressElement>("upload-progress");
const taskPanel = element("task-center");
const mediaNav = element<HTMLAnchorElement>("media-nav");
const tasksNav = element<HTMLAnchorElement>("tasks-nav");
const evaluationNav = element<HTMLAnchorElement>("evaluation-nav");
const evaluationPanel = element("evaluation-page");
const evaluationPage = createEvaluationPage({json, request: apiResponse, error: errorMessage, download: downloadFile});
const taskCenter = createTaskCenter({json, upload: transferUpload, error: errorMessage, openBatch: navigateTasks});

const tokenKey = "video-assistant.token";
const videoIDPattern = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
let token = sessionStorage.getItem(tokenKey) ?? "";
let session = new AbortController();
let current: View | undefined;
let overview: Overview | undefined;
let collectionCursor: string | null = null;
let overviewRequest: AbortController | undefined;
let evidenceRequest: AbortController | undefined;
let collectionCreation: {title: string; key: string} | undefined;

const statuses: Record<string, string> = {
  available: "已就绪", pending: "等待处理", waiting: "等待依赖", queued: "已排队", running: "处理中",
  retry_wait: "等待重试", cancel_requested: "正在取消", failed: "处理失败", cancelled: "已取消",
  unavailable: "不可用", not_selected: "未选择", planned: "已规划", stale: "已过期",
};
const reasons: Record<string, string> = {
  video_required: "需要关联视频", transcript_pending: "等待文字稿", transcript_required: "需要可用文字稿",
  chapters_pending: "等待章节", chapters_required: "需要可用章节",
  visual_evidence_pending: "等待章节选图", visual_evidence_required: "需要可用的章节画面",
  summary_model_not_configured: "未配置摘要模型",
  index_provider_not_configured: "未配置问答索引模型",
  INDEX_CONFIGURATION_CHANGED: "索引配置已变更，可重新生成",
  INDEX_BUILD_FAILED: "索引构建失败", INDEX_VERIFICATION_FAILED: "索引核验失败",
};
const omittedImages: Record<string, string> = {
  no_frame: "本章没有可用画面",
  near_duplicate: "略过与前文近似的画面",
  sampling_limit: "本章超出选图采样预算",
};
const sources: Record<string, string> = {
  subtitle_file: "独立字幕", embedded_subtitle: "内嵌字幕", platform_subtitle: "平台字幕", asr: "语音转写",
};
const products = [
  ["playback", "原视频"], ["transcript", "文字稿"], ["chapters", "章节"], ["summary", "摘要"],
  ["qa_index", "问答索引"], ["visual_evidence", "画面证据"], ["illustrated_note", "学习笔记"],
];

class ApiError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
}

async function apiResponse(path: string, bearer: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers);
  if (bearer) headers.set("Authorization", "Bearer " + bearer);
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const response = await fetch("/api/v1" + path, {...init, headers, cache: "no-store"});
  if (response.ok) return response;
  if (path === "/auth/login" || path === "/auth/register") throw new ApiError(response.status, authResponseMessage(response.status));
  if (response.status === 401 && bearer && bearer === token) showSession("", "登录已失效，请重新登录。");
  const body = await response.json().catch(() => null);
  const explanation = ({
    VISION_MODEL_NOT_CONFIGURED: "尚未配置视觉模型。",
    NOTE_MODEL_UNAVAILABLE: "此提案需要先配置文本模型。",
    EXPORT_BUSY: "当前导出较多，请稍后重试。",
    EXPORT_TOO_LARGE: "此合集超过 ZIP 导出大小上限，可分别导出笔记。",
    EVALUATION_UNAVAILABLE: "请先配置 Agent 服务。",
    EVALUATION_INCOMPARABLE: "请选用同一用例集版本、划分及评分器的实验。",
  } as Record<string, string>)[body?.error?.code] ?? body?.error?.message;
  const message = response.status === 404 ? "素材或产物不可访问。" : explanation ?? "请求失败，请重试。";
  throw new ApiError(response.status, message);
}

async function json<T>(path: string, bearer: string, init: RequestInit = {}): Promise<T> {
  return (await apiResponse(path, bearer, init)).json();
}

function notice(id: string, text: string, error = false) {
  const target = element(id);
  target.textContent = text;
  target.dataset.error = String(error);
}

function errorMessage(error: unknown): string {
  return error instanceof ApiError ? error.message : "网络请求失败，请重试。";
}

function showSession(value: string, message = "") {
  session.abort();
  session = new AbortController();
  token = value;
  if (token) sessionStorage.setItem(tokenKey, token);
  else sessionStorage.removeItem(tokenKey);
  auth.hidden = Boolean(token);
  library.hidden = !token;
  signOut.hidden = !token;
  linkRetry = undefined;
  linkForm.reset();
  chooseImport("file");
  notice("link-import-message", "");
  element("workspace-nav").hidden = !token;
  notice("auth-message", message);
  collectionSelect.replaceChildren(new Option("选择已有合集", ""));
  collectionForm.reset();
  collectionCreation = undefined;
  notice("collection-create-message", "");
  collectionCursor = null;
  collectionMore.hidden = true;
  collectionMore.disabled = false;
  readLocation();
  if (token) void loadCollectionPage();
}

function navigate(id: string) {
  const url = workspaceLink(new URL(location.href), id);
  url.searchParams.delete("view");
  url.searchParams.delete("batch");
  url.searchParams.delete("source");
  url.hash = "";
  if (url.href !== location.href) history.pushState(null, "", url);
  readLocation();
}

function readLocation() {
  const url = new URL(location.href);
  const showTasks = Boolean(token && url.searchParams.get("view") === "tasks");
  const showEvaluation = Boolean(token && url.searchParams.get("view") === "evaluation");
  mediaWorkspace.hidden = showTasks || showEvaluation;
  taskPanel.hidden = !showTasks;
  evaluationPanel.hidden = !showEvaluation;
  for (const link of [mediaNav, tasksNav, evaluationNav]) link.removeAttribute("aria-current");
  (showEvaluation ? evaluationNav : showTasks ? tasksNav : mediaNav).setAttribute("aria-current", "page");
  if (showEvaluation) {
    taskCenter.close();
    openVideo("");
    void showEvidence(undefined);
    void loadOverview("");
    evaluationPage.show(token);
    return;
  }
  evaluationPage.close();
  if (showTasks) {
    openVideo("");
    void showEvidence(undefined);
    void loadOverview("");
    const batch = url.searchParams.get("batch") ?? "";
    taskCenter.show(token, videoIDPattern.test(batch) ? batch : "");
    return;
  }
  taskCenter.close();
  const evidence = token ? evidenceLocation(url) : undefined;
  openVideo(token && !evidence ? url.searchParams.get("video") ?? "" : "");
  void showEvidence(evidence);
  void loadOverview(token ? url.searchParams.get("collection") ?? "" : "");
  if (url.hash === "#upload-panel") {
    element<HTMLDetailsElement>("upload-panel").open = true;
    const source = url.searchParams.get("source");
    if (source) {
      linkInput.value = source;
      chooseImport("link");
    }
  }
}

function navigateTasks(batch = "") {
  const url = new URL(location.href);
  url.searchParams.set("view", "tasks");
  if (batch) url.searchParams.set("batch", batch);
  else url.searchParams.delete("batch");
  url.hash = "";
  if (url.href !== location.href) history.pushState(null, "", url);
  readLocation();
}

tasksNav.addEventListener("click", event => {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  navigateTasks();
});
evaluationNav.addEventListener("click", event => {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  const url = new URL(location.href);
  url.searchParams.set("view", "evaluation");
  url.searchParams.delete("batch");
  url.hash = "";
  if (url.href !== location.href) history.pushState(null, "", url);
  readLocation();
});
mediaNav.addEventListener("click", event => {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  const url = new URL(location.href);
  url.searchParams.delete("view");
  url.searchParams.delete("batch");
  if (url.href !== location.href) history.pushState(null, "", url);
  readLocation();
});

async function loadCollectionPage(cursor?: string) {
  const active = session;
  collectionMore.disabled = true;
  try {
    const query = cursor ? "?cursor=" + encodeURIComponent(cursor) : "";
    const page = await json<CollectionPage>("/collections" + query, token, {signal: active.signal});
    if (active.signal.aborted) return;
    for (const collection of page.items) {
      const existing = Array.from(collectionSelect.options).find(option => option.value === collection.id);
      if (existing) existing.textContent = collection.title;
      else collectionSelect.add(new Option(collection.title, collection.id));
    }
    collectionCursor = page.next_cursor;
    collectionMore.hidden = !collectionCursor;
    if (!overview && !new URL(location.href).searchParams.has("collection")) {
      notice("collection-message", collectionSelect.length === 1 ? "暂无合集。" : "");
    }
  } catch (error) {
    if (!active.signal.aborted) notice("collection-message", errorMessage(error), true);
  } finally {
    if (!active.signal.aborted) collectionMore.disabled = false;
  }
}

async function loadOverview(id: string) {
  overviewRequest?.abort();
  const request = new AbortController();
  overviewRequest = request;
  overview = undefined;
  collectionSelect.value = Array.from(collectionSelect.options).some(option => option.value === id) ? id : "";
  collectionRefresh.hidden = !id;
  exportCollection.hidden = true;
  exportCollection.disabled = false;
  collectionMembers.replaceChildren();
  notice("collection-message", "");
  if (!id || !token) return;
  if (!videoIDPattern.test(id)) {
    notice("collection-message", "合集 ID 无效。", true);
    return;
  }
  notice("collection-message", "正在读取合集…");
  try {
    const data = await json<Overview>("/collections/" + id + "/overview", token, {signal: request.signal});
    if (request.signal.aborted) return;
    overview = data;
    if (collectionSelect.value !== id) {
      collectionSelect.add(new Option(data.title, id));
      collectionSelect.value = id;
    }
    renderCollection(collectionMembers, data, new URL(location.href));
    notice("collection-message", data.items.length ? "" : "合集暂无素材。");
    exportCollection.hidden = false;
  } catch (error) {
    if (!request.signal.aborted) notice("collection-message", errorMessage(error), true);
  }
}

async function showEvidence(target: EvidenceLocation | undefined) {
  evidenceRequest?.abort();
  const request = new AbortController();
  evidenceRequest = request;
  evidencePanel.hidden = !target;
  evidenceVideo.hidden = true;
  evidenceVideo.removeAttribute("src");
  evidenceVideo.onloadedmetadata = null;
  evidenceVideo.load();
  if (!target) return;
  notice("evidence-message", "正在读取原视频 " + timeLabel(target.milliseconds) + " …");
  try {
    const path = "/videos/" + target.video + "/playback?version_id=" + encodeURIComponent(target.version);
    const playback = await json<Playback>(path, token, {signal: request.signal});
    if (request.signal.aborted) return;
    if (playback.version_id !== target.version) {
      notice("evidence-message", "无法读取该引用的视频版本。", true);
      return;
    }
    evidenceVideo.onloadedmetadata = () => {
      evidenceVideo.currentTime = seekTime(target.milliseconds, evidenceVideo.duration);
    };
    evidenceVideo.src = playback.url;
    evidenceVideo.hidden = false;
    notice("evidence-message", "引用时间 " + timeLabel(target.milliseconds));
  } catch (error) {
    if (!request.signal.aborted) notice("evidence-message", errorMessage(error), true);
  }
}

async function downloadFile(path: string, filename: string, bearer: string, signal: AbortSignal) {
  const response = await apiResponse(path, bearer, {signal});
  const blob = await response.blob();
  if (signal.aborted) return;
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = filename;
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

collectionSelect.addEventListener("change", () => {
  const url = new URL(location.href);
  if (collectionSelect.value) url.searchParams.set("collection", collectionSelect.value);
  else url.searchParams.delete("collection");
  if (url.href !== location.href) history.pushState(null, "", url);
  void loadOverview(collectionSelect.value);
});
collectionForm.addEventListener("submit", async event => {
  event.preventDefault();
  const title = String(new FormData(collectionForm).get("title") ?? "").trim();
  if (!title) return;
  if (collectionCreation?.title !== title) collectionCreation = {title, key: requestKey()};
  const signal = session.signal;
  setFormBusy(collectionForm, true);
  notice("collection-create-message", "");
  try {
    const collection = await json<Collection>("/collections", token, {
      method: "POST", body: JSON.stringify({title}), signal, headers: {"Idempotency-Key": collectionCreation.key},
    });
    if (signal.aborted) return;
    collectionCreation = undefined;
    collectionForm.reset();
    element<HTMLDetailsElement>("new-collection").open = false;
    collectionSelect.add(new Option(collection.title, collection.id));
    collectionSelect.value = collection.id;
    collectionSelect.dispatchEvent(new Event("change"));
  } catch (error) {
    if (!signal.aborted) notice("collection-create-message", errorMessage(error), true);
  } finally {
    setFormBusy(collectionForm, false);
  }
});
collectionMore.addEventListener("click", () => { if (collectionCursor) void loadCollectionPage(collectionCursor); });
collectionRefresh.addEventListener("click", () => void loadOverview(new URL(location.href).searchParams.get("collection") ?? ""));
element("evidence-open-video").addEventListener("click", () => {
  const target = evidenceLocation(new URL(location.href));
  if (target) navigate(target.video);
});
evidenceVideo.addEventListener("error", () => {
  if (evidenceVideo.hasAttribute("src")) notice("evidence-message", "原视频加载失败。请刷新重试。", true);
});

exportCollection.addEventListener("click", async () => {
  const data = overview, active = overviewRequest;
  if (!data || !active) return;
  exportCollection.disabled = true;
  notice("collection-message", "正在打包合集…");
  try {
    await downloadFile("/collections/" + data.id + "/export?revision=" + data.revision,
      "collection-" + data.id + ".zip", token, active.signal);
    if (!active.signal.aborted) notice("collection-message", "合集 ZIP 已准备下载。");
  } catch (error) {
    if (!active.signal.aborted) notice("collection-message",
      error instanceof ApiError && error.status === 409 ? "合集已变更，请刷新合集后重试。" : errorMessage(error), true);
  } finally {
    if (!active.signal.aborted) exportCollection.disabled = false;
  }
});

function openVideo(id: string) {
  if (current?.id === id) {
    queueRefresh(current);
    return;
  }
  current?.controller.abort();
  current = undefined;
  player.removeAttribute("src");
  player.load();
  workspace.hidden = true;
  showCatalog(true);
  transcriptList.replaceChildren();
  chaptersList.replaceChildren();
  clearImages(frameList);
  clearImages(noteContent);
  resetChat();
  resetDraft();
  summaryText.textContent = "";
  keyword.value = "";
  nextPage.hidden = true;
  element<HTMLInputElement>("video-id").value = id;
  notice("workspace-message", "");
  if (!id || !token) return;
  if (!videoIDPattern.test(id)) {
    notice("workspace-message", "请输入有效的素材 ID。", true);
    return;
  }
  const view: View = {
    id, token, controller: new AbortController(), version: "", cursor: null, query: "", transcriptRequest: 0,
    refreshQueued: false, refreshing: false, playbackLoading: false, playbackRetry: false,
    resumePlayback: false, summaryLoaded: false, chaptersLoaded: false,
    framesRequested: false, frameBusy: false, frameRequest: 0, noteLoaded: false,
  };
  current = view;
  showCatalog(false);
  notice("workspace-message", "正在读取素材…");
  connection("正在连接", "pending");
  queueRefresh(view);
  void followProgress(view);
}

function showCatalog(visible: boolean) {
  catalog.hidden = !visible;
  catalogBack.hidden = visible;
}

function videoJSON<T>(view: View, suffix = ""): Promise<T> {
  return json<T>("/videos/" + view.id + suffix, view.token, {signal: view.controller.signal});
}

function queueRefresh(view: View) {
  if (view.refreshQueued || view.controller.signal.aborted) return;
  view.refreshQueued = true;
  if (!view.refreshing) void refresh(view);
}

async function refresh(view: View) {
  view.refreshing = true;
  try {
    while (view.refreshQueued && !view.controller.signal.aborted) {
      await new Promise(resolve => setTimeout(resolve, 120));
      view.refreshQueued = false;
      try {
        const video = await videoJSON<Video>(view);
        if (view.controller.signal.aborted) return;
        renderVideo(view, video);
        notice("workspace-message", "");
      } catch (error) {
        if (!view.controller.signal.aborted) {
          if (error instanceof ApiError && error.status === 404) {
            player.removeAttribute("src");
            player.load();
            workspace.hidden = true;
            showCatalog(true);
          }
          notice("workspace-message", errorMessage(error), true);
        }
      }
    }
  } finally {
    view.refreshing = false;
  }
}

type ConnectionState = "pending" | "connected" | "retry" | "unavailable";

function connection(message: string, state: ConnectionState) {
  const tag = element("connection");
  tag.textContent = message;
  tag.dataset.state = state;
}

async function followProgress(view: View) {
  const signal = view.controller.signal;
  const key = "video-assistant.progress." + view.id;
  let last = sessionStorage.getItem(key) ?? "";
  let delay = 500;
  while (!signal.aborted) {
    try {
      const headers = new Headers({Accept: "text/event-stream"});
      if (last) headers.set("Last-Event-ID", last);
      const response = await apiResponse("/videos/" + view.id + "/progress", view.token, {headers, signal});
      if (!response.body) throw new Error("Missing progress stream");
      for await (const event of readEvents(response.body)) {
        if (signal.aborted) return;
        if (event.event === "progress.reset") {
          last = "";
          sessionStorage.removeItem(key);
          queueRefresh(view);
          break;
        }
        if (event.event === "progress.ready") {
          connection("进度已连接", "connected");
          delay = 500;
        }
        if (event.id) {
          last = event.id;
          sessionStorage.setItem(key, last);
        }
        queueRefresh(view);
      }
    } catch (error) {
      if (signal.aborted) return;
      if (error instanceof ApiError && (error.status === 400 || error.status === 409) && last) {
        last = "";
        sessionStorage.removeItem(key);
        continue;
      }
      if (error instanceof ApiError && error.status === 404) {
        connection("进度不可访问", "unavailable");
        queueRefresh(view);
        return;
      }
    }
    if (signal.aborted) return;
    connection("正在重连", "retry");
    await new Promise(resolve => setTimeout(resolve, delay));
    delay = Math.min(delay * 2, 5000);
  }
}

function product(view: View, name: string): Product {
  return view.video?.products?.[name] ?? {status: "unavailable"};
}

function describe(state: Product): string {
  const status = statuses[state.status] ?? state.status;
  return state.reason ? status + " · " + productReason(state) : status;
}

function productReason(state: Product): string {
  const label = (code: string) => transcriptReason(code) ?? reasons[code] ?? code;
  const reason = state.reason ? label(state.reason) : "";
  return state.dependency_reason ? reason + "（" + label(state.dependency_reason) + "）" : reason;
}

function renderVideo(view: View, video: Video) {
  const previousVersion = view.version;
  const previousTranscript = product(view, "transcript").status;
  const previousVisual = product(view, "visual_evidence").status;
  view.video = video;
  view.version = video.transcript?.version_id ?? "";
  if (view.chat?.version !== view.version) {
    resetChat();
    view.chat = view.version ? {version: view.version, active: false, checking: false, submitting: false} : undefined;
    if (view.chat) {
      const chat = view.chat;
      chat.run = sessionStorage.getItem(chatRunKey(view, chat)) ?? undefined;
      chat.active = Boolean(chat.run);
      if (chat.run) void trackChat(view, chat);
    }
    updateChatControls(view.chat);
  }
  if (view.version !== previousVersion) {
    view.summaryLoaded = false;
    view.chaptersLoaded = false;
    view.playbackRetry = false;
    view.playbackLoading = false;
    view.seekMS = undefined;
    view.resumePlayback = false;
    player.removeAttribute("src");
    player.load();
    summaryText.textContent = "";
    chaptersList.replaceChildren();
    view.framesRequested = false;
    view.frameBusy = false;
    view.noteLoaded = false;
    view.editor = undefined;
    resetDraft();
    ++view.frameRequest;
    clearImages(frameList);
    clearImages(noteContent);
  }
  element("video-title").textContent = video.title;
  element("video-meta").textContent = video.duration_ms ? "时长 " + timeLabel(video.duration_ms) : "";
  element("transcript-meta").textContent = video.transcript?.source ? sources[video.transcript.source] ?? "" : "";
  workspace.hidden = false;
  renderProducts(view);
  const index = product(view, "qa_index");
  selectQAIndex.hidden = !canRequestQAIndex(product(view, "transcript").status, index);
  notice("chat-index-message", !selectQAIndex.hidden ? "先生成问答索引，才能按问题查找字幕。" :
    ["queued", "running", "retry_wait"].includes(index.status) ? "正在生成问答索引。就绪后即可检索字幕。" : "");
  const playable = product(view, "playback").status === "available";
  player.hidden = !player.hasAttribute("src") || !playable;
  playerPlaceholder.hidden = !player.hidden;
  if (playable) {
    if (!player.hasAttribute("src") && !view.playbackLoading) void loadPlayback(view);
  } else {
    player.removeAttribute("src");
    notice("player-message", describe(product(view, "playback")));
  }
  framePanel.hidden = !playable;
  updateCaptureButton();
  if (product(view, "visual_evidence").status === "available" && previousVisual !== "available") {
    view.framesRequested = false;
  }
  if (playable && !view.framesRequested) void loadFrames(view);
  const transcript = product(view, "transcript");
  const canSearch = transcript.status === "available";
  element("transcript-recovery").hidden = !canImportTranscript(transcript);
  element("transcript-asr-setup").hidden = transcript.reason !== "asr_not_configured";
  keyword.disabled = !canSearch;
  searchForm.querySelector("button")!.disabled = !canSearch;
  if (!canSearch) {
    ++view.transcriptRequest;
    notice("transcript-message", describe(transcript));
    transcriptList.replaceChildren();
    nextPage.hidden = true;
  } else if (previousVersion !== view.version || previousTranscript !== transcript.status || !transcriptList.childElementCount && !view.query) {
    void loadTranscript(view, false);
  }
  renderContents(view);
}

function resetChat() {
  chatForm.reset();
  chatAnswer.replaceChildren();
  chatRefresh.hidden = true;
  chatAttach.hidden = true;
  updateChatControls();
  notice("chat-message", "");
}

function chatRunKey(view: View, chat: ChatState): string {
  return `video-assistant.chat.${view.id}.${chat.version}`;
}

function currentChat(view: View, chat: ChatState): boolean {
  return current === view && view.chat === chat && !view.controller.signal.aborted;
}

function updateChatControls(chat?: ChatState) {
  const locked = !chat || chat.active || chat.submitting;
  chatSubmit.disabled = chatQuestion.disabled = chatWeb.disabled = locked;
  chatCancel.hidden = !chat?.active || !chat.run;
}

chatForm.addEventListener("submit", async event => {
  event.preventDefault();
  const view = current, chat = view?.chat;
  const content = chatQuestion.value.trim();
  if (!view || !chat || chat.active || chat.submitting || !content) return;
  const body = JSON.stringify({content, web_enabled: chatWeb.checked});
  if (chat.retry?.body !== body) chat.retry = {body, key: requestKey()};
  chat.submitting = true;
  updateChatControls(chat);
  const signal = view.controller.signal;
  try {
    if (!chat.conversation) {
      const opened = await json<{id: string}>(`/videos/${view.id}/conversations`, view.token, {
        method: "POST", signal, headers: {"Idempotency-Key": "workspace-chat-"+chat.version},
        body: JSON.stringify({version_id: chat.version}),
      });
      if (!currentChat(view, chat)) return;
      chat.conversation = opened.id;
    }
    const run = await json<{run_id: string}>(`/conversations/${chat.conversation}/messages`, view.token, {
      method: "POST", signal, headers: {"Idempotency-Key": chat.retry.key}, body,
    });
    if (!currentChat(view, chat)) return;
    chat.run = run.run_id;
    chat.answerRun = undefined;
    sessionStorage.setItem(chatRunKey(view, chat), run.run_id);
    chat.retry = undefined;
    chat.active = true;
    chatForm.reset();
    chatAnswer.replaceChildren();
    updateDraftControls(view);
    notice("chat-message", "问答已排队。");
    void trackChat(view, chat);
  } catch (error) {
    if (currentChat(view, chat)) notice("chat-message", errorMessage(error), true);
  } finally {
    chat.submitting = false;
    if (currentChat(view, chat)) updateChatControls(chat);
  }
});

chatCancel.addEventListener("click", async () => {
  const view = current, chat = view?.chat;
  if (!view || !chat?.run || !chat.active) return;
  const runID = chat.run;
  chatCancel.disabled = true;
  try {
    const run = await json<ChatRun>(`/runs/${runID}/cancel`, view.token, {
      method: "POST", signal: view.controller.signal,
    });
    if (currentChat(view, chat) && chat.run === runID) renderChatRun(view, chat, run);
  } catch (error) {
    if (currentChat(view, chat)) notice("chat-message", errorMessage(error), true);
  } finally {
    chatCancel.disabled = false;
  }
});

chatRefresh.addEventListener("click", () => {
  if (current?.chat) void trackChat(current, current.chat);
});

async function trackChat(view: View, chat: ChatState) {
  if (chat.checking || !chat.run) return;
  const runID = chat.run;
  chat.checking = true;
  chatRefresh.hidden = true;
  try {
    do {
      if (!currentChat(view, chat) || chat.run !== runID) return;
      const run = await json<ChatRun>("/runs/"+runID, view.token, {signal: view.controller.signal});
      if (!currentChat(view, chat) || chat.run !== runID || (!chat.active && chatActive(run.status))) return;
      renderChatRun(view, chat, run);
      if (chat.active) await new Promise(resolve => setTimeout(resolve, 850));
    } while (chat.active);
  } catch (error) {
    if (!currentChat(view, chat)) return;
    if (error instanceof ApiError && error.status === 404) {
      sessionStorage.removeItem(chatRunKey(view, chat));
      chat.active = false;
      updateChatControls(chat);
    } else {
      chatRefresh.hidden = false;
    }
    notice("chat-message", errorMessage(error), true);
  } finally {
    chat.checking = false;
    if (currentChat(view, chat) && chat.active && chat.run !== runID) void trackChat(view, chat);
  }
}

function renderChatRun(view: View, chat: ChatState, run: ChatRun) {
  chat.active = chatActive(run.status);
  updateChatControls(chat);
  chatRefresh.hidden = chat.active || (!run.usage.reserved && !run.usage.unknown);
  chatRefresh.textContent = chat.active ? "重查进度" : "重查用量";
  const status: Record<string, string> = {
    succeeded: "本轮已完成。", partially_succeeded: "已保留可以返回的回答。", failed: "本轮问答失败。",
    cancelled: "本轮已取消。", timed_out: "本轮问答超时。",
  };
  chat.answerRun = run.result?.answer ? run.id : undefined;
  updateDraftControls(view);
  notice("chat-message", status[run.status] ?? (statuses[run.status] ?? run.status), run.status === "failed");
  if (!chat.active && run.result === null && Object.keys(run.usage).length === 0) return;
  const fragment = document.createDocumentFragment();
  if (run.result?.answer && !run.result.additions?.answer_sources?.length &&
      run.result.additions?.supplement_status !== "insufficient_evidence") {
    const intro = document.createElement("p");
    intro.textContent = run.result.answer.message;
    fragment.append(intro);
  }
  fragment.append(answerSections(view, run));
  const extra = run.result?.additions;
  const details: string[] = [];
  if (extra && ["failed", "unavailable", "no_results", "partial"].includes(extra.web_status)) details.push("部分或全部网页未取得可引用内容。");
  if (extra && ["failed", "quota_limited"].includes(extra.supplement_status)) details.push("模型补充未完成。");
  const usage: Record<string, string> = {actual: "实际", estimated: "估算", reserved: "预占", unknown: "待核对"};
  for (const [key, value] of Object.entries(run.usage)) {
    if (usage[key]) details.push(`模型用量${usage[key]} ${value.tokens} tokens`);
  }
  if (details.length) {
    const meta = document.createElement("p");
    meta.className = "meta";
    meta.textContent = details.join(" · ");
    fragment.append(meta);
  }
  chatAnswer.replaceChildren(fragment);
}

function answerSections(view: View, run: ChatRun): DocumentFragment {
  const fragment = document.createDocumentFragment();
  for (const section of chatSections(run, view.id)) {
    const block = document.createElement("section");
    block.className = "answer-source";
    block.dataset.source = section.kind;
    const title = document.createElement("h3");
    title.textContent = section.label;
    block.append(title);
    for (const quote of section.quotes) {
      const line = document.createElement("p");
      if (quote.time !== undefined) line.append(timeMarker(view, quote.time, quote.time), " ");
      if (quote.url) {
        const link = document.createElement("a");
        link.href = quote.url;
        link.textContent = quote.title || "原网页";
        link.target = "_blank";
        link.rel = "noopener noreferrer";
        line.append(link, "　");
      }
      line.append(quote.text);
      block.append(line);
    }
    fragment.append(block);
  }
  return fragment;
}

function renderProducts(view: View) {
  productList.replaceChildren(...products.map(([key, label]) => {
    const state = product(view, key);
    const item = document.createElement("li");
    item.className = "product";
    const name = document.createElement("span");
    name.className = "product-name";
    name.textContent = label;
    if (state.reason) {
      const reason = document.createElement("small");
      reason.className = "product-reason";
      reason.textContent = productReason(state);
      name.append(reason);
    }
    const badge = document.createElement("span");
    badge.className = "pill";
    badge.dataset.state = state.status;
    badge.textContent = statuses[state.status] ?? state.status;
    item.append(name, badge);
    return item;
  }));
}

async function loadPlayback(view: View) {
  const version = view.version;
  view.playbackLoading = true;
  notice("player-message", "正在加载原视频…");
  try {
    const playback = await videoJSON<Playback>(view, "/playback");
    if (view !== current || view.version !== version) return;
    if (playback.version_id !== version) {
      queueRefresh(view);
      return;
    }
    player.src = playback.url;
    player.hidden = false;
    playerPlaceholder.hidden = true;
  } catch (error) {
    if (view === current && view.version === version) notice("player-message", errorMessage(error), true);
  } finally {
    if (view.version === version) view.playbackLoading = false;
  }
}

function jump(view: View, milliseconds: number) {
  view.seekMS = milliseconds;
  notice("seek-status", "跳到 " + timeLabel(milliseconds));
  if (player.readyState >= HTMLMediaElement.HAVE_METADATA) {
    player.currentTime = seekTime(milliseconds, player.duration);
    return;
  }
  if (!player.hasAttribute("src") && !view.playbackLoading) {
    view.playbackRetry = false;
    void loadPlayback(view);
  }
}

function timeMarker(view: View, startMS: number, endMS: number): HTMLElement {
  const label = timeLabel(startMS);
  const end = timeLabel(endMS);
  const marker = document.createElement(product(view, "playback").status === "available" ? "button" : "span");
  marker.className = "time";
  marker.title = label + " – " + end;
  marker.textContent = label;
  if (marker instanceof HTMLButtonElement) {
    marker.type = "button";
    marker.setAttribute("aria-label", "跳到 " + label);
    marker.addEventListener("click", () => jump(view, startMS));
  }
  return marker;
}

function clearImages(container: HTMLElement) {
  for (const image of container.querySelectorAll("img")) if (image.src.startsWith("blob:")) URL.revokeObjectURL(image.src);
  container.replaceChildren();
}

async function loadFrameImage(view: View, frameID: string, image: HTMLImageElement, active: () => boolean, message: string) {
  try {
    const response = await apiResponse("/videos/" + view.id + "/frames/" + frameID + "/image", view.token, {signal: view.controller.signal});
    const blob = await response.blob();
    if (!active() || !image.isConnected) return;
    image.src = URL.createObjectURL(blob);
    image.hidden = false;
  } catch (error) {
    if (active() && image.isConnected) notice(message, errorMessage(error), true);
  }
}

function updateCaptureButton() {
  captureButton.disabled = !current || framePanel.hidden || current.frameBusy ||
    player.seeking || player.readyState < HTMLMediaElement.HAVE_CURRENT_DATA;
}

async function loadFrames(view: View, capture?: CapturedFrame) {
  view.framesRequested = true;
  const request = ++view.frameRequest;
  const version = view.version;
  const active = () => view === current && request === view.frameRequest && version === view.version;
  try {
    const page = await videoJSON<FramePage>(view, "/frames");
    if (!active()) return;
    if (page.version_id !== version) {
      queueRefresh(view);
      return;
    }
    clearImages(frameList);
    const items = capture ? [capture, ...page.items.filter(frame => frame.id !== capture.id)].slice(0, 20) : page.items;
    for (const frame of items) {
      const position = frame.timestamp_us / 1000;
      const item = document.createElement("li");
      const image = document.createElement("img");
      image.alt = "原视频截图 " + timeLabel(position);
      image.hidden = true;
      item.append(timeMarker(view, position, position), image);
      frameList.append(item);
      const analyses = "/videos/" + view.id + "/frames/" + frame.id + "/analyses";
      item.append(frameAnalysisControls({
        list: () => json<{items: FrameAnalysis[]}>(analyses, view.token, {signal: view.controller.signal}),
        start: kind => json<FrameAnalysis>(analyses, view.token, {
          method: "POST", body: JSON.stringify({version_id: version, kind}), signal: view.controller.signal,
        }),
        retry: id => json("/tasks/" + id + "/retry", view.token, {
          method: "POST", headers: {"Idempotency-Key": requestKey()}, signal: view.controller.signal,
        }),
        active, statusText: status => statuses[status] ?? status, errorText: errorMessage,
      }));
      void loadFrameImage(view, frame.id, image, active, "frames-message");
    }
    notice("frames-message", "");
  } catch (error) {
    if (!active()) return;
    view.framesRequested = false;
    notice("frames-message", errorMessage(error), true);
  }
}

async function loadTranscript(view: View, append: boolean) {
  const request = ++view.transcriptRequest;
  const query = new URLSearchParams({limit: "30"});
  if (view.query) query.set("q", view.query);
  if (append && view.cursor) query.set("cursor", view.cursor);
  if (!append) {
    view.cursor = null;
    transcriptList.replaceChildren();
    nextPage.hidden = true;
  }
  nextPage.disabled = true;
  notice("transcript-message", "正在读取文字稿…");
  try {
    const page = await videoJSON<TranscriptPage>(view, "/transcript?" + query);
    if (view !== current || request !== view.transcriptRequest) return;
    if (page.version_id !== view.version) {
      queueRefresh(view);
      return;
    }
    for (const row of page.items) {
      const item = document.createElement("li");
      item.className = "timeline-item";
      const text = document.createElement("p");
      text.className = "timeline-text";
      text.textContent = row.text;
      item.append(timeMarker(view, row.start_ms, row.end_ms), text);
      transcriptList.append(item);
    }
    view.cursor = page.next_cursor;
    nextPage.hidden = !page.next_cursor;
    notice("transcript-message", transcriptList.childElementCount ? "" : "没有匹配的文字片段。");
  } catch (error) {
    if (view !== current || request !== view.transcriptRequest) return;
    if (error instanceof ApiError && error.status === 409) queueRefresh(view);
    else notice("transcript-message", errorMessage(error), true);
  } finally {
    if (view === current && request === view.transcriptRequest) nextPage.disabled = false;
  }
}

function renderContents(view: View) {
  const chapters = product(view, "chapters");
  selectChapters.hidden = chapters.status !== "not_selected" || product(view, "transcript").status !== "available";
  if (chapters.status !== "available") {
    view.chaptersLoaded = false;
    chaptersList.replaceChildren();
    notice("chapters-message", describe(chapters));
  } else if (!view.chaptersLoaded) {
    view.chaptersLoaded = true;
    void loadContents<Outline>(view, "chapters", (result) => {
      chaptersList.replaceChildren(...result.items.map(chapter => {
        const item = document.createElement("li");
        item.className = "timeline-item";
        const body = document.createElement("div");
        const title = document.createElement("p");
        title.className = "chapter-title";
        title.textContent = chapter.title;
        const points = document.createElement("ul");
        points.className = "chapter-points";
        for (const point of chapter.key_points) {
          if (point.text === chapter.title) continue;
          const line = document.createElement("li");
          line.textContent = point.text;
          points.append(line);
        }
        body.append(title);
        if (points.childElementCount) body.append(points);
        item.append(timeMarker(view, chapter.start_ms, chapter.end_ms), body);
        return item;
      }));
    });
  }
  const summary = product(view, "summary");
  selectSummary.hidden = product(view, "transcript").status !== "available" ||
    !["planned", "not_selected"].includes(summary.status);
  if (summary.status !== "available") {
    view.summaryLoaded = false;
    summaryText.textContent = "";
    notice("summary-message", summary.status === "planned" ? "摘要尚未启动。点击「生成摘要」开始处理。" : describe(summary));
  } else if (!view.summaryLoaded) {
    view.summaryLoaded = true;
    void loadContents<Summary>(view, "summary", (result) => { summaryText.textContent = result.summary; });
  }
  renderNote(view);
}

function renderNote(view: View) {
  const state = product(view, "illustrated_note");
  const canChooseNote = state.status === "not_selected" && product(view, "transcript").status === "available";
  selectTextNote.hidden = !canChooseNote;
  selectNote.hidden = !canChooseNote || product(view, "playback").status !== "available";
  if (state.status !== "available") {
    view.noteLoaded = false;
    noteBaseline.hidden = true;
    if (view.editor) {
      view.editor = undefined;
      resetDraft();
    }
    clearImages(noteContent);
    notice("note-message", describe(state));
  } else if (!view.noteLoaded) {
    view.noteLoaded = true;
    void loadNote(view);
  }
}

async function loadNote(view: View) {
  const version = view.version;
  const active = () => view === current && view.version === version && product(view, "illustrated_note").status === "available";
  notice("note-message", "正在读取图文笔记…");
  try {
    const documentNote = await videoJSON<NoteDocument>(view, "/illustrated-note");
    if (!active()) return;
    if (documentNote.version_id !== version) {
      queueRefresh(view);
      return;
    }
    clearImages(noteContent);
    for (const chapter of documentNote.chapters) {
      const section = document.createElement("section");
      const title = document.createElement("h3");
      title.append(timeMarker(view, chapter.start_ms, chapter.end_ms), "　", chapter.title);
      const blocks = document.createElement("ul");
      section.append(title, blocks);
      noteContent.append(section);
      for (const block of chapter.blocks) {
        const item = document.createElement("li");
        blocks.append(item);
        if (block.kind === "excerpt") {
          const text = document.createElement("p");
          text.className = "timeline-text";
          text.textContent = block.text;
          item.className = "timeline-item";
          item.append(timeMarker(view, block.evidence.start_ms, block.evidence.end_ms), text);
        } else {
          const position = block.evidence.timestamp_us / 1000;
          const figure = document.createElement("figure");
          const image = document.createElement("img");
          image.alt = "章节原帧 " + timeLabel(position);
          image.hidden = true;
          figure.append(timeMarker(view, position, position), image);
          item.append(figure);
          void loadFrameImage(view, block.evidence.id, image, active, "note-message");
        }
      }
      if (chapter.visual_reason) {
        const reason = document.createElement("p");
        reason.className = "meta";
        reason.textContent = omittedImages[chapter.visual_reason] ?? chapter.visual_reason;
        section.append(reason);
      }
    }
    notice("note-message", "");
    noteBaseline.hidden = false;
    try {
      const draft = await json<NoteDraft>("/notes/"+documentNote.id, view.token, {signal: view.controller.signal});
      if (active() && draft.version_id === version && !view.editor?.dirty && !view.editor?.busy) setDraft(view, draft);
    } catch (error) {
      if (active()) notice("note-message", errorMessage(error), true);
    }
  } catch (error) {
    if (!active()) return;
    view.noteLoaded = false;
    notice("note-message", errorMessage(error), true);
  }
}

function resetDraft() {
  noteEditor.hidden = true;
  noteBaseline.hidden = true;
  noteBaseline.open = false;
  draftTitle.replaceChildren();
  draftBody.replaceChildren();
  draftReload.hidden = true;
  noteAnswers.hidden = true;
  noteAnswers.replaceChildren();
  element("draft-proposal").hidden = true;
  draftForm.reset();
  chatAttach.hidden = true;
  exportNote.hidden = true;
  exportNote.disabled = false;
  notice("draft-message", "");
}

function setDraft(view: View, note: NoteDraft, chapterID?: string) {
  const chapter = note.chapters.find(item => item.id === chapterID) ?? note.chapters[0];
  if (!chapter) return;
  const originals = loadNoteDocument(draftBody, note.body_markdown);
  view.editor = {note, chapter: chapter.id, originals, rendered: readNoteDocument(draftBody, originals), busy: false, dirty: false};
  draftTitle.textContent = note.title;
  draftInstruction.value = "";
  draftReload.hidden = true;
  element("draft-revision").textContent = "修订 " + note.revision;
  element("draft-proposal").hidden = true;
  noteEditor.hidden = false;
  exportNote.hidden = false;
  noteAnswers.replaceChildren();
  for (const attachment of note.answers) {
    const entry = document.createElement("section");
    const question = document.createElement("h3");
    question.textContent = attachment.question;
    const blurb = document.createElement("p");
    blurb.textContent = attachment.answer.answer?.message ?? "";
    entry.append(question, blurb, answerSections(view, {
      id: attachment.run_id, status: "succeeded", web_enabled: Boolean(attachment.answer.additions?.web_grounded),
      usage: {}, result: attachment.answer, evidence: attachment.answer.evidence,
    }));
    noteAnswers.append(entry);
  }
  noteAnswers.hidden = note.answers.length === 0;
  updateDraftControls(view);
}

exportNote.addEventListener("click", async () => {
  const view = current, note = view?.editor?.note;
  if (!view || !note) return;
  exportNote.disabled = true;
  notice("note-message", "正在打包已保存的笔记…");
  try {
    await downloadFile("/notes/" + note.id + "/export?revision=" + note.revision,
      "note-" + note.id + ".zip", view.token, view.controller.signal);
    if (view === current) notice("note-message", "笔记 ZIP 已准备下载。");
  } catch (error) {
    if (view === current) notice("note-message",
      error instanceof ApiError && error.status === 409 ? "笔记已变更，请载入已保存稿后重试。" : errorMessage(error), true);
  } finally {
    if (view === current) exportNote.disabled = false;
  }
});

function draftValues(editor: DraftEditor) {
  return {title: (draftTitle.textContent ?? "").replace(/\s*\n\s*/g, " ").trim(), revision: editor.note.revision,
    body_markdown: saveNoteDocument(editor.note.body_markdown, editor.originals, editor.rendered,
      readNoteDocument(draftBody, editor.originals))};
}

function updateDraftControls(view: View) {
  const editor = view.editor;
  const answer = view.chat?.answerRun;
  chatAttach.hidden = !editor || !answer || editor.note.answers.some(item => item.run_id === answer);
  if (!editor) return;
  const locked = editor.busy || editor.dirty;
  draftTitle.contentEditable = editor.busy ? "false" : "plaintext-only";
  draftBody.contentEditable = editor.busy ? "false" : "true";
  draftInstruction.disabled = draftReload.disabled = draftCopy.disabled = editor.busy;
  const title = draftTitle.textContent?.trim() ?? "";
  draftSave.disabled = editor.busy || !editor.dirty || !title || Array.from(title).length > 255;
  draftRegenerate.disabled = locked || !editor.chapter;
  draftRewrite.disabled = locked || !editor.selection;
  draftApply.disabled = locked || editor.proposal?.status !== "ready" || editor.proposal.base_revision !== editor.note.revision;
  chatAttach.disabled = locked;
  chatAttach.title = editor.dirty ? "请先保存笔记" : "";
}

function draftChanged() {
  const view = current, editor = view?.editor;
  if (!view || !editor) return;
  const values = draftValues(editor);
  editor.dirty = values.title !== editor.note.title || values.body_markdown !== editor.note.body_markdown;
  updateDraftControls(view);
}

for (const surface of [draftTitle, draftBody]) surface.addEventListener("input", draftChanged);
draftTitle.addEventListener("keydown", event => {
  if (event.key !== "Enter" || event.isComposing) return;
  event.preventDefault();
  draftBody.focus();
});
draftBody.addEventListener("paste", event => {
  event.preventDefault();
  const text = event.clipboardData?.getData("text/plain");
  if (text) document.execCommand("insertHTML", false, renderNoteMarkdown(text));
});
draftBody.addEventListener("drop", event => event.preventDefault());
draftFormat.addEventListener("pointerdown", event => {
  if (event.target instanceof Element && event.target.closest("button")) event.preventDefault();
});
draftFormat.addEventListener("click", event => {
  const button = event.target instanceof Element && event.target.closest<HTMLButtonElement>("[data-command]");
  const command = button && button.dataset.command;
  if (!command || current?.editor?.busy || !draftBody.contains(window.getSelection()?.anchorNode ?? null)) return;
  document.execCommand(command, false, button.dataset.value);
  draftChanged();
});
document.addEventListener("selectionchange", () => {
  const view = current, editor = view?.editor;
  const selection = window.getSelection();
  if (!view || !editor || !selection?.anchorNode || !draftBody.contains(selection.anchorNode)) return;
  const section = (node: Node | null) => node?.parentElement?.closest<HTMLElement>("[data-note-chapter]") ??
    (node instanceof HTMLElement ? node.closest<HTMLElement>("[data-note-chapter]") : null);
  const anchor = section(selection.anchorNode);
  editor.chapter = anchor?.dataset.noteChapter ?? editor.note.chapters[0]?.id ?? "";
  const chapter = editor.note.chapters.find(item => item.id === editor.chapter);
  editor.selection = anchor && anchor === section(selection.focusNode) && chapter ?
    noteRewriteSelection(chapter.body_markdown, selection.toString()) : undefined;
  updateDraftControls(view);
});
draftBody.addEventListener("click", event => {
  const view = current, note = view?.editor?.note;
  const link = event.target instanceof Element ? event.target.closest("a") : null;
  if (!view || !note || !link || product(view, "playback").status !== "available") return;
  const href = link.getAttribute("href") ?? "";
  const ref = note.evidence.find(item => href === `/api/v1/notes/${note.id}/evidence/transcript/${item.id}` ||
    href === `/api/v1/notes/${note.id}/frames/${item.id}/image`);
  const time = ref?.start_ms ?? (ref?.timestamp_us === undefined ? undefined : ref.timestamp_us / 1000);
  if (time === undefined) return;
  event.preventDefault();
  jump(view, time);
});
draftCopy.addEventListener("click", async () => {
  const editor = current?.editor;
  if (!editor) return;
  const values = draftValues(editor);
  try {
    await navigator.clipboard.writeText(plainNoteMarkdown(values.title, values.body_markdown));
    notice("draft-message", "已复制 Markdown。");
  } catch {
    notice("draft-message", "浏览器无法写入剪贴板，可以导出笔记 ZIP。", true);
  }
});

async function changeDraft(action: (view: View, editor: DraftEditor, signal: AbortSignal) => Promise<NoteDraft | void>, message: string) {
  const view = current, editor = view?.editor;
  if (!view || !editor || editor.busy) return;
  editor.busy = true;
  notice("draft-message", message);
  updateDraftControls(view);
  try {
    const updated = await action(view, editor, view.controller.signal);
    if (current !== view || view.editor !== editor) return;
    if (updated) setDraft(view, updated, editor.chapter);
    notice("draft-message", updated ? "已读取修订 " + updated.revision + "。" : "");
  } catch (error) {
    if (current !== view || view.editor !== editor) return;
    const conflict = error instanceof ApiError && error.status === 409;
    notice("draft-message", conflict ? "已保存稿的修订发生变化，当前输入仍保留。可载入已保存稿后继续。" : errorMessage(error), true);
    if (conflict) draftReload.hidden = false;
  } finally {
    editor.busy = false;
    if (current === view) updateDraftControls(view);
  }
}

draftForm.addEventListener("submit", event => {
  event.preventDefault();
  void changeDraft((view, editor, signal) => json<NoteDraft>("/notes/"+editor.note.id, view.token, {
    method: "PATCH", signal,
    body: JSON.stringify(draftValues(editor)),
  }), "正在保存笔记…");
});
draftReload.addEventListener("click", () => void changeDraft((view, editor, signal) =>
  json<NoteDraft>("/notes/"+editor.note.id, view.token, {signal}), "正在载入已保存稿…"));

function previewDraft(kind: "rewrite_selection" | "regenerate_chapter") {
  const offsets = kind === "rewrite_selection" ? current?.editor?.selection : undefined;
  if (kind === "rewrite_selection" && !offsets) return;
  void changeDraft(async (view, editor, signal) => {
    const body = JSON.stringify({kind, chapter_id: editor.chapter, revision: editor.note.revision, instruction: draftInstruction.value, ...offsets});
    if (editor.retry?.body !== body) editor.retry = {body, key: requestKey()};
    const base = "/notes/"+editor.note.id+"/proposals";
    let proposal = await json<NoteProposal>(base, view.token, {
      method: "POST", signal, headers: {"Idempotency-Key": editor.retry.key}, body,
    });
    while (proposal.status === "generating" && current === view && view.editor === editor) {
      await new Promise(resolve => setTimeout(resolve, 750));
      proposal = await json<NoteProposal>(base+"/"+proposal.id, view.token, {signal});
    }
    if (current !== view || view.editor !== editor) return;
    editor.retry = undefined;
    if (proposal.status === "failed") {
      const error = proposal.error_code === "MODEL_QUOTA_LIMITED" ? "本次模型用量已达上限。" : "提案生成失败，请重试。";
      throw new ApiError(422, error);
    }
    editor.proposal = proposal;
    element("draft-before").textContent = proposal.original_markdown;
    element("draft-after").textContent = proposal.replacement_markdown;
    element("draft-proposal").hidden = false;
  }, "正在生成提案…");
}
draftRewrite.addEventListener("click", () => previewDraft("rewrite_selection"));
draftRegenerate.addEventListener("click", () => previewDraft("regenerate_chapter"));
draftApply.addEventListener("click", () => void changeDraft((view, editor, signal) => {
  const proposal = editor.proposal;
  if (!proposal) return Promise.resolve();
  return json<NoteDraft>("/notes/"+editor.note.id+"/proposals/"+proposal.id+"/apply", view.token, {
    method: "POST", signal, body: JSON.stringify({revision: proposal.base_revision}),
  });
}, "正在应用提案…"));
chatAttach.addEventListener("click", () => void changeDraft(async (view, editor, signal) => {
  const run = view.chat?.answerRun;
  if (!run) return;
  return json<NoteDraft>("/notes/"+editor.note.id+"/answers/"+run, view.token, {
    method: "PUT", signal, body: JSON.stringify({revision: editor.note.revision}),
  });
}, "正在保存问答及引用…"));

async function loadContents<T extends {version_id: string}>(view: View, kind: "chapters" | "summary", render: (content: T) => void) {
  const version = view.version;
  notice(kind + "-message", "正在读取…");
  try {
    const result = await videoJSON<T>(view, "/" + kind);
    if (view !== current || view.version !== version || product(view, kind).status !== "available") return;
    if (result.version_id !== version) {
      queueRefresh(view);
      return;
    }
    render(result);
    notice(kind + "-message", "");
  } catch (error) {
    if (view !== current || view.version !== version || product(view, kind).status !== "available") return;
    if (kind === "chapters") view.chaptersLoaded = false;
    else view.summaryLoaded = false;
    notice(kind + "-message", errorMessage(error), true);
  }
}

function setFormBusy(form: HTMLFormElement, busy: boolean) {
  for (const button of form.querySelectorAll("button")) button.disabled = busy;
}

function authRequest(input: AuthInput): RequestInit {
  return {method: "POST", body: JSON.stringify(input), signal: session.signal};
}
bindAuthForm({
  form: authForm, account: element("account"), password: element("password"), submit: element("auth-submit"),
  switchMode: element("auth-mode"), heading: element("auth-heading"), intro: element("auth-intro"), prompt: element("auth-switch-prompt"),
}, {
  register: input => json("/auth/register", "", authRequest(input)),
  login: async input => (await json<{access_token: string}>("/auth/login", "", authRequest(input))).access_token,
  signedIn: showSession, notice: (message, error) => notice("auth-message", message, error), errorMessage,
});

async function transferUpload(file: File, upload: UploadGrant, signal: AbortSignal) {
  const target = new URL(upload.upload_url, location.origin);
  if (target.pathname !== "/api/v1/upload-data/" + upload.id) throw new ApiError(400, "上传地址无效。");
  let response: Response;
  try {
    response = await fetch(target.pathname + target.search, {method: "PUT", headers: upload.headers, body: file, signal});
  } catch (error) {
    if (signal.aborted) throw error;
    throw new ApiError(0, "传输中断。请确认原文件仍可读取，再重试上传。");
  }
  if (!response.ok) {
    const data = await response.json().catch(() => null);
    const code = data?.error?.code;
    const message = code === "UPLOAD_SIZE_MISMATCH" || code === "UPLOAD_DIGEST_MISMATCH"
      ? "请选择与原上传项完全相同的文件。" : data?.error?.message ?? "上传失败，请重试。";
    throw new ApiError(response.status, message);
  }
}

const linkForm = element<HTMLFormElement>("link-import-form");
const linkInput = element<HTMLInputElement>("video-source-url");
const linkSubmit = element<HTMLButtonElement>("import-link");
const fileChoice = element<HTMLButtonElement>("choose-file");
const linkChoice = element<HTMLButtonElement>("choose-link");
const assetInput = element<HTMLInputElement>("asset-file");
const uploadNote = element<HTMLSelectElement>("upload-note");
let linkBusy = false;
let linkRetry: {body: string; key: string} | undefined;

function chooseImport(source: "file" | "link") {
  const viaLink = source === "link";
  uploadForm.hidden = viaLink;
  linkForm.hidden = !viaLink;
  fileChoice.setAttribute("aria-pressed", String(!viaLink));
  linkChoice.setAttribute("aria-pressed", String(viaLink));
  if (viaLink) void checkLinkImport();
}

async function checkLinkImport() {
  if (!token || linkBusy) return;
  const signal = session.signal;
  linkSubmit.disabled = true;
  try {
    const availability = await json<{enabled: boolean}>("/link-imports?limit=1", token, {signal});
    if (signal.aborted || linkBusy) return;
    linkSubmit.disabled = !availability.enabled;
    notice("link-availability", availability.enabled ? "支持 B 站和 YouTube 公开单视频。" :
      "当前部署未启用链接下载，可以上传本地文件。");
  } catch (error) {
    if (!signal.aborted) notice("link-availability", errorMessage(error), true);
  }
}

fileChoice.addEventListener("click", () => chooseImport("file"));
linkChoice.addEventListener("click", () => chooseImport("link"));
linkInput.addEventListener("input", () => {
  if (linkInput.hasAttribute("aria-invalid")) notice("link-import-message", "");
  linkInput.removeAttribute("aria-invalid");
});
assetInput.addEventListener("change", () => {
  const files = Array.from(assetInput.files ?? []);
  const onlySubtitles = files.length > 0 && files.every(file => !file.name.toLowerCase().endsWith(".mp4"));
  uploadNote.options[0].disabled = onlySubtitles;
  if (onlySubtitles && uploadNote.value === "illustrated_note") uploadNote.value = "text_note";
});
function selectedOutputs(form: FormData): string[] {
  const options = form.getAll("option").map(String);
  const note = form.get("note_format");
  if (note === "illustrated_note" || note === "text_note") options.push(note);
  return options;
}
linkForm.addEventListener("submit", async event => {
  event.preventDefault();
  if (linkBusy || !token || linkSubmit.disabled) return;
  const link = videoLinkFromShare(linkInput.value);
  if ("error" in link) {
    linkInput.setAttribute("aria-invalid", "true");
    notice("link-import-message", link.error, true);
    linkInput.focus();
    return;
  }
  const form = new FormData(linkForm);
  const options = selectedOutputs(form);
  if (!options.length) {
    notice("link-import-message", "请至少选择一种生成内容。", true);
    return;
  }
  const body = JSON.stringify({url: link.url, processing_options: options});
  const signal = session.signal;
  if (linkRetry?.body !== body) linkRetry = {body, key: requestKey()};
  linkBusy = true;
  linkSubmit.disabled = true;
  notice("link-import-message", "正在获取并校验视频…");
  try {
    const entry = await json<LinkImport>("/link-imports", token, {
      method: "POST", body, signal, headers: {"Idempotency-Key": linkRetry.key},
    });
    if (signal.aborted) return;
    if (entry.status === "downloading") {
      notice("link-import-message", "视频还在下载，可到「导入与处理」查看记录。");
      return;
    }
    linkRetry = undefined;
    if (entry.status === "succeeded" && entry.video_id) {
      linkForm.reset();
      notice("link-import-message", "");
      navigate(entry.video_id);
      return;
    }
    notice("link-import-message", entry.error_code ? linkErrorText(entry.error_code) : "视频暂未导入。", true);
  } catch (error) {
    if (!signal.aborted) notice("link-import-message", errorMessage(error), true);
  } finally {
    linkBusy = false;
    if (!signal.aborted) linkSubmit.disabled = false;
  }
});

const uploadTypes: Record<string, string> = {mp4: "video/mp4", srt: "application/x-subrip", vtt: "text/vtt"};

function uploadStep(text: string, percent: number) {
  notice("upload-message", text);
  uploadProgress.hidden = false;
  uploadProgress.value = percent;
  uploadProgress.setAttribute("aria-valuetext", text);
}

function uploadReset() {
  uploadProgress.hidden = true;
  uploadProgress.value = 0;
  uploadProgress.removeAttribute("aria-valuetext");
}

uploadForm.addEventListener("submit", async event => {
  event.preventDefault();
  const form = new FormData(uploadForm);
  const files = form.getAll("file").filter((entry): entry is File => entry instanceof File && Boolean(entry.name));
  const collection = new URL(location.href).searchParams.get("collection") ?? "";
  if (!files.length || files.some(file => !file.size || !Object.hasOwn(uploadTypes, file.name.split(".").pop()?.toLowerCase() ?? ""))) {
    notice("upload-message", "请选择有内容的 MP4、SRT 或 WebVTT 文件。", true);
    return;
  }
  if (files.length > 10 || (files.length > 1 && !videoIDPattern.test(collection))) {
    notice("upload-message", "批量导入需先选择合集，每批最多 10 个文件。", true);
    return;
  }
  const signal = session.signal;
  const bearer = token;
  const options = selectedOutputs(form);
  if (!options.length) {
    notice("upload-message", "请至少选择一种产物。", true);
    return;
  }
  const post = (body: object): RequestInit => ({
    method: "POST", body: JSON.stringify(body), signal,
    headers: {"Idempotency-Key": requestKey()},
  });
  setFormBusy(uploadForm, true);
  let batchID = "";
  try {
    const prepared: {file: File; upload: UploadGrant; selection: object}[] = [];
    for (const [index, file] of files.entries()) {
      uploadStep("正在准备文件 " + (index + 1) + " / " + files.length + "…", Math.round((index / files.length) * 30));
      const suffix = file.name.split(".").pop()!.toLowerCase();
      let sha256: string;
      try {
        sha256 = await fileSHA256(file, signal, bytes => {
          uploadStep("正在读取文件 " + (index + 1) + " / " + files.length + "…",
            Math.round((index + bytes / file.size) / files.length * 30));
        });
      } catch (error) {
        if (signal.aborted) throw error;
        throw new ApiError(0, "无法读取「" + file.name + "」。请将文件保存到本地后重新选择。");
      }
      const upload = await json<UploadGrant>("/uploads", bearer,
        post({filename: file.name, content_type: uploadTypes[suffix], size_bytes: file.size, sha256}));
      const title = (files.length === 1 ? String(form.get("title") ?? "").trim() : "") || file.name;
      const plainOptions = options.map(option => option === "illustrated_note" ? "text_note" : option);
      prepared.push({file, upload, selection: {
        upload_id: upload.id, title, source_kind: suffix === "mp4" ? "video" : "subtitle",
        processing_options: suffix === "mp4" ? options : plainOptions.length ? plainOptions : ["chapters"],
      }});
    }
    if (videoIDPattern.test(collection)) {
      const batch = await json<Batch>("/collections/" + collection + "/import-batches", bearer,
        post({items: prepared.map(item => item.selection)}));
      batchID = batch.id;
    }
    for (const [index, item] of prepared.entries()) {
      uploadStep("正在上传文件 " + (index + 1) + " / " + files.length + "…", 30 + Math.round(((index + 1) / files.length) * 60));
      try { await transferUpload(item.file, item.upload, signal); }
      catch (error) { if (!batchID || signal.aborted) throw error; }
    }
    uploadStep("正在确认已上传素材…", 95);
    if (batchID) {
      await json<Batch>("/import-batches/" + batchID + "/confirm", bearer, post({}));
      navigateTasks(batchID);
    } else {
      const video = await json<Video>("/videos", bearer, post(prepared[0].selection));
      navigate(video.id);
    }
    uploadForm.reset();
    uploadNote.options[0].disabled = false;
    element<HTMLDetailsElement>("upload-panel").open = false;
    notice("upload-message", "");
  } catch (error) {
    if (!signal.aborted) {
      if (batchID) navigateTasks(batchID);
      else notice("upload-message", errorMessage(error), true);
    }
  } finally {
    uploadReset();
    setFormBusy(uploadForm, false);
  }
});

catalogBack.addEventListener("click", event => {
  if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  const url = new URL(location.href);
  url.searchParams.delete("video");
  url.searchParams.delete("version");
  url.searchParams.delete("t");
  if (url.href !== location.href) history.pushState(null, "", url);
  readLocation();
});

openForm.addEventListener("submit", event => {
  event.preventDefault();
  navigate(element<HTMLInputElement>("video-id").value.trim().toLowerCase());
});
searchForm.addEventListener("submit", event => {
  event.preventDefault();
  if (!current) return;
  current.query = keyword.value.trim();
  void loadTranscript(current, false);
});
nextPage.addEventListener("click", () => { if (current?.cursor) void loadTranscript(current, true); });
captureButton.addEventListener("click", async () => {
  const view = current;
  const duration = view?.video?.duration_ms;
  if (!view || !duration || captureButton.disabled) return;
  const version = view.version;
  const atMS = Math.min(duration - 1, Math.floor(player.currentTime * 1000));
  view.frameBusy = true;
  updateCaptureButton();
  notice("capture-message", "正在截取原视频画面…");
  try {
    const capture = await json<CapturedFrame>("/videos/" + view.id + "/frames", view.token, {
      method: "POST", body: JSON.stringify({version_id: version, at_ms: atMS}), signal: view.controller.signal,
    });
    if (view === current && view.version === version) {
      notice("capture-message", "已保存截图 " + timeLabel(capture.timestamp_us / 1000) + "。");
      await loadFrames(view, capture);
    }
  } catch (error) {
    if (view !== current || view.version !== version) return;
    if (error instanceof ApiError && error.status === 409) queueRefresh(view);
    notice("capture-message", errorMessage(error), true);
  } finally {
    if (view === current && view.version === version) {
      view.frameBusy = false;
      updateCaptureButton();
    }
  }
});
async function selectProduct(option: string, button: HTMLButtonElement, output: string) {
  const view = current;
  if (!view?.version) return;
  button.disabled = true;
  if (option === "summary") notice(output, "正在提交摘要任务…");
  try {
    await json<Video>("/videos/" + view.id + "/versions/" + view.version + "/processing-options", view.token, {
      method: "PUT", body: JSON.stringify({processing_options: [option]}), signal: view.controller.signal,
    });
    queueRefresh(view);
  } catch (error) {
    if (view === current) notice(output, errorMessage(error), true);
  } finally {
    button.disabled = false;
  }
}
selectChapters.addEventListener("click", () => selectProduct("chapters", selectChapters, "chapters-message"));
selectSummary.addEventListener("click", () => selectProduct("summary", selectSummary, "summary-message"));
selectNote.addEventListener("click", () => selectProduct("illustrated_note", selectNote, "note-message"));
selectTextNote.addEventListener("click", () => selectProduct("text_note", selectTextNote, "note-message"));
selectQAIndex.addEventListener("click", () => selectProduct("qa_index", selectQAIndex, "chat-message"));
element("sync").addEventListener("click", () => {
  if (!current) return;
  current.chaptersLoaded = false;
  current.summaryLoaded = false;
  current.noteLoaded = false;
  if (product(current, "playback").status === "available") void loadFrames(current);
  queueRefresh(current);
  if (product(current, "transcript").status === "available") void loadTranscript(current, false);
});
signOut.addEventListener("click", () => showSession(""));
window.addEventListener("popstate", () => {
  if (token) readLocation();
});

player.addEventListener("loadedmetadata", () => {
  if (!current) return;
  if (current.seekMS !== undefined) player.currentTime = seekTime(current.seekMS, player.duration);
  if (current.resumePlayback) {
    current.resumePlayback = false;
    void player.play().catch(() => {});
  }
});
player.addEventListener("loadeddata", updateCaptureButton);
player.addEventListener("seeking", updateCaptureButton);
player.addEventListener("emptied", updateCaptureButton);
player.addEventListener("seeked", () => {
  if (current && !player.error) current.seekMS = undefined;
  updateCaptureButton();
});
player.addEventListener("error", () => {
  updateCaptureButton();
  if (!current || !player.hasAttribute("src")) return;
  if (!current.playbackRetry) {
    current.playbackRetry = true;
    current.seekMS ??= player.currentTime * 1000;
    current.resumePlayback = !player.paused;
    void loadPlayback(current);
    return;
  }
  player.removeAttribute("src");
  player.hidden = true;
  playerPlaceholder.hidden = false;
  notice("player-message", "原视频加载失败。可刷新后重试。", true);
});

showSession(token);
