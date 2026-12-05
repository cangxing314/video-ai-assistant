import {sha256} from "@noble/hashes/sha2.js";
import {bytesToHex} from "@noble/hashes/utils.js";

const videoHosts = new Set(["bilibili.com", "www.bilibili.com", "youtube.com", "www.youtube.com", "m.youtube.com", "youtu.be"]);

export function videoLinkFromShare(input: string): {url: string} | {error: string} {
  if (!input.trim()) return {error: "请粘贴视频链接或平台分享文案。"};
  const candidates = input.match(/https?:\/*[^\s<>"“”‘’【】《》，。！？；]+|(?<![\w.@/-])(?:(?:www\.|m\.)?(?:bilibili\.com|youtube\.com)|youtu\.be)\/[^\s<>"“”‘’【】《》，。！？；]+/gi) ?? [];
  const supported = new Set<string>();
  for (const candidate of candidates) {
    const text = candidate.replace(/[),.;!?\]}]+$/, "");
    try {
      const url = new URL("https://" + text.replace(/^https?:\/*/i, ""));
      if (videoHosts.has(url.hostname) && !url.username && !url.password && !url.port) {
        url.hash = "";
        if (url.href.length <= 2048) supported.add(url.href);
      }
    } catch { /* Ignore invalid link candidates within the share text. */ }
  }
  if (supported.size > 1) return {error: "分享文案里有多个视频链接，请只保留要导入的一个。"};
  const [url] = supported;
  return url ? {url} : {error: "没有识别到链接。请粘贴 B 站或 YouTube 的公开单视频链接。"};
}

export async function fileSHA256(file: Blob, signal: AbortSignal, progress: (bytes: number) => void = () => {}) {
  const digest = sha256.create();
  const blockSize = 4 * 1024 * 1024;
  for (let offset = 0; offset < file.size; offset += blockSize) {
    signal.throwIfAborted();
    const end = Math.min(offset + blockSize, file.size);
    const block = await file.slice(offset, end).arrayBuffer();
    signal.throwIfAborted();
    digest.update(new Uint8Array(block));
    progress(end);
  }
  return bytesToHex(digest.digest());
}
