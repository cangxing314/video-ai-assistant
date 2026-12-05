import {sha256} from "@noble/hashes/sha2.js";
import {bytesToHex} from "@noble/hashes/utils.js";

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
