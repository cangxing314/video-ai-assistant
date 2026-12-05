export interface EventFrame {
  id?: string;
  event: string;
  data: string;
}

export function requestKey(): string {
  const data = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(data, byte => byte.toString(16).padStart(2, "0")).join("");
}

export async function* readEvents(body: ReadableStream<Uint8Array>): AsyncGenerator<EventFrame> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let pending = "";
  let id: string | undefined;
  let event = "message";
  let data: string[] = [];
  try {
    while (true) {
      const chunk = await reader.read();
      if (chunk.done) return;
      pending += decoder.decode(chunk.value, {stream: true});
      let newline: number;
      while ((newline = pending.indexOf("\n")) >= 0) {
        const line = pending.slice(0, newline).replace(/\r$/, "");
        pending = pending.slice(newline + 1);
        if (!line) {
          if (data.length) yield {id, event, data: data.join("\n")};
          id = undefined;
          event = "message";
          data = [];
          continue;
        }
        const colon = line.indexOf(":");
        const field = colon < 0 ? line : line.slice(0, colon);
        const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
        if (field === "id" && !value.includes("\0")) id = value;
        if (field === "event") event = value;
        if (field === "data") data.push(value);
      }
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

export function timeLabel(milliseconds: number): string {
  const seconds = Math.floor(Math.max(0, milliseconds) / 1000);
  const minutes = Math.floor(seconds / 60);
  const pad = (value: number) => value.toString().padStart(2, "0");
  if (minutes >= 60) return `${Math.floor(minutes / 60)}:${pad(minutes % 60)}:${pad(seconds % 60)}`;
  return `${pad(minutes)}:${pad(seconds % 60)}`;
}

export function seekTime(milliseconds: number, duration: number): number {
  const seconds = Math.max(0, milliseconds) / 1000;
  return Number.isFinite(duration) ? Math.min(seconds, Math.max(0, duration)) : seconds;
}
