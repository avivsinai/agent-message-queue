#!/usr/bin/env python3
"""Run one Go package's tests in isolated test-binary processes."""

import argparse
import collections
import concurrent.futures
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

TEST_NAME = re.compile(r"(?:Test|Example|Fuzz)\S+")


def arguments():
    parser = argparse.ArgumentParser(
        usage="%(prog)s <package> <n> [-- [-v] [-count=N] [-timeout=DURATION]]",
        description=__doc__,
    )
    parser.add_argument("package")
    parser.add_argument("shards", type=int)
    parser.add_argument("go_args", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if args.shards < 1:
        parser.error("n must be positive")
    if args.go_args[:1] == ["--"]:
        args.go_args = args.go_args[1:]
    return args


def translated_flags(flags):
    test_flags = ["-test.timeout=10m"]
    for flag in flags:
        if flag == "-v":
            test_flags.append("-test.v")
        elif flag.startswith("-count=") and flag != "-count=":
            test_flags.append("-test." + flag.removeprefix("-"))
        elif flag.startswith("-timeout=") and flag != "-timeout=":
            test_flags = [f for f in test_flags if not f.startswith("-test.timeout=")]
            test_flags.append("-test." + flag.removeprefix("-"))
        else:
            raise ValueError(f"unsupported go test flag {flag!r}; use -v, -count=N, or -timeout=DURATION")
    return test_flags


def run(command, **kwargs):
    return subprocess.run(command, text=True, errors="replace", capture_output=True, **kwargs)


def listed_names(output):
    return [line for line in output.splitlines() if TEST_NAME.fullmatch(line)]


def fail(message, result=None):
    print(f"test shards: {message}", file=sys.stderr)
    if result is not None:
        sys.stderr.write(result.stdout)
        sys.stderr.write(result.stderr)
    raise SystemExit(1)


def print_result(result):
    outcome = "PASS" if result["returncode"] == 0 else "FAIL"
    print(
        f"===== test shard {result['index'] + 1}/{result['total']}: "
        f"{len(result['names'])} tests, {result['elapsed']:.1f}s, {outcome} =====",
        flush=True,
    )
    sys.stdout.write(result["stdout"])
    sys.stdout.write(result["stderr"])
    sys.stdout.flush()


def main():
    args = arguments()
    try:
        test_flags = translated_flags(args.go_args)
    except ValueError as err:
        fail(str(err))

    package_dir_result = run(["go", "list", "-f", "{{.Dir}}", args.package])
    if package_dir_result.returncode != 0:
        fail(f"cannot locate {args.package}", package_dir_result)
    package_paths = package_dir_result.stdout.splitlines()
    if len(package_paths) != 1:
        fail(f"{args.package} selects {len(package_paths)} packages, want one")
    package_dir = Path(package_paths[0]).resolve()

    with tempfile.TemporaryDirectory(prefix=".test-shards-", dir=package_dir) as temp:
        temp_dir = Path(temp)
        original = temp_dir / "package.test"
        build = run(
            ["go", "test", "-c", "-o", str(original), *args.go_args, "."],
            cwd=package_dir,
        )
        if build.returncode != 0:
            fail(f"cannot compile {args.package}", build)

        listing = run([str(original), "-test.list=.", *test_flags], cwd=package_dir)
        if listing.returncode != 0:
            fail(f"cannot list {args.package}", listing)
        names = listed_names(listing.stdout)
        if not names:
            fail(f"{args.package} listed no tests")
        duplicates = [name for name, count in collections.Counter(names).items() if count != 1]
        if duplicates:
            fail(f"listed test names are not unique: {', '.join(duplicates)}")
        if args.shards > len(names):
            fail(f"{len(names)} listed tests cannot fill {args.shards} shards")

        shard_names = [names[index::args.shards] for index in range(args.shards)]
        assigned = [name for shard in shard_names for name in shard]
        if collections.Counter(assigned) != collections.Counter(names):
            missing = sorted(set(names) - set(assigned))
            repeated = sorted(name for name, count in collections.Counter(assigned).items() if count != 1)
            fail(f"assignment error: missing={missing}, repeated={repeated}")

        def execute(index, selected):
            executable = temp_dir / f"shard-{index}" / original.name
            executable.parent.mkdir()
            shutil.copy2(original, executable)
            expression = "^(?:" + "|".join(re.escape(name) for name in selected) + ")$"
            started = time.monotonic()
            result = run(
                [str(executable), "-test.run=" + expression, *test_flags],
                cwd=package_dir,
            )
            return {
                "index": index,
                "total": args.shards,
                "names": selected,
                "elapsed": time.monotonic() - started,
                "returncode": result.returncode,
                "stdout": result.stdout,
                "stderr": result.stderr,
            }

        print(f"test shards: {len(names)} tests over {args.shards} shards", flush=True)
        failed = []
        with concurrent.futures.ThreadPoolExecutor(max_workers=args.shards) as pool:
            futures = [pool.submit(execute, index, selected) for index, selected in enumerate(shard_names)]
            for future in concurrent.futures.as_completed(futures):
                result = future.result()
                if result["returncode"] == 0:
                    print_result(result)
                else:
                    failed.append(result)
        for result in failed:
            print_result(result)
        if failed:
            fail(f"{len(failed)} of {args.shards} shards failed")


if __name__ == "__main__":
    main()
