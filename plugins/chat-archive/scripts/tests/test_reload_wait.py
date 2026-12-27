"""reload_to_new_version: CPA's route gap while it swaps plugin instances is "not yet", auth failures
and a route that never returns still fail."""
import json
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/native"))
import acceptance  # noqa: E402
import harness as H  # noqa: E402


def answers(seq):
    it = iter(seq)

    def request(base, path, key=None, timeout=60, **_):
        item = next(it)
        code, version = item[0], item[1]
        if len(item) > 2:
            body = item[2]
        elif code == 200:
            body = json.dumps({"version": version}).encode()
        else:
            body = b""
        return code, {}, body
    return request


class Clock:
    def __init__(self, step):
        self.now, self.step = 0.0, step

    def __call__(self):
        self.now += self.step
        return self.now


class ReloadWaitTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        d = Path(tmp.name)
        (d / "plugins").mkdir()
        (d / "config.yaml").write_text(json.dumps({"routing": {"retry": {}}}))
        (d / "lib.so").write_bytes(b"")
        self.run_ = types.SimpleNamespace(base="http://127.0.0.1:1", c=types.SimpleNamespace(management_key="k"), dir=d,
                                          mgmt_outputs=[], args=types.SimpleNamespace(reload_library=d / "lib.so"))
        patcher = mock.patch.object(H.time, "sleep", lambda _: None)
        patcher.start()
        self.addCleanup(patcher.stop)

    def wait(self, seq, step=0.001):
        with mock.patch.object(H, "request", answers(seq)), mock.patch.object(H.time, "monotonic", Clock(step)):
            return acceptance.reload_to_new_version(self.run_)

    def test_route_gap_is_not_yet_and_reported(self):
        switch = self.wait([(200, "0.1.7")] * 3 + [(404, None)] * 2 + [(200, "9.9.9")])
        self.assertEqual(switch.gap_polls, 2)
        self.assertIn("longest status gap 2 poll(s)", str(switch))
        self.assertEqual(len(self.run_.mgmt_outputs), 6)

    def test_no_gap(self):
        switch = self.wait([(200, "0.1.7"), (200, "9.9.9")])
        self.assertEqual(switch.gap_polls, 0)
        self.assertIn("no status gap", str(switch))

    def test_auth_failure_is_fatal(self):
        with self.assertRaisesRegex(H.Failure, "status during reload 401"):
            self.wait([(404, None), (401, None)] + [(200, "9.9.9")])

    def test_plain_text_no_route_is_not_yet(self):
        switch = self.wait([(404, None, b"404 page not found"), (200, "9.9.9")])
        self.assertEqual(switch.gap_polls, 1)

    def test_other_errors_are_fatal(self):
        for code, body in ((500, b'{"error":"encoding_failed"}'), (502, b"plugin management handler failed"),
                           (404, b'{"error":"not_found"}'), (503, b"")):
            with self.subTest(code=code, body=body):
                with self.assertRaisesRegex(H.Failure, "status during reload %d" % code):
                    self.wait([(200, "0.1.7"), (code, None, body), (200, "9.9.9")])

    def test_long_route_gap_fails(self):
        with self.assertRaisesRegex(H.Failure, "status route gap during reload longer than 5 s"):
            self.wait([(404, None)] * 1000, step=0.5)

    def test_successful_poll_still_obeys_gap_limit(self):
        with self.assertRaisesRegex(H.Failure, "status route gap during reload longer than 5 s"):
            self.wait([(404, None), (200, "9.9.9")], step=3)

    def test_auth_failure_takes_precedence_over_gap_duration(self):
        with self.assertRaisesRegex(H.Failure, "status during reload 403"):
            self.wait([(404, None), (403, None)], step=3)

    def test_new_version_that_never_serves_times_out(self):
        with self.assertRaisesRegex(H.Failure, "timeout waiting for new version registered"):
            self.wait([(200, "0.1.7")] * 1000, step=0.5)


if __name__ == "__main__":
    unittest.main()
