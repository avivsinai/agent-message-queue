#!/usr/bin/env python3
"""Select a deterministic, verdict- and size-stratified quality-audit sample."""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from typing import Any

MIN_SAMPLE = 20
MAX_SAMPLE = 30


def rank_key(task: dict[str, Any], seed: str, stratum: str) -> bytes:
    identity = "\n".join(str(task.get(field, "")) for field in ("task", "sha", "model", "team"))
    return hashlib.sha256(f"{seed}\n{stratum}\n{identity}".encode("utf-8")).digest()


def take_size_diverse(tasks: list[dict[str, Any]], count: int, seed: str, stratum: str) -> list[dict[str, Any]]:
    """Take a seeded sample, rotating through sizes instead of taking all small tasks."""
    by_size: dict[str, list[dict[str, Any]]] = {}
    for task in sorted(tasks, key=lambda item: rank_key(item, seed, stratum)):
        by_size.setdefault(task["size"], []).append(task)
    sizes = sorted(by_size, key=lambda size: hashlib.sha256(f"{seed}\nsize\n{size}".encode()).digest())
    selected: list[dict[str, Any]] = []
    while len(selected) < count:
        progressed = False
        for size in sizes:
            if by_size[size] and len(selected) < count:
                selected.append(by_size[size].pop(0))
                progressed = True
        if not progressed:
            break
    return selected


def select_tasks(document: dict[str, Any], count: int) -> list[dict[str, Any]]:
    if not MIN_SAMPLE <= count <= MAX_SAMPLE:
        raise ValueError(f"sample size must be {MIN_SAMPLE}..{MAX_SAMPLE}")
    window = document.get("window")
    if not isinstance(window, dict) or not all(isinstance(window.get(key), str) and window[key] for key in ("since", "until")):
        raise ValueError("input needs window.since and window.until")
    tasks = document.get("tasks")
    if not isinstance(tasks, list) or len(tasks) < MIN_SAMPLE:
        raise ValueError(f"input needs at least {MIN_SAMPLE} tasks")
    seen: set[str] = set()
    for task in tasks:
        if not isinstance(task, dict) or not isinstance(task.get("task"), str) or not task["task"]:
            raise ValueError("every task needs a non-empty task id")
        if task["task"] in seen:
            raise ValueError(f"duplicate task id: {task['task']}")
        seen.add(task["task"])
        if task.get("first_verdict") not in {"pass", "fix", "takeover"}:
            raise ValueError(f"invalid first_verdict for {task['task']}")
        if task.get("size") not in {"S", "M", "L"}:
            raise ValueError(f"invalid size for {task['task']}")

    actual_count = min(count, len(tasks))
    seed = f"{window['since']}\n{window['until']}"
    passed = [task for task in tasks if task["first_verdict"] == "pass"]
    non_passed = [task for task in tasks if task["first_verdict"] != "pass"]
    non_pass_goal = actual_count // 5
    pass_goal = actual_count - non_pass_goal
    selected = take_size_diverse(passed, pass_goal, seed, "pass")
    selected += take_size_diverse(non_passed, non_pass_goal, seed, "non-pass")

    # An underrepresented verdict gives its unused slots to the other verdict.
    selected_ids = {task["task"] for task in selected}
    remainder = [task for task in tasks if task["task"] not in selected_ids]
    selected += take_size_diverse(remainder, actual_count - len(selected), seed, "fill")
    return sorted(selected, key=lambda task: (str(task.get("delivered_at", "")), task["task"]))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--count", type=int, choices=range(MIN_SAMPLE, MAX_SAMPLE + 1), default=25)
    args = parser.parse_args()
    try:
        document = json.load(sys.stdin)
        if not isinstance(document, dict):
            raise ValueError("input must be a JSON object")
        selected = select_tasks(document, args.count)
    except (json.JSONDecodeError, ValueError) as error:
        parser.exit(2, f"sample: {error}\n")
    json.dump({"window": document["window"], "tasks": selected}, sys.stdout, indent=2, ensure_ascii=False)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
