import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]


class BuildTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        shutil.copy(ROOT / "Makefile", self.root)
        self.scripts = self.root / "scripts"
        self.scripts.mkdir()
        shutil.copy(ROOT / "scripts/check-plist.py", self.scripts)
        self.plist = self.root / "Resources/Info.plist"
        self.plist.parent.mkdir()
        shutil.copy(ROOT / "Resources/Info.plist", self.plist)

    def make(self, target):
        return subprocess.run(["make", "-j8", target], cwd=self.root, text=True, capture_output=True,
                              env={"PATH": f"{self.scripts}:{os.environ['PATH']}", "HOME": str(self.root)})

    def test_checks_every_shell_script(self):
        for name in ["a.sh", "b.sh", "c.sh"]:
            (self.scripts / name).write_text("exit 0\n")
        self.assertEqual(self.make("check-scripts").returncode, 0)
        for name in ["b.sh", "c.sh"]:
            with self.subTest(script=name):
                script = self.scripts / name
                script.write_text("if then\n")
                result = self.make("check-scripts")
                script.write_text("exit 0\n")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(name, result.stderr)

    def test_invalid_update_metadata_fails_even_with_optimized_python(self):
        info = plistlib.loads(self.plist.read_bytes())
        info["SUFeedURL"] = "https://wrong.example.invalid/appcast.xml"
        self.plist.write_bytes(plistlib.dumps(info))
        for options in [[], ["-O"], ["-OO"]]:
            with self.subTest(options=options):
                result = subprocess.run([sys.executable, *options, "scripts/check-plist.py"],
                                        cwd=self.root, text=True, capture_output=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("valid", result.stdout)

    def test_parallel_targets_consume_the_new_build_and_post_sign_checks_do_not_rebuild(self):
        # Record the app generation each consumer saw without invoking any
        # Apple tools. Keep an old app in place until the build finishes.
        for name, body in {
            "build-app.sh": "sleep 0.1; echo new > app; echo build >> events",
            "verify-bundle.sh": 'echo "verify $(cat app)" >> events; test -s app',
            "build-dmg.sh": 'echo "dmg $(cat app)" >> events; test -s app',
            "build-appcast.sh": 'echo "feed $(cat app)" >> events',
            "xcrun": 'echo "probe $(cat app)" >> events; test -s app',
            "ditto": 'echo "zip $(cat app)" >> events; test -s app',
            "python3": "exit 0",
            "node": "exit 0",
            "swift": "exit 0",
        }.items():
            path = self.scripts / name
            path.write_text("#!/bin/bash\n" + body + "\n")
            path.chmod(0o755)
        app = self.root / "app"
        events = self.root / "events"
        for target in ["package", "ci"]:
            for previous in [None, "stale"]:
                with self.subTest(target=target, previous=previous):
                    events.write_text("")
                    if previous:
                        app.write_text(previous)
                    elif app.exists():
                        app.unlink()
                    result = self.make(target)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    observed = events.read_text().splitlines()
                    self.assertEqual(observed[0], "build")
                    self.assertLess(observed.index("verify new"), observed.index("zip new"))
                    self.assertCountEqual(observed, ["build", "verify new", "zip new"] +
                                         (["dmg new", "probe new"] if target == "ci" else []))
        app.write_text("signed")
        events.write_text("")
        for target in ["verify-bundle", "appcast"]:
            result = self.make(target)
            self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(events.read_text().splitlines(), ["verify signed", "probe signed", "feed signed"])
