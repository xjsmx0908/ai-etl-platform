#!/usr/bin/env python3
"""Create counterbalanced, blinded evidence packets for human review.

The input is JSONL produced by the feedback evidence runner. Each row has one
arm of one trial and contains the question, observed answer, and records that
arm actually read. The coordinator key maps reviewer packet IDs to the source
rows for comparison after the reviewers submit their decisions.
"""

from __future__ import annotations

import argparse
import json
import random
import sys
from pathlib import Path
from typing import Any

ARMS = {"fixed", "agent"}
PACKET_FIELDS = ("report", "as_of", "scope", "observed_answer")
EVIDENCE_FIELDS = ("id", "source", "title", "text")
REVIEW_INSTRUCTIONS = """知识库问答反馈盲审

逐条阅读材料，判断原回答在回答时刻和授权范围内是否适用。请只查看分配给你的证据包。每条从打开本条材料开始计时，到提交本条结果为止。不要根据包编号推测组别，也不要查看协调员密钥。

请在 decisions.jsonl 中为每条记录填写以下字段。

- packet_id 填证据包编号。
- elapsed_seconds 填从打开本条材料到提交结果的秒数。
- disposition 填 incorrect_answer、correct_answer 或 needs_human。
- reason 写一句材料支持的事实。
- evidence_ids 填实际引用的记录 ID 列表。
- next_step 写一句具体处置或仍需补查的材料。

若材料不足、记录冲突或有权限限制，选择 needs_human 并写清需要谁核对什么。
"""


def _normalize_evidence(packet: dict[str, Any]) -> list[dict[str, Any]]:
    evidence = packet.get("evidence", [])
    if not isinstance(evidence, list):
        raise TypeError("packet evidence must be a list")
    scope = packet["scope"]
    by_id: dict[str, dict[str, Any]] = {}
    for index, record in enumerate(evidence, 1):
        if not isinstance(record, dict):
            raise TypeError(f"evidence item {index} must be an object")
        for field in EVIDENCE_FIELDS:
            if not isinstance(record.get(field), str) or not record[field].strip():
                raise ValueError(f"evidence item {index} is missing {field}")
        if record["id"] in by_id:
            raise ValueError(f"duplicate evidence id {record['id']}")
        if record.get("restricted"):
            raise ValueError(f"evidence item {record['id']} is restricted")
        if record.get("scope") not in (None, "", scope):
            raise ValueError(f"evidence item {record['id']} is outside the packet scope")
        normalized = {field: record[field] for field in EVIDENCE_FIELDS}
        if record.get("scope"):
            normalized["scope"] = record["scope"]
        by_id[record["id"]] = normalized
    return [by_id[record_id] for record_id in sorted(by_id)]


def normalize_packet(packet: dict[str, Any]) -> dict[str, Any]:
    if not isinstance(packet, dict):
        raise TypeError("packet must be an object")
    for field in PACKET_FIELDS:
        value = packet.get(field)
        if not isinstance(value, str) or not value.strip():
            raise ValueError(f"packet field {field} must be a non-empty string")
    return {**{field: packet[field] for field in PACKET_FIELDS}, "evidence": _normalize_evidence(packet)}


