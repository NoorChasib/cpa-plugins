import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


class InstallTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        scripts = self.root / "scripts"
        scripts.mkdir()
        shutil.copy(Path(__file__).parents[1] / "install-app.sh", scripts)
        self.apps = self.root / "Test Apps"
        self.destination = self.apps / "Quota Glance.app"
        self.destination.mkdir(parents=True)
        (self.destination / "version").write_text("old")
        build = self.root / "dist" / "Quota Glance.app"
        build.mkdir(parents=True)
        (build / "version").write_text("new")

        # Run only against disposable directories, including on a Mac. No
        # real process lookup, code signing, app launch or installation.
        for name, body in {
            "uname": "echo Darwin",
            "pgrep": "exit 1",
            "ditto": 'cp -R "$1" "$2"',
            "codesign": "exit 0",
            "open": 'echo "$1" > opened',
            "mv": """
                if [[ $1 == */previous.app ]]; then
                    [[ $FAIL != restore ]] || exit 1
                elif [[ $1 != "$INSTALL_DIR/Quota Glance.app" && -n $FAIL ]]; then
                    exit 1
                fi
                exec /bin/mv "$@"
            """,
        }.items():
            command = scripts / name
            command.write_text("#!/bin/bash\n" + body + "\n")
            command.chmod(0o755)

    def install(self, fail=""):
        return subprocess.run(["bash", "scripts/install-app.sh"], cwd=self.root, capture_output=True, text=True,
                              env=dict(os.environ, PATH=f"{self.root}/scripts:/usr/bin:/bin",
                                       INSTALL_DIR=str(self.apps), FAIL=fail))

    def test_replacement_removes_staging_directory(self):
        result = self.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.destination / "version").read_text(), "new")
        self.assertEqual(list(self.apps.iterdir()), [self.destination])
        self.assertEqual((self.root / "opened").read_text().strip(), str(self.destination))

    def test_failed_replacement_restores_the_previous_app(self):
        result = self.install("replace")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.destination / "version").read_text(), "old")
        self.assertEqual(list(self.apps.iterdir()), [self.destination])
        self.assertFalse((self.root / "opened").exists())

    def test_failed_restore_retains_and_reports_the_only_backup(self):
        result = self.install("restore")
        self.assertNotEqual(result.returncode, 0)
        backups = list(self.apps.glob(".quota-glance-install.*/previous.app"))
        self.assertEqual(len(backups), 1)
        self.assertEqual((backups[0] / "version").read_text(), "old")
        self.assertIn(str(backups[0]), result.stderr)
        self.assertFalse((self.root / "opened").exists())
