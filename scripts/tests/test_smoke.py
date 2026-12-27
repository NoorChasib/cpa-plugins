"""Exercise the smoke harnesses without Docker, downloads or network access."""
import gzip
import importlib.util
import io
import itertools
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
import urllib.error
import urllib.request


SCRIPTS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))


def load(plugin):
    spec = importlib.util.spec_from_file_location(plugin, SCRIPTS / f'{plugin}-smoke.py')
    smoke = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(smoke)
    return smoke


cache = load('quota-cache')
glance = load('quota-glance')
reset = load('reset-priority')


class ManagementPollingTests(unittest.TestCase):
    def setUp(self):
        output = patch('builtins.print')
        output.start()
        self.addCleanup(output.stop)

    def test_optimized_python_cannot_skip_smoke_assertions(self):
        for smoke in (cache, glance, reset):
            with self.subTest(plugin=smoke.__name__):
                # No Docker executable or library is needed, even on regression.
                with tempfile.TemporaryDirectory() as tmp:
                    result = subprocess.run([sys.executable, '-O', smoke.__file__],
                                            env={'PATH': tmp}, text=True, capture_output=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('smoke checks require assertions', result.stderr)

    def test_refusal_stops_readiness_but_startup_503_is_transient(self):
        for plugin in (cache, glance, reset):
            for status in (401, 403):
                for codes in ((status,), (503, status)):
                    with self.subTest(plugin=plugin.__name__, codes=codes), tempfile.TemporaryDirectory() as tmp:
                        errors = [urllib.error.HTTPError('http://stub', code, 'fixture', {}, io.BytesIO(b'{}'))
                                  for code in codes]
                        with patch.object(urllib.request, 'urlopen', side_effect=errors) as opener, \
                             patch.object(subprocess, 'check_output', return_value='127.0.0.1:1'), \
                             patch.object(subprocess, 'run'), patch.object(cache.shutil, 'copy2'), \
                             patch.object(time, 'sleep'), patch.object(time, 'monotonic', side_effect=itertools.count()), \
                             self.assertRaisesRegex(RuntimeError, f'management key .*{status}'):
                            if plugin is cache:
                                cache.checks(Path(tmp), None)
                            elif plugin is glance:
                                glance.checks('fixture', Path(tmp) / 'snapshot.json', 0)
                            else:
                                reset.checks('fixture')
                        self.assertEqual(opener.call_count, len(codes))
                        for call in opener.call_args_list:
                            self.assertTrue(call.args[0].get_header('Authorization'))

    def test_router_status_stops_on_refusal_after_startup(self):
        inventory = io.BytesIO(json.dumps({'plugins': [{
            'id': 'reset-priority', 'registered': True, 'effective_enabled': True, 'metadata': {},
            'config_fields': [{'name': 'route-api-credits', 'type': 'boolean'}],
        }]}).encode())
        inventory.status, inventory.headers = 200, {}
        errors = [urllib.error.HTTPError('http://stub', code, 'fixture', {}, io.BytesIO(b'{}')) for code in (503, 403)]
        with patch.object(urllib.request, 'urlopen', side_effect=[inventory, *errors]) as opener, \
             patch.object(reset, 'run', return_value='127.0.0.1:1'), patch.object(time, 'sleep'), \
             self.assertRaisesRegex(RuntimeError, 'management key .*403'):
            reset.checks('fixture')
        self.assertEqual(opener.call_count, 3)
        self.assertTrue(opener.call_args.args[0].full_url.endswith('/reset-priority/status'))


class CacheEvidenceTests(unittest.TestCase):
    def test_both_consumers_must_actually_switch_modes(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = Path(tmp) / 'config.yaml'
            config.write_text('  use-quota-cache:  true\n  use-quota-cache: true # custom path\n')
            cache.set_cache_mode(config, False)
            self.assertEqual(config.read_text(), '  use-quota-cache:  false\n  use-quota-cache: false # custom path\n')
            config.write_text('  use-quota-cache: true\n')
            with self.assertRaisesRegex(AssertionError, 'two use-quota-cache'):
                cache.set_cache_mode(config, False)
        for plugin in ('account-health-pushover', 'reset-priority'):
            for value in (True, None, 'false'):
                with self.subTest(plugin=plugin, value=value), self.assertRaisesRegex(AssertionError, plugin):
                    cache.checked_cache_mode(
                        lambda path: {'use-quota-cache': value if path == f'plugins/{plugin}/config' else False}, False)

    def test_serialized_evidence_includes_checked_modes_and_meter(self):
        modes = [cache.checked_cache_mode(lambda _: {'use-quota-cache': enabled}, enabled)
                 for enabled in (True, False)]
        for candidate, metered, expected in [('quota-cache', True, 'file, shutdown stop and gap verified'),
                                              ('quota-glance', False, 'not configured')]:
            with self.subTest(candidate=candidate), tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'dist/quota-preview-evidence.json'
                cache.write_evidence(path, {'optional_cache_modes': modes}, candidate, metered)
                self.assertEqual(json.loads(path.read_text()), {
                    'candidate': candidate, 'api_meter': expected,
                    'optional_cache_modes': ['missing-cache-wait', 'standalone'],
                })


class GlanceSmokeTests(unittest.TestCase):
    def test_summary_routes_require_nonempty_equal_etags_and_documents(self):
        raw = b'{"providers":[]}'
        management = (200, gzip.compress(raw), {'eTag': '"one"', 'content-encoding': 'gzip'})
        resource = (200, raw, {'ETAG': '"one"'})
        glance.check_summary_routes(management, resource)
        missing = (200, raw, {})
        for left, right in [(missing, missing), (management, missing), (missing, resource),
                            (management, (200, raw, {'ETag': ''})), (management, (200, raw, {'Etag': '"two"'})),
                            (management, (200, b'{}', {'Etag': '"one"'}))]:
            with self.subTest(left=left, right=right), self.assertRaises(AssertionError):
                glance.check_summary_routes(left, right)

    def test_reload_requires_the_complete_replacement_percentage(self):
        def summary(percent):
            row = {'rowId': 'session', 'aggregate': {'remainingPercent': percent}}
            return {'providers': [{'id': 'claude', 'rows': [row]}]}

        for percent in (94, 93, 0):
            with self.subTest(percent=percent), patch.object(time, 'sleep'), \
                 patch.object(time, 'monotonic', side_effect=[0, 1, 76]), self.assertRaisesRegex(AssertionError, '84%'):
                glance.wait_for_reload(lambda: summary(percent))
        replies = iter((None, summary(94), summary(93), summary(84)))
        with patch.object(time, 'sleep'):
            glance.wait_for_reload(lambda: next(replies))
        self.assertEqual(list(replies), [])


class SmokeRequestTests(unittest.TestCase):
    def test_management_precedence_and_resource_responses_across_ports(self):
        request = glance.request_for('http://127.0.0.1:1234', 'fixture')
        raw = gzip.compress(b'{"ok":true}')
        success = io.BytesIO(raw)
        success.status, success.headers = 200, {'Content-Encoding': 'gzip'}
        refusal = urllib.error.HTTPError('http://stub', 401, 'fixture', {'X-Reason': 'denied'}, io.BytesIO(b'no'))
        with patch.object(urllib.request, 'urlopen', side_effect=[success, refusal]) as opener:
            result = request('/v0/management/plugins', token='other', management=True, timeout=13,
                             method='PATCH', headers={'X-Check': 'yes'}, body=b'{}')
            self.assertEqual(result, (200, raw, success.headers))
            first = opener.call_args.args[0]
            self.assertEqual(first.full_url, 'http://127.0.0.1:1234/v0/management/plugins')
            self.assertEqual(first.get_header('Authorization'), 'Bearer fixture')
            self.assertEqual(first.get_header('X-check'), 'yes')
            self.assertEqual((first.method, first.data, opener.call_args.kwargs['timeout']), ('PATCH', b'{}', 13))
            request = glance.request_for('http://127.0.0.1:4321', 'fixture')
            self.assertEqual(request('/resource', token='other'), (401, b'no', {'X-Reason': 'denied'}))
            second = opener.call_args.args[0]
            self.assertEqual(second.full_url, 'http://127.0.0.1:4321/resource')
            self.assertEqual(second.get_header('Authorization'), 'Bearer other')
        self.assertTrue(success.closed and refusal.closed)