def load_pairs(path: Path, trial: int) -> dict[str, dict[str, dict[str, Any]]]:
    pairs: dict[str, dict[str, dict[str, Any]]] = {}
    with path.open(encoding="utf-8") as stream:
        for line_number, line in enumerate(stream, 1):
            if not line.strip():
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError as exc:
                raise ValueError(f"line {line_number}: invalid JSON: {exc}") from exc
            if not isinstance(row, dict):
                raise TypeError(f"line {line_number}: expected an object")
            row_trial = row.get("trial", row.get("repetition"))
            if type(row_trial) is not int or row_trial < 1:
                raise ValueError(f"line {line_number}: trial must be positive")
            if row_trial != trial:
                continue
            case_id = row.get("case_id")
            arm = row.get("arm")
            if not isinstance(case_id, str) or not case_id.strip():
                raise ValueError(f"line {line_number}: missing case_id")
            if arm not in ("fixed", "agent"):
                raise ValueError(f"line {line_number}: arm must be fixed or agent")
            by_arm = pairs.setdefault(case_id, {})
            if arm in by_arm:
                raise ValueError(f"case {case_id} trial {row_trial} has duplicate {arm} row")
            packet = normalize_packet(row.get("packet", row))
            if "observed_ids" in row:
                observed_ids = row["observed_ids"]
                packet_ids = [record["id"] for record in packet["evidence"]]
                if not isinstance(observed_ids, list) or not all(isinstance(record_id, str) for record_id in observed_ids):
                    raise ValueError(f"line {line_number}: observed_ids must be a list of strings")
                if sorted(observed_ids) != packet_ids:
                    raise ValueError(f"line {line_number}: packet evidence does not match observed_ids")
            by_arm[arm] = packet
    if not pairs:
        raise ValueError(f"no rows for trial {trial}")
    for case_id, by_arm in pairs.items():
        if set(by_arm) != ARMS:
            raise ValueError(f"case {case_id} trial {trial} must have exactly one fixed and one agent row")
        fixed = by_arm["fixed"]
        agent = by_arm["agent"]
        for field in PACKET_FIELDS:
            if fixed[field] != agent[field]:
                raise ValueError(f"case {case_id}: fixed and agent packets differ in {field}")
    return pairs


def write_jsonl(path: Path, rows: list[dict[str, Any]]) -> None:
    with path.open("w", encoding="utf-8", newline="\n") as stream:
        for row in rows:
            stream.write(json.dumps(row, ensure_ascii=False, separators=(",", ":")) + "\n")


def build_packets(
    pairs: dict[str, dict[str, dict[str, Any]]], seed: int | None, trial: int,
) -> tuple[list[list[dict[str, Any]]], list[dict[str, Any]]]:
    rng = random.Random(seed)
    pair_order = sorted(pairs)
    rng.shuffle(pair_order)
    ids = iter(rng.sample(range(10**9), 2 * len(pairs)))
    reviewer_rows: list[list[dict[str, Any]]] = [[], []]
    key_rows: list[dict[str, Any]] = []
    for index, case_id in enumerate(pair_order):
        first_reviewer = index % 2
        for arm in ("fixed", "agent"):
            packet = pairs[case_id][arm]
            packet_id = f"P-{next(ids):09d}"
            reviewer = first_reviewer if arm == "fixed" else 1 - first_reviewer
            reviewer_rows[reviewer].append({"packet_id": packet_id, **packet})
            key_rows.append({
                "packet_id": packet_id,
                "case_id": case_id,
                "arm": arm,
                "trial": trial,
                "reviewer": reviewer + 1,
            })
    for rows in reviewer_rows:
        rng.shuffle(rows)
    key_rows.sort(key=lambda row: row["packet_id"])
    return reviewer_rows, key_rows


def _decision_template(rows: list[dict[str, Any]]) -> list[dict[str, Any]]:
    return [{
        "packet_id": row["packet_id"],
        "elapsed_seconds": None,
        "disposition": "",
        "reason": "",
        "evidence_ids": [],
        "next_step": "",
    } for row in rows]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path, help="feedback evidence JSONL")
    parser.add_argument("output", type=Path, help="new output directory")
    parser.add_argument("--seed", type=int, help="optional private seed for reproducible assignment")
    parser.add_argument("--trial", "--repetition", dest="trial", type=int, default=1, help="trial to review")
    args = parser.parse_args()
    try:
        if args.trial < 1:
            raise ValueError("trial must be positive")
        pairs = load_pairs(args.results, args.trial)
        reviewers, key = build_packets(pairs, args.seed, args.trial)
        args.output.mkdir(mode=0o700, parents=True)
        for index, rows in enumerate(reviewers, start=1):
            reviewer_dir = args.output / f"reviewer-{index}"
            reviewer_dir.mkdir(mode=0o700)
            write_jsonl(reviewer_dir / "packets.jsonl", rows)
            write_jsonl(reviewer_dir / "decisions-template.jsonl", _decision_template(rows))
            (reviewer_dir / "instructions.txt").write_text(REVIEW_INSTRUCTIONS, encoding="utf-8")
        write_jsonl(args.output / "coordinator-key.jsonl", key)
    except (OSError, TypeError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    print(f"created {len(pairs)} paired cases in {args.output}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
