from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]


class CandidateTests(unittest.TestCase):
    def test_wrong_makefile_version_fails_even_with_optimized_python(self):
        for plugin in ('chat-archive', 'token-usage'):
            source = ROOT / 'plugins' / plugin
            script = source / 'scripts/check-candidate.py'
            bindings = runpy.run_path(str(script))
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                for name in (*bindings['PATTERNS'], *bindings.get('JSON_FILES', ('registry.json',))):
                    target = root / name
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(source / name, target)
                version = bindings['validate'](root)
                makefile = root / 'Makefile'
                makefile.write_text(makefile.read_text().replace(f'VERSION ?= {version}', 'VERSION ?= 999.0.0'))
                for flags in ([], ['-O']):
                    with self.subTest(plugin=plugin, flags=flags):
                        result = subprocess.run([sys.executable, *flags, script, '--root', root],
                                                text=True, capture_output=True)
                        self.assertNotEqual(result.returncode, 0, result.stdout)
                        self.assertIn('candidate version mismatch in Makefile', result.stderr)
