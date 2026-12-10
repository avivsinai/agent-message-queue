#!/usr/bin/env python3
"""Execute the workflow's real ref guard against its dispatch inputs."""

import pathlib
import subprocess
import sys



def guard_script(path: pathlib.Path) -> str:
    lines = path.read_text().splitlines()
    for index, line in enumerate(lines):
        if line.strip() != "run: |":
            continue
        step = lines[max(0, index - 8):index]
        if not any(row.strip() == "- name: Require current workflow tooling" for row in step):
            continue
        script = []
        for row in lines[index + 1:]:
            if row.strip() and len(row) - len(row.lstrip()) <= len(line) - len(line.lstrip()):
                break
            script.append(row[10:] if row.startswith(" " * 10) else "")
        return "\n".join(script) + "\n"
    raise SystemExit("workflow ref guard is missing")


def main() -> None:
    guard = guard_script(pathlib.Path(sys.argv[1]))
    for name, ref_type, ref_name, expected in [
        ("default", "branch", "main", 0),
        ("tag", "tag", "v0.251.0", 1),
        ("topic", "branch", "fix/old-tooling", 1),
    ]:
        env = {
            "REF_TYPE": ref_type,
            "REF_NAME": ref_name,
            "DEFAULT_BRANCH": "main",
            "PATH": "/usr/bin:/bin",
        }
        result = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", guard],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode != expected:
            raise SystemExit(
                f"{name} workflow ref returned {result.returncode}, "
                f"want {expected}: {result.stderr}"
            )
        if expected and ref_name not in result.stdout:
            raise SystemExit(
                f"{name} refusal does not name the selected ref: {result.stdout}"
            )


if __name__ == "__main__":
    main()
