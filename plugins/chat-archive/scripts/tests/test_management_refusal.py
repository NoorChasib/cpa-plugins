"""Exercise native CPA status checks with an in-memory HTTP opener."""
import io
from pathlib import Path
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch
from urllib.error import HTTPError

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "native"))
import harness as H  # noqa: E402


def error(code, body):
    return HTTPError("http://fixture.invalid", code, "fixture", {}, body)


def running():
    response = io.BytesIO(b'{"state":"running"}')
    response.status, response.headers = 200, {}
    return response


class ManagementRefusalTests(unittest.TestCase):
    def test_refusal_is_terminal_even_when_reading_the_body_would_fail(self):
        for status in (401, 403):
            for check in ("ready", "status", "store"):
                with self.subTest(status=status, check=check):
                    cpa = H.CPA(None, None, {"server": {"port": 1}}, SimpleNamespace(management_key="fixture"))
                    cpa.proc = SimpleNamespace(poll=lambda: None)
                    body = io.BytesIO()
                    body.read = Mock(side_effect=ConnectionResetError("interrupted body"))
                    with patch.object(H.OPENER, "open", side_effect=[error(status, body), running()]) as opener, \
                            patch.object(H.time, "sleep") as sleep:
                        with self.assertRaisesRegex(H.Failure, str(status)):
                            if check == "store":
                                H.wait_until(lambda: H.running_status(H.request(cpa.base, H.STATUS, key="fixture")),
                                             5, "store")
                            else:
                                H.wait_until(getattr(cpa, check), 5, check)
                        if check != "store":
                            # The sampler and foreground checks share the refusal.
                            with self.assertRaisesRegex(H.Failure, str(status)):
                                cpa.status()
                    opener.assert_called_once()
                    self.assertEqual(opener.call_args.args[0].get_header("Authorization"), "Bearer fixture")
                    body.read.assert_not_called()
                    self.assertTrue(body.closed)
                    sleep.assert_not_called()

    def test_startup_retries_a_temporary_failure(self):
        replies = [error(503, io.BytesIO()), running()]
        with patch.object(H.OPENER, "open", side_effect=replies) as opener, patch.object(H.time, "sleep") as sleep:
            status = H.wait_until(lambda: H.running_status(H.request("http://fixture.invalid", H.STATUS, key="fixture")),
                                  5, "store")
        self.assertEqual(status, {"state": "running"})
        self.assertEqual(opener.call_count, 2)
        sleep.assert_called_once_with(0.1)

    def test_negative_controls_preserve_the_response_for_canary_checks(self):
        for status in (401, 403):
            with self.subTest(status=status):
                replies = [error(status, io.BytesIO(b"details")) for _ in range(3)]
                with patch.object(H.OPENER, "open", side_effect=replies) as opener:
                    with self.assertRaisesRegex(H.ManagementRefusal, str(status)):
                        H.request("http://fixture.invalid", H.REQUEUE, key="fixture", method="POST")
                    refusal = H.request("http://fixture.invalid", H.STATUS, key="fixture", expect_refusal=True)
                    resource = H.request("http://fixture.invalid", H.PUBLIC)
                self.assertEqual(refusal, (status, {}, b"details"))
                self.assertEqual(resource, refusal)
                self.assertEqual(opener.call_count, 3)
                with self.assertRaisesRegex(H.Failure, str(status)):
                    H.running_status(refusal)
