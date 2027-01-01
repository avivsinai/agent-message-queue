#!/usr/bin/env python3

import os
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import prune_gocache


class PruneGoCacheTest(unittest.TestCase):
    def test_prunes_oldest_bucket_entries_and_preserves_metadata(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            # Top-level Go cache metadata and non-bucket dirs must stay intact.
            for meta in ("README", "trim.txt", "testexpire.txt"):
                (root / meta).write_bytes(b"meta")
            extra_dir = root / "zz"
            extra_dir.mkdir()
            (extra_dir / "keep").write_bytes(b"x" * 100)

            b0 = root / "00"
            b1 = root / "ff"
            b0.mkdir()
            b1.mkdir()

            old_a = b0 / "aaaa-d"
            old_b = b1 / "bbbb-d"
            mid_c = b0 / "cccc-d"
            new_d = b1 / "dddd-d"

            for path, size, mtime in (
                (old_a, 40, 1000),
                (old_b, 40, 2000),
                (mid_c, 40, 3000),
                (new_d, 40, 4000),
            ):
                path.write_bytes(b"x" * size)
                os.utime(path, (mtime, mtime))

            removed, freed, before, after = prune_gocache.prune_gocache(root, 80)

            self.assertEqual((removed, freed, before, after), (2, 80, 160, 80))
            self.assertFalse(old_a.exists())
            self.assertFalse(old_b.exists())
            self.assertTrue(mid_c.exists())
            self.assertTrue(new_d.exists())
            for meta in ("README", "trim.txt", "testexpire.txt"):
                self.assertTrue((root / meta).exists())
            self.assertTrue((extra_dir / "keep").exists())

    def test_noop_when_within_cap_or_missing(self):
        with tempfile.TemporaryDirectory() as temp:
            missing = Path(temp) / "missing"
            self.assertEqual(prune_gocache.prune_gocache(missing, 100), (0, 0, 0, 0))

            root = Path(temp) / "cache"
            bucket = root / "0a"
            bucket.mkdir(parents=True)
            entry = bucket / "item-d"
            entry.write_bytes(b"x" * 50)

            self.assertEqual(prune_gocache.prune_gocache(root, 50), (0, 0, 50, 50))
            self.assertTrue(entry.exists())


if __name__ == "__main__":
    unittest.main()
