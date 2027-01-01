"""Verify release CI on pinned commits, including the individual macOS jobs."""

import json
import subprocess
import sys
import time


def rows(repo, path, field):
    data = subprocess.check_output(
        ["gh", "api", "--paginate", "--slurp", f"repos/{repo}/actions/{path}"], timeout=60
    )
    return [row for page in json.loads(data) for row in page[field]]


def successful_run(repo, sha, *, pr=None, base=None, wait=False):
    event = "pull_request" if pr else "push"
    query = "event=pull_request" if pr else "event=push&branch=main"
    path = f"workflows/ci.yml/runs?{query}&head_sha={sha}&per_page=100"

    def matches(run):
        if run["event"] != event or run["head_sha"] != sha:
            return False
        if not pr:
            return run["head_branch"] == "main"
        return any(
            p["number"] == pr and p["head"]["sha"] == sha
            and p["base"]["ref"] == "main" and p["base"]["sha"] == base
            for p in run["pull_requests"]
        )

    deadline = time.monotonic() + 55 * 60
    while True:
        runs = filter(matches, rows(repo, path, "workflow_runs"))
        run = max(runs, key=lambda r: r["id"], default=None)
        name = f"ci run {run['id']}" if run else f"{event} ci run for {sha}"
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise SystemExit(f"Release refused because {name} did not finish within 55 minutes.")
        if run and run["status"] == "completed":
            if run["conclusion"] != "success":
                raise SystemExit(f"Release refused because {name} ended with {run['conclusion']}.")
            return run
        if not wait:
            raise SystemExit(f"Release refused because {name} has no completed result.")
        print(f"Waiting for {name} on the merged release tree.", flush=True)
        time.sleep(min(30, remaining))


def require_macos(repo, run):
    jobs = rows(repo, f"runs/{run['id']}/jobs?per_page=100", "jobs")
    for worker in ("macos_cli", "macos_board_launch", "macos_rest"):
        results = [
            j["conclusion"] for j in jobs if j["name"] == worker
            and j["run_id"] == run["id"] and j["head_sha"] == run["head_sha"]
            and j["status"] == "completed"
        ]
        if results != ["success"]:
            raise SystemExit(f"Release refused because ci run {run['id']} reports {worker} as {results or 'missing'}.")


if __name__ == "__main__":
    if sys.argv[1] == "pr":
        _, _, repository, main, head, number = sys.argv
        push = successful_run(repository, main)
        require_macos(repository, successful_run(repository, head, pr=int(number), base=main))
        print(push.get("html_url") or push["id"])
    elif sys.argv[1] == "tag":
        _, _, repository, merged = sys.argv
        require_macos(repository, successful_run(repository, merged, wait=True))
    else:
        raise SystemExit("Expected pr or tag.")
