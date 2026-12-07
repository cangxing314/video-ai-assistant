"""Component-level Ollama load probe (not an end-to-end API benchmark)."""

import argparse
import asyncio
import json
import statistics
import time

import httpx

PROMPT = (
    "Summarize in one sentence. A binary search tree keeps the left child smaller than its parent "
    "and the right child greater. Lookup, insertion and deletion take time proportional to the tree "
    "height. A balanced tree keeps that height logarithmic; an unbalanced tree can degrade to a list."
)


def percentile(values, fraction):
    if not values:
        return None
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, round(fraction * (len(ordered) - 1))))
    return ordered[index]


async def one(client, model, index, max_tokens):
    started = time.perf_counter()
    try:
        response = await client.post("/chat/completions", json={
            "model": model,
            "temperature": 0,
            "max_tokens": max_tokens,
            "reasoning_effort": "none",
            "messages": [
                {"role": "system", "content": "Answer briefly and accurately."},
                {"role": "user", "content": PROMPT + f"\nVariant {index}."},
            ],
        })
        latency = time.perf_counter() - started
        body = response.json()
        if response.status_code != 200:
            return {"ok": False, "latency": latency, "error": response.text[:120]}
        return {"ok": True, "latency": latency, "tokens": body.get("usage", {}).get("total_tokens", 0)}
    except Exception as exc:  # noqa: BLE001
        return {"ok": False, "latency": time.perf_counter() - started, "error": type(exc).__name__}


async def measure(base_url, model, concurrency, requests, max_tokens):
    limits = httpx.Limits(max_connections=concurrency + 2, max_keepalive_connections=concurrency + 2)
    async with httpx.AsyncClient(base_url=base_url, timeout=180, trust_env=False, limits=limits) as client:
        await one(client, model, 0, max_tokens)  # cold-start/warm-up, not measured
        semaphore = asyncio.Semaphore(concurrency)

        async def bounded(index):
            async with semaphore:
                return await one(client, model, index, max_tokens)

        started = time.perf_counter()
        results = await asyncio.gather(*(bounded(index) for index in range(requests)))
        wall = time.perf_counter() - started

    ok = [item for item in results if item["ok"]]
    tokens = sum(item["tokens"] for item in ok)
    latencies = [item["latency"] for item in ok]
    return {
        "concurrency": concurrency,
        "requests": requests,
        "ok": len(ok),
        "errors": len(results) - len(ok),
        "wall_ms": round(wall * 1000, 1),
        "p50_ms": round(percentile(latencies, 0.50) * 1000, 1) if latencies else None,
        "p95_ms": round(percentile(latencies, 0.95) * 1000, 1) if latencies else None,
        "requests_per_second": round(len(ok) / wall, 2) if wall else None,
        "tokens_per_second": round(tokens / wall, 2) if wall else None,
        "tokens": tokens,
    }


async def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:11434/v1")
    parser.add_argument("--model", default="qwen3.5:4b")
    parser.add_argument("--concurrency", default="1,4,8")
    parser.add_argument("--requests", type=int, default=8)
    parser.add_argument("--max-tokens", type=int, default=96)
    parser.add_argument("--out")
    args = parser.parse_args()

    rows = []
    for concurrency in [int(value) for value in args.concurrency.split(",") if value]:
        row = await measure(args.base_url, args.model, concurrency, args.requests, args.max_tokens)
        rows.append(row)
        print(json.dumps(row, ensure_ascii=False), flush=True)
    if args.out:
        with open(args.out, "w", encoding="utf-8") as handle:
            json.dump({"model": args.model, "base_url": args.base_url, "rows": rows}, handle, ensure_ascii=False, indent=2)
    if any(row["errors"] for row in rows):
        raise SystemExit(1)


if __name__ == "__main__":
    asyncio.run(main())
