import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]


class FormatGateTests(unittest.TestCase):
    def test_fmt_check_requires_success_and_no_listed_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            gofmt = Path(tmp) / 'gofmt'
            gofmt.write_text("""#!/bin/sh
case "$FORMAT_CASE" in
    clean) exit 0 ;;
    listed) echo unformatted.go ;;
    error) echo "parse error" >&2; exit 2 ;;
esac
""")
            gofmt.chmod(0o755)
            modules = sorted((ROOT / 'plugins').glob('*/go.mod'))
            self.assertTrue(modules)
            for module in modules:
                for case in ('clean', 'listed', 'error'):
                    with self.subTest(plugin=module.parent.name, case=case):
                        env = dict(os.environ, PATH=tmp + os.pathsep + os.environ['PATH'], FORMAT_CASE=case)
                        result = subprocess.run(
                            ['make', 'fmt-check', 'GOFMT=gofmt', 'GOOS=linux', 'GOARCH=amd64'],
                            cwd=module.parent, env=env, capture_output=True, text=True)
                        self.assertEqual(result.returncode == 0, case == 'clean', result.stdout + result.stderr)
                        if case == 'error':
                            self.assertIn('parse error', result.stderr)
