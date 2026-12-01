type Kind = "ocr" | "describe";

export type FrameAnalysis = {
  task_id: string;
  kind: Kind;
  status: string;
  error_code?: string;
  result?: {text: string; uncertain: boolean};
};

type Actions = {
  list: () => Promise<{items: FrameAnalysis[]}>;
  start: (kind: Kind) => Promise<FrameAnalysis>;
  retry: (id: string) => Promise<unknown>;
  active: () => boolean;
  statusText: (status: string) => string;
  errorText: (error: unknown) => string;
};

const kinds = [["ocr", "提取文字"], ["describe", "解释画面"]] as const;
const live = new Set(["queued", "running", "retry_wait", "cancel_requested"]);

export function frameAnalysisControls(actions: Actions): HTMLDetailsElement {
  const controls = document.createElement("details");
  controls.className = "frame-analysis";
  const toggle = document.createElement("summary");
  toggle.textContent = "画面分析";
  const list = document.createElement("div");
  const message = document.createElement("p");
  message.className = "notice";
  message.setAttribute("role", "status");
  controls.append(toggle, list, message);
  let current: FrameAnalysis[] = [];
  let timer: ReturnType<typeof setTimeout> | undefined;
  let busy = false;

  function render() {
    list.replaceChildren();
    for (const [kind, label] of kinds) {
      const entry = current.find(result => result.kind === kind);
      const item = document.createElement("div");
      const button = document.createElement("button");
      button.type = "button";
      button.className = "secondary";
      const retry = entry?.status === "failed";
      button.textContent = retry ? "重试" + label : label;
      button.disabled = busy || !!entry && live.has(entry.status);
      button.addEventListener("click", () => submit(kind, retry ? entry?.task_id : undefined));
      item.append(button);
      if (entry?.result) {
        const result = document.createElement("p");
        result.className = "frame-analysis-text";
        result.textContent = entry.result.text || (kind === "ocr" ? "该帧未读到文字" : "该帧信息不足");
        item.append(result);
        if (entry.result.uncertain) {
          const uncertainty = document.createElement("small");
          uncertainty.textContent = "识别或观察存在不确定内容";
          item.append(uncertainty);
        }
      } else if (entry) {
        const state = document.createElement("small");
        state.textContent = actions.statusText(entry.status) + (entry.error_code ? " · " + entry.error_code : "");
        item.append(state);
      }
      list.append(item);
    }
  }

  async function refresh() {
    clearTimeout(timer);
    if (!controls.open || !actions.active()) return;
    try {
      const page = await actions.list();
      if (!controls.open || !actions.active()) return;
      current = page.items;
      message.textContent = "";
      render();
    } catch (error) {
      if (!actions.active()) return;
      message.textContent = actions.errorText(error);
    }
    if (current.some(entry => live.has(entry.status))) timer = setTimeout(refresh, 1000);
  }

  async function submit(kind: Kind, retryTask?: string) {
    busy = true;
    render();
    try {
      if (retryTask) await actions.retry(retryTask);
      else await actions.start(kind);
      await refresh();
    } catch (error) {
      if (actions.active()) message.textContent = actions.errorText(error);
    } finally {
      busy = false;
      if (actions.active() && controls.open) render();
    }
  }

  controls.addEventListener("toggle", () => {
    if (controls.open) void refresh();
    else clearTimeout(timer);
  });
  render();
  return controls;
}
