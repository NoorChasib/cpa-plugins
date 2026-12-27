from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class UpdateFeedTests(unittest.TestCase):
    def probe(self, skip_invalid=False):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            feed = root / "appcast.xml"
            feed.write_bytes(b"<rss><channel></channel></rss>")
            # Model a successful exit without delivery on the second request.
            probe = root / "probe"
            probe.write_text("""#!/usr/bin/env python3
import sys
from urllib.request import build_opener, ProxyHandler
_, bundle, url, mode = sys.argv
if mode == 'invalid' and bundle.endswith('skip'):
    sys.exit(0)
with build_opener(ProxyHandler({})).open(url, timeout=5) as response:
    body = response.read()
expected = b'<rss><channel></channel></rss>' if mode == 'valid' else b'<rss><channel> </channel></rss>'
if body != expected:
    sys.exit(1)
""")
            probe.chmod(0o755)
            script = Path(__file__).parents[1] / "test-update-feed.py"
            return subprocess.run([sys.executable, script, probe, root / ("skip" if skip_invalid else "both"), feed],
                                  capture_output=True, text=True, timeout=15)

    def test_both_distinct_fixtures_are_delivered(self):
        result = self.probe()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_an_unrequested_altered_fixture_cannot_pass(self):
        result = self.probe(skip_invalid=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("invalid.xml", result.stderr)
