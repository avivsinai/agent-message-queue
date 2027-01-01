#!/usr/bin/env python3
"""Cap Go build cache size by approximate-LRU eviction of oldest-mtime bucket entries.

Eviction order is approximate because Go 1.26.12
(src/cmd/go/internal/cache/cache.go:337-370) updates entry access times at most
once per hour.
"""

import argparse
import os
from pathlib import Path

_HEX_DIGITS = frozenset("0123456789abcdef")
_MIB = 1024 * 1024


def _is_bucket_dir(entry: os.DirEntry[str]) -> bool:
    name = entry.name
    return (
        len(name) == 2
        and name[0] in _HEX_DIGITS
        and name[1] in _HEX_DIGITS
        and entry.is_dir(follow_symlinks=False)
    )


def prune_gocache(cache_dir: Path, max_bytes: int) -> tuple[int, int, int, int]:
    """Prune bucket entries in cache_dir until total bytes <= max_bytes.

    Returns (removed_files, freed_bytes, before_bytes, after_bytes).
    Top-level Go cache metadata files (README, trim.txt, testexpire.txt) are
    never removed.
    """
    if max_bytes < 0:
        raise ValueError("max_bytes must be non-negative")
    if not cache_dir.is_dir():
        return (0, 0, 0, 0)

    entries: list[tuple[int, int, str]] = []
    total_bytes = 0
    with os.scandir(cache_dir) as top_iter:
        buckets = [entry.path for entry in top_iter if _is_bucket_dir(entry)]

    for bucket in buckets:
        with os.scandir(bucket) as bucket_iter:
            for item in bucket_iter:
                if not item.is_file(follow_symlinks=False):
                    continue
                try:
                    st = item.stat(follow_symlinks=False)
                except FileNotFoundError:
                    continue
                total_bytes += st.st_size
                entries.append((st.st_mtime_ns, st.st_size, item.path))

    if total_bytes <= max_bytes:
        return (0, 0, total_bytes, total_bytes)

    entries.sort(key=lambda rec: (rec[0], rec[2]))
    removed = 0
    freed = 0
    remaining = total_bytes
    for _, size, path in entries:
        if remaining <= max_bytes:
            break
        try:
            os.unlink(path)
        except FileNotFoundError:
            continue
        removed += 1
        freed += size
        remaining -= size

    return (removed, freed, total_bytes, remaining)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Prune oldest Go build cache entries to stay under a byte cap."
    )
    parser.add_argument("cache_dir", type=Path, help="Path to GOCACHE directory")
    parser.add_argument(
        "--max-mb",
        type=float,
        default=768.0,
        help="Maximum retained bucket size in MiB (default: 768)",
    )
    args = parser.parse_args(argv)
    max_bytes = int(args.max_mb * _MIB)

    if not args.cache_dir.is_dir():
        print(f"gocache: {args.cache_dir} missing; nothing to prune")
        return 0

    removed, freed, before, after = prune_gocache(args.cache_dir, max_bytes)
    if removed == 0:
        print(
            f"gocache: {before / _MIB:.1f} MiB <= {args.max_mb:.1f} MiB; nothing pruned"
        )
    else:
        print(
            f"gocache: pruned {removed} files ({freed / _MIB:.1f} MiB); "
            f"{before / _MIB:.1f} MiB -> {after / _MIB:.1f} MiB "
            f"(cap {args.max_mb:.1f} MiB)"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
