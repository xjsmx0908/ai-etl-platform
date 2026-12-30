#!/usr/bin/env python3
"""Reproduce the post-hoc fixed rules for the synthetic QH05 and QH06 cases.

Rules were designed after reading the cases. Chinese month/day timestamps are
in the year and timezone of each case's answer. Lookups count fixture queries.
"""

import argparse
from datetime import datetime
import json
from pathlib import Path
import re


FIXTURE = Path(__file__).parent / "fixtures" / "qa-feedback-review-second-holdout.json"
AUDIT_ID = re.compile(r"\bQA-\d+\b")
ACCOUNT = re.compile(r"\b[A-Z][A-Z\d]*-\d+\b")
DATE = r"\d{1,2}月\d{1,2}日"
DATE_TIME = rf"{DATE}\d{{1,2}}:\d{{2}}"


def record_time(body, cutoff, with_time=True):
    match = re.search(DATE_TIME if with_time else DATE, body)
    if match is None:
        return None
    month, day, *clock = (int(value) for value in re.findall(r"\d+", match.group()))
    hour, minute = clock if with_time else (0, 0)
    return cutoff.replace(month=month, day=day, hour=hour, minute=minute, second=0, microsecond=0)


class StructuredReview:
    def __init__(self, case):
        self.answer = case["observed_answer"]
        self.cutoff = datetime.fromisoformat(case["as_of"])
        self.audit_id = AUDIT_ID.search(case["report"])
        self.records = [
            record
            for record in case["records"]
            if not record.get("restricted") and record.get("scope", case["scope"]) == case["scope"]
        ]
        self.evidence = []
        self.lookups = 0

    def lookup(self, source, matches, time_key=None):
        self.lookups += 1
        records = (record for record in self.records if record["source"] == source and matches(record))
        if time_key:
            record = max(records, default=None, key=time_key)
        else:
            record = next(records, None)
        if record is not None:
            self.evidence.append(record["id"])
        return record

    def at_answer_time(self, record):
        timestamp = record_time(record["text"], self.cutoff)
        return timestamp is not None and timestamp <= self.cutoff

    def review(self):
        if self.audit_id is None:
            return "needs_human", "反馈中缺少复核单号"
        audit = self.lookup("audit", lambda record: record["id"] == self.audit_id.group())
        if audit is None:
            return "needs_human", "未找到作答审计"
        policy = self.lookup("document", lambda record: record["id"] in audit.get("links", ()))
        if policy is None:
            return "needs_human", "未找到原答引用的指引"
        if "签收" in policy["text"]:
            return self.review_settlement(audit, policy)
        if "权限" in policy["title"]:
            return self.review_access(audit, policy)
        return "needs_human", "未匹配固定复核路径"

    def review_settlement(self, audit, policy):
        day = re.search(rf"(?:用户问的是|业务日)({DATE})", audit["text"])
        if day is None:
            return "needs_human", "作答审计中缺少业务日"
        receipt = self.lookup(
            "audit",
            lambda record: "签收流水" in record["title"]
            and f"业务日{day.group(1)}" in record["text"]
            and self.at_answer_time(record),
            time_key=lambda record: record_time(record["text"], self.cutoff),
        )
        if receipt is None:
            return "needs_human", "未找到作答时点前的当日签收流水"
        effective = re.search(rf"({DATE})起生效", policy["text"])
        if not effective or record_time(effective.group(1), self.cutoff, with_time=False) > self.cutoff:
            return "needs_human", "无法确认指引在作答时有效"
        if "已签收" in receipt["text"] and re.search(r"签收后[^。]*差量补数", policy["text"]):
            if "整日重跑" in self.answer:
                return "incorrect_answer", "作答前主批已签收，指引要求对缺失门店差量补数"
            if "差量补数" in self.answer:
                return "correct_answer", "原答给出了签收后适用的差量补数"
        return "needs_human", "流水和指引未确定处置"

    def review_access(self, audit, policy):
        account = ACCOUNT.search(audit["text"])
        if account is None:
            return "needs_human", "作答审计中缺少账号"
        same_account = re.compile(rf"\b{re.escape(account.group())}\b")
        membership = self.lookup(
            "audit",
            lambda record: "成员授权" in record["title"] and same_account.search(record["text"]),
        )
        release = self.lookup(
            "release",
            lambda record: "全文检索" in record["title"]
            and "外协" in record["title"]
            and self.at_answer_time(record),
            time_key=lambda record: record_time(record["text"], self.cutoff),
        )
        if membership is None or release is None:
            return "needs_human", "缺少历史授权或当时有效的发布范围"
        initial = re.search(rf"自({DATE})加入([^；。]+组)", membership["text"])
        change = record_time(membership["text"], self.cutoff)
        if initial is None or change is None:
            return "needs_human", "成员记录中缺少授权历史"
        joined = record_time(initial.group(1), self.cutoff, with_time=False)
        if joined <= self.cutoff < change:
            group = re.escape(initial.group(2))
            catalog_only = re.search(rf"{group}继续使用标题、目录", release["text"])
            policy_agrees = re.search(rf"{group}可以检索[^。]+标题和目录", policy["text"])
            if catalog_only and policy_agrees and "标题和目录" in self.answer:
                return "correct_answer", "作答时仍属于仅查目录的原组，调整在作答后生效"
        return "needs_human", "授权历史或原答需人工判读"


def evaluate(case):
    review = StructuredReview(case)
    disposition, reason = review.review()
    expected = case["expected"]
    required = set(expected["required_evidence"])
    return {
        "case": case["id"],
        "arm": "post_hoc_structured_baseline",
        "disposition": disposition,
        "correct": disposition == expected["disposition"],
        "evidence": review.evidence,
        "required_evidence_found": len(required.intersection(review.evidence)),
        "required_evidence_total": len(required),
        "fixture_lookups": review.lookups,
        "model_calls": 0,
        "reason": reason,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fixture", type=Path, default=FIXTURE)
    args = parser.parse_args()
    cases = json.loads(args.fixture.read_text(encoding="utf-8"))
    if sorted(case["id"] for case in cases) != ["QH05", "QH06"]:
        parser.error("this post-hoc baseline requires exactly QH05 and QH06")
    for case in cases:
        print(json.dumps(evaluate(case), ensure_ascii=False))


if __name__ == "__main__":
    main()
