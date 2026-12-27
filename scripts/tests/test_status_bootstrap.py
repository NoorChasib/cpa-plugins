"""Run the resource-page bootstraps with only synthetic, in-memory browser APIs."""
import os
from pathlib import Path
import shutil
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[2]

DRIVER = r"""
const assert = require('node:assert/strict');
const vm = require('node:vm');
const plugin = process.argv[1];
const code = require('node:fs').readFileSync(0, 'utf8');

async function check(storage, expectedKey, status) {
    let button, html;
    const note = {appendChild(element) { button = element; }};
    const document = {
        getElementById(id) { return id === 'proxy-session' ? proxy : note; },
        createElement() {
            return {addEventListener(event, handler, options) {
                assert.equal(event, 'click');
                this.click = () => {
                    if (options.once) this.click = () => {};
                    handler();
                };
            }};
        },
        open() {}, write(content) { html = content; }, close() {},
    };
    const proxy = document.createElement('button');
    proxy.textContent = 'Use authenticated proxy';
    proxy.hidden = true;
    const calls = [];
    async function fetch(path, init) {
        calls.push({path, init});
        return {status, ok: status === 200, headers: {get: () => 'text/html'}, text: () => 'private'};
    }
    const location = {pathname: '/proxy/v0/resource/plugins/' + plugin + '/status', search: '?view=one'};
    const localStorage = {getItem: (key) => storage[key] ?? null};
    const window = {fetch, location, localStorage};
    vm.runInNewContext(code, {window, document, location, fetch});
    await new Promise(setImmediate);
    if (!expectedKey) {
        assert.equal(calls.length, 0);
        assert.equal(html, undefined);
        if (!button) {
            assert.equal(proxy.hidden, false);
            button = proxy;
        }
        assert.match(button.textContent, /proxy/i);
        button.click();
        button.click();
        await new Promise(setImmediate);
    }
    assert.equal(calls.length, 1);
    assert.equal(calls[0].path, '/proxy/v0/management/plugins/' + plugin + '/status/html?view=one');
    assert.equal(calls[0].init.credentials, 'same-origin');
    assert.equal(calls[0].init.headers.Authorization, expectedKey ? 'Bearer ' + expectedKey : undefined);
    assert.equal(html, status === 200 ? 'private' : undefined);
}
(async () => {
    const legacy = {managementKey: 'fixture-old'};
    const state = {rememberPassword: true, managementKey: 'fixture-new'};
    const both = (fields) => ({...legacy, 'cli-proxy-auth': JSON.stringify({state: {...state, ...fields}, version: 0})});
    for (const status of [200, 401, 403]) {
        await check({}, null, status);
        await check(legacy, 'fixture-old', status);
        await check(both({}), 'fixture-new', status);
        await check(both({rememberPassword: false, managementKey: undefined}), null, status);
        await check(both({rememberPassword: false}), null, status);
        await check(both({isAuthenticated: false}), null, status);
        await check({...legacy, 'cli-proxy-auth': 'malformed'}, null, status);
        await check({...legacy, isLoggedIn: 'false'}, null, status);
    }
})().catch(error => { console.error(error); process.exitCode = 1; });
"""


class PublicStatusTests(unittest.TestCase):
    def test_only_a_remembered_key_or_an_explicit_proxy_action_loads_status(self):
        if not shutil.which('node'):
            if os.environ.get('CI'):
                self.fail('Node is required to test status page authentication in CI')
            self.skipTest('the embedded scripts require Node')
        for plugin, filename in [('account-health-pushover', 'browser_auth_script.go'),
                                 ('auto-baseline', 'browser_auth_script.go'),
                                 ('reset-priority', 'status_page.go')]:
            with self.subTest(plugin=plugin):
                folder = ROOT / 'plugins' / plugin / 'internal/plugin'
                auth = (folder / 'browser_auth_script.go').read_text().split('const browserAuthScript = `', 1)[1].split('`', 1)[0]
                source = (folder / filename).read_text()
                script = source.split('const resourceBootstrapScript = `', 1)[1].split('`', 1)[0]
                result = subprocess.run(['node', '-e', DRIVER, plugin], input=auth + '\n' + script,
                                        text=True, capture_output=True, timeout=15)
                self.assertEqual(result.returncode, 0, result.stderr)
