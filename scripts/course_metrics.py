"""Score saved local course reviews or manually aligned transcription excerpts."""

import argparse
from collections import Counter
import json
from pathlib import Path
import unicodedata

from local_baseline import BaselineError, local_file, require


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8-sig"))


def normalize(text):
    return "".join(char for char in unicodedata.normalize("NFKC", text).casefold()
                   if not char.isspace() and not unicodedata.category(char).startswith("P"))


def edit_distance(reference, hypothesis):
    previous = list(range(len(hypothesis) + 1))
    for i, expected in enumerate(reference, 1):
        current = [i]
        for j, actual in enumerate(hypothesis, 1):
            current.append(min(current[-1] + 1, previous[j] + 1, previous[j - 1] + (expected != actual)))
        previous = current
    return previous[-1]


def transcription_metrics(samples, folder):
    results = []
    for row in samples:
        reference = normalize(local_file(folder, row["reference"]).read_text(encoding="utf-8-sig"))
        hypothesis = normalize(local_file(folder, row["hypothesis"]).read_text(encoding="utf-8-sig"))
        require(reference, "A transcription excerpt needs a nonempty reference")
        duration, elapsed = row["duration_ms"], row["elapsed_ms"]
        require(type(duration) is int and duration > 0 and type(elapsed) is int and elapsed >= 0,
                "Transcription duration and elapsed time need valid milliseconds")
        terms = {normalize(term): term for term in row["terms"]}
        require(all(terms) and all(term in reference for term in terms), "Keywords must appear in the reference")
        edits = edit_distance(reference, hypothesis)
        missed = [source for term, source in terms.items() if term not in hypothesis]
        results.append({"sample_id": row["sample_id"], "reference_chars": len(reference), "edit_distance": edits,
                        "cer": edits / len(reference), "terms": len(terms), "missed_terms": missed,
                        "duration_ms": duration, "elapsed_ms": elapsed, "rtf": elapsed / duration})
    require(results and len({row["sample_id"] for row in results}) == len(results),
            "Transcription samples must have unique IDs")
    total_chars = sum(row["reference_chars"] for row in results)
    terms = sum(row["terms"] for row in results)
    return {"samples": results, "sample_count": len(results), "reference_chars": total_chars, "terms": terms,
            "cer": sum(row["edit_distance"] for row in results) / total_chars,
            "term_hit_rate": 1 - sum(len(row["missed_terms"]) for row in results) / terms if terms else None}


def review_template(experiment):
    return {"experiment_id": experiment["id"], "cases": [
        {"case_id": item["case"]["case_id"], "correct": None, "answer_state": None, "claims": [], "notes": ""}
        for item in experiment["results"] if item.get("output") is not None
    ]}


def review_metrics(experiment, reviews):
    require(reviews["experiment_id"] == experiment["id"], "Review belongs to a different experiment")
    cases = {item["case"]["case_id"]: item for item in experiment["results"] if item.get("output") is not None}
    counts = Counter()
    seen = set()
    for review in reviews["cases"]:
        case_id = review["case_id"]
        require(case_id in cases and case_id not in seen, "Review has a duplicate or unknown case")
        seen.add(case_id)
        output = cases[case_id]["output"]
        correct, state, claims = review["correct"], review["answer_state"], review["claims"]
        if correct is None and state is None and not claims:
            continue
        require(type(correct) is bool and state in {"answered", "abstained", "no_answer"},
                f"{case_id} needs a correctness decision and answer state")
        # Resolve the review's source IDs within this question only.
        sources = {cite["evidence_id"] for cite in output.get("evidence") or []}
        sources.update(frame["frame_id"] for frame in (output.get("collaboration") or {}).get("frames") or [])
        # Adjacent transcript cues are cited by their original evidence IDs, so they are valid sources too.
        sources.update(cue["evidence_id"] for cue in (output.get("additions") or {}).get("transcript_context") or [])
        for claim in claims:
            referenced = claim["evidence_ids"]
            require(bool(claim["text"].strip()) and type(claim["supported"]) is bool
                    and isinstance(referenced, list) and all(source in sources for source in referenced)
                    and (not claim["supported"] or bool(referenced)), f"{case_id} has an invalid claim review")
            counts["claims"] += 1
            counts["supported"] += claim["supported"]
        if state == "answered":
            require(bool(claims), f"{case_id} needs the factual claims broken out for review")
        else:
            require(not claims, f"{case_id} has claims marked as an unanswered question")
        counts["reviewed"] += 1
        counts["correct"] += correct
        counts["no_answer"] += state == "no_answer"
        if cases[case_id]["case"]["expected"].get("must_abstain"):
            counts["unanswerable"] += 1
            counts["false_answer"] += state == "answered"
        else:
            counts["answerable"] += 1
            counts["false_refusal"] += state == "abstained"
    return {"total": len(experiment["results"]), "reviewable": len(cases), "reviewed": counts["reviewed"],
            "accuracy": fraction(counts, "correct", "reviewed"),
            "claim_support": fraction(counts, "supported", "claims"), "claim_count": counts["claims"],
            "no_answer": counts["no_answer"],
            "false_refusal": fraction(counts, "false_refusal", "answerable"), "answerable": counts["answerable"],
            "false_answer": fraction(counts, "false_answer", "unanswerable"), "unanswerable": counts["unanswerable"]}


def fraction(counts, numerator, denominator):
    return counts[numerator] / counts[denominator] if counts[denominator] else None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--asr", type=Path, metavar="SAMPLES")
    mode.add_argument("--review", type=Path, nargs=2, metavar=("REPORT", "REVIEWS"))
    args = parser.parse_args()
    try:
        if args.asr:
            result = transcription_metrics(read_json(args.asr), args.asr.resolve().parent)
        else:
            report, reviews = map(read_json, args.review)
            result = review_metrics(report["experiment"], reviews)
    except (BaselineError, KeyError, OSError, TypeError, ValueError) as error:
        parser.error(str(error))
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
