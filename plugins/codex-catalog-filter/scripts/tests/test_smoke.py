"""Offline checks for the native smoke test's gates."""
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, call, patch
from urllib.error import HTTPError

from scripts import smoke


class SmokeTest(unittest.TestCase):
    def test_work_directory_owner_under_rootless_and_standard_docker(self):
        with patch.object(smoke, 'run', return_value='["name=rootless"]'):
            self.assertEqual(smoke.container_user(), '0:0')
        with patch.object(smoke, 'run', return_value='["name=seccomp"]'), \
                patch.object(os, 'getuid', return_value=123), patch.object(os, 'getgid', return_value=456):
            self.assertEqual(smoke.container_user(), '123:456')

    def test_optimized_interpreter_stops_before_docker(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = Path(tmp) / 'docker'
            marker = Path(tmp) / 'started'
            docker.write_text('#!/bin/sh\n: > "$MARKER"\nexit 1\n')
            docker.chmod(0o700)
            proc = subprocess.run(
                [sys.executable, '-O', smoke.__file__, '--library', __file__, '--version', 'test'],
                env=dict(os.environ, PATH=tmp, MARKER=str(marker)), capture_output=True, text=True)
            self.assertNotEqual(proc.returncode, 0)
            self.assertFalse(marker.exists(), 'Docker was invoked with smoke assertions disabled')
            self.assertIn('assertions', proc.stderr)

    def test_all_text_requires_complete_preview_partition(self):
        builtin = 'gemini-2.5-pro'
        eligible = [builtin, *smoke.SLOTS]
        direct = json.dumps({'models': [{'name': 'models/' + i} for i in eligible + ['grok-tts']]})

        def check(served, listed, skipped, default=builtin):
            doc = {'defaultModelId': default, 'list': [{'modelId': i, 'displayName': 'Model ' + i} for i in served]}
            headers = {'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store'}
            preview = {'entries': [{'id': i} for i in listed], 'skipped': skipped, 'default_model_id': default,
                       'slots_used': 32, 'slot_limit': 32}
            return smoke.open_check(((200, {}, direct), (200, headers, json.dumps(doc)), preview))

        kept, skipped = eligible[:33], eligible[33:]
        self.assertIsNone(check(kept, kept, skipped))
        self.assertIsNotNone(check(kept, kept[:-1], skipped))
        self.assertIsNotNone(check(kept[1:], kept, skipped))
        self.assertIsNotNone(check(kept[1:], kept[1:], skipped, kept[1]))
        self.assertIsNotNone(check(kept, kept, skipped[1:]))
        self.assertIsNotNone(check(kept, kept, skipped + kept[-1:]))
        self.assertIsNotNone(check(kept, kept, skipped, kept[1]))
        self.assertIsNotNone(check(kept + ['grok-tts'], kept + ['grok-tts'], skipped))
        self.assertIsNotNone(check(kept[::-1], kept[::-1], skipped, kept[-1]))

    def test_token_requirements_use_the_matched_catalog(self):
        default = 'gemini-2.5-pro'
        fixture = 'gemini-3.5-flash-lite'
        direct = {default: {'inputTokenLimit': 4096, 'outputTokenLimit': 512}, fixture: {}}
        kinds = {'builtin': [default], 'none': [fixture]}
        state = {default: {'tokens': 'builtin'}, fixture: {'tokens': 'none'}}
        self.assertEqual(smoke.check_token_cases(direct, default, kinds, state), (4096, 512))
        # A later catalog adds limits. Only a new wire/state pair could satisfy it.
        refreshed = {**direct, fixture: {'inputTokenLimit': 8192, 'outputTokenLimit': 1024}}
        with self.assertRaisesRegex(AssertionError, 'token cases'):
            smoke.check_token_cases(refreshed, default, kinds, state)
        with self.assertRaises(AssertionError):
            smoke.check_token_cases(refreshed, default, dict(kinds, passed=[fixture]), state)

    def test_clamped_token_fixture_is_required_when_present(self):
        fixture = 'gemini-omni-1.2-flash'
        advertised = {'inputTokenLimit': 131072, 'outputTokenLimit': 260640}
        # At 131072 the half-context and fixed caps coincide. Exercise each
        # independently too, so changing either cap breaks this check.
        for context, expected in [(100000, 50000), (131072, 65536), (500000, 65536)]:
            entry = dict(advertised, inputTokenLimit=context)
            self.assertEqual(smoke.token_fields(fixture, entry),
                             ({'maxTokens': context, 'maxOutputTokens': expected}, 'clamped'))
        direct = {fixture: advertised, 'mp-slot-01': {}}
        kinds = {'none': ['mp-slot-01']}
        state = {fixture: {'tokens': 'clamped'}}
        with self.assertRaisesRegex(AssertionError, 'token cases'):
            smoke.check_token_cases(direct, 'mp-slot-01', kinds, state)
        smoke.check_token_cases(direct, 'mp-slot-01', dict(kinds, clamped=[fixture]), state)

    def test_polling_preserves_result_deadlines_and_terminal_errors(self):
        fetch = Mock(side_effect=[ConnectionError(), 1, 2])
        with patch.object(smoke.time, 'sleep') as sleep:
            self.assertEqual(smoke.wait_until(fetch, lambda result: result == 2, 'startup'), 2)
            self.assertEqual(sleep.call_args_list, [call(0.25), call(0.25)])
        with patch.object(smoke.time, 'monotonic', side_effect=[0, 31]):
            with self.assertRaisesRegex(AssertionError, 'catalog'):
                smoke.wait_until(lambda: False, bool, 'catalog', timeout=30)
        with patch.object(smoke.time, 'monotonic', side_effect=[0, 46]):
            with self.assertRaisesRegex(AssertionError, 'state: stale'):
                smoke.settle(lambda: 'stale', lambda result: result, 'state')

    def test_rejected_management_key_is_terminal_even_while_restarting(self):
        request = smoke.request_for('http://fixture.invalid')
        path = '/v0/management' + smoke.STATE
        for status in (401, 403):
            for restarting in (False, True):
                with self.subTest(status=status, restarting=restarting):
                    body = io.BytesIO()
                    body.read = Mock(side_effect=ConnectionResetError('interrupted body'))
                    refusal = HTTPError('http://fixture.invalid', status, 'refused', {}, body)
                    success = io.BytesIO(b'{}')
                    success.status, success.headers = 200, {}
                    with patch.object(smoke.urllib.request, 'urlopen', side_effect=[refusal, success]) as opener, \
                            patch.object(smoke.time, 'sleep') as sleep:
                        with self.assertRaisesRegex(AssertionError, f'HTTP {status}'):
                            smoke.wait_until(lambda: request(path, 'fixture', restarting=restarting),
                                             lambda reply: reply[0] == 200, 'state', timeout=5)
                    opener.assert_called_once()
                    self.assertEqual(opener.call_args.args[0].get_header('Authorization'), 'Bearer fixture')
                    body.read.assert_not_called()
                    self.assertTrue(body.closed)
                    sleep.assert_not_called()

    def test_restart_can_retry_503_and_resource_refusals_still_have_bodies(self):
        request = smoke.request_for('http://fixture.invalid')
        path = '/v0/management' + smoke.STATE

        def error(code):
            return HTTPError('http://fixture.invalid', code, 'fixture', {}, io.BytesIO(b'details'))

        success = io.BytesIO(b'{}')
        success.status, success.headers = 200, {}
        replies = [error(503), error(503), success, error(401), error(403)]
        with patch.object(smoke.urllib.request, 'urlopen', side_effect=replies) as opener, \
                patch.object(smoke.time, 'sleep') as sleep:
            with self.assertRaisesRegex(AssertionError, '503'):
                request(path, 'fixture')
            reply = smoke.wait_until(lambda: request(path, 'fixture', restarting=True),
                                     lambda result: result[0] == 200, 'state')
            self.assertEqual(reply, (200, {}, b'{}'))
            self.assertEqual(request(smoke.CATALOG, None), (401, {}, b'details'))
            self.assertEqual(request(smoke.AGY, 'fixture'), (403, {}, b'details'))
        sleep.assert_called_once_with(0.25)
        self.assertEqual(opener.call_count, 5)
