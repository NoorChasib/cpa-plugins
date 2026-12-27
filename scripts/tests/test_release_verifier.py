"""Run the release driver with an isolated PATH and synthetic native smoke output."""
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest


VERIFIER = Path(__file__).resolve().parents[1] / 'verify-plugin-release.sh'
STUB = """#!/bin/sh
tool=${0##*/}
if [ "$tool $1" = "python3 -" ]; then exec "$PYTHON" "$@"; fi
printf '%s %s\\n' "$tool" "$*" >> "$RUNNER_TEMP/trace"
case "$tool $*" in
    "go env GOVERSION") echo go1.27.1; exit "$GO_EXIT" ;;
    "make smoke") printf '%s\\n' "$SMOKE_OUTPUT" ;;
esac
"""


class VerifierTests(unittest.TestCase):
    def verify(self, plugin, output, go_exit=0):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'scripts').mkdir()
            (root / 'plugins' / plugin / 'dist').mkdir(parents=True)
            driver = root / 'scripts' / VERIFIER.name
            shutil.copyfile(VERIFIER, driver)
            # Only the log parser and shell plumbing run for real.
            for tool in ('dirname', 'tee'):
                (root / tool).symlink_to(shutil.which(tool))
            for tool in ('go', 'make', 'docker', 'bash', 'cp', 'cmp', 'sha256sum', 'python3'):
                (root / tool).write_text(STUB)
                (root / tool).chmod(0o755)
            env = dict(PATH=tmp, RUNNER_TEMP=tmp, PYTHON=sys.executable, SMOKE_OUTPUT=output, GO_EXIT=str(go_exit))
            result = subprocess.run([shutil.which('bash'), driver, plugin], env=env, text=True, capture_output=True)
            return result, (root / 'trace').read_text().replace(tmp, '$RUNNER_TEMP').splitlines()

    def test_package_the_selected_plugins_exact_tested_bytes(self):
        for plugin in ('token-usage', 'chat-archive'):
            with self.subTest(plugin=plugin):
                work = f'/tmp/{plugin}-smoke.Abc123'
                result, commands = self.verify(plugin, f'Pinned CPA source/build/runtime artifacts: {work}')
                self.assertEqual(result.returncode, 0, result.stderr)
                paths = f'{work}/{plugin}-production.so dist/{plugin}.so'
                expected = ['go env GOVERSION', f'bash scripts/browser/install-node.sh $RUNNER_TEMP/{plugin}-node',
                            'make browser-tools ci browser', 'make smoke', 'cp ' + paths]
                if plugin == 'chat-archive':
                    expected.extend(['python3 scripts/release.py validate-library --library dist/chat-archive.so',
                                     'make fuse-smoke'])
                workflow = VERIFIER.parents[1] / '.github/workflows' / f'{plugin}-ci.yml'
                pull, = re.findall(r'docker pull --platform linux/amd64 python@sha256:[a-f0-9]{64}', workflow.read_text())
                expected.extend([pull, f'make store-smoke CPA_SMOKE_WORK={work}', 'make package-tested checksums verify-release',
                                 'cmp ' + paths, 'sha256sum -c checksums.txt',
                                 f'python3 scripts/verify-cpa-package.py --cpa-source {work}/source'])
                if plugin == 'chat-archive':
                    expected.append('python3 scripts/native/release_evidence.py --library dist/chat-archive.so '
                                    '--output ../../dist/chat-archive-evidence.json')
                self.assertEqual(commands, expected)

    def test_reject_wrong_or_ambiguous_smoke_paths_before_copy(self):
        for plugin, other in (('token-usage', 'chat-archive'), ('chat-archive', 'token-usage')):
            line = f'Pinned CPA source/build/runtime artifacts: /tmp/{plugin}-smoke.Abc123'
            wrong = line.replace(plugin, other)
            for output in ('', wrong, line + '/extra', line + '\n' + line, line + '\n' + wrong):
                with self.subTest(plugin=plugin, output=output):
                    result, commands = self.verify(plugin, output)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn('exactly one native smoke work directory', result.stderr)
                    self.assertEqual(commands[-1], 'make smoke')

    def test_go_version_command_must_also_succeed(self):
        result, commands = self.verify('chat-archive', '', go_exit=2)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(commands, ['go env GOVERSION'])
