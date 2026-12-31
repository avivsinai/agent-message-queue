#!/usr/bin/env python3

import os
from pathlib import Path
import stat
import subprocess
import tempfile
import textwrap
import unittest


class TestShardsTest(unittest.TestCase):
    def test_runs_each_listed_test_once(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            package = root / "package"
            package.mkdir()
            fake_bin = root / "bin"
            fake_bin.mkdir()
            test_binary = root / "fake-test.py"
            test_binary.write_text(
                textwrap.dedent(
                    """\
                    #!/usr/bin/env python3
                    import sys
                    if any(arg.startswith("-test.list=") for arg in sys.argv[1:]):
                        print("TestAlpha")
                        print("ExampleBeta")
                        print("FuzzGamma")
                    else:
                        selected = next(arg for arg in sys.argv[1:] if arg.startswith("-test.run="))
                        print("ran " + selected)
                    """
                )
            )
            test_binary.chmod(0o700)
            go = fake_bin / "go"
            go.write_text(
                textwrap.dedent(
                    """\
                    #!/usr/bin/env python3
                    import os
                    from pathlib import Path
                    import shutil
                    import sys
                    if sys.argv[1] == "list":
                        print(os.environ["FAKE_PACKAGE"])
                    elif sys.argv[1:3] == ["test", "-c"]:
                        output = Path(sys.argv[sys.argv.index("-o") + 1])
                        shutil.copy2(os.environ["FAKE_TEST_BINARY"], output)
                        output.chmod(0o700)
                    else:
                        raise SystemExit("unexpected go command: " + repr(sys.argv))
                    """
                )
            )
            go.chmod(go.stat().st_mode | stat.S_IXUSR)
            env = os.environ.copy()
            env.update(
                PATH=str(fake_bin) + os.pathsep + env["PATH"],
                FAKE_PACKAGE=str(package),
                FAKE_TEST_BINARY=str(test_binary),
            )
            script = Path(__file__).with_name("test_shards.py")
            result = subprocess.run(
                [script, "./package", "3"],
                text=True,
                capture_output=True,
                env=env,
                timeout=5,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("3 tests over 3 shards", result.stdout)
            for name in ("TestAlpha", "ExampleBeta", "FuzzGamma"):
                self.assertEqual(result.stdout.count(name), 1, result.stdout)
            self.assertEqual(result.stdout.count("===== test shard"), 3, result.stdout)


if __name__ == "__main__":
    unittest.main()
