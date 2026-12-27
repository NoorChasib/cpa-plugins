#!/usr/bin/env python3
"""Require the current install catalogs to be self-contained in this repository."""
from pathlib import Path
import re
import subprocess

from plugin_release import load_catalog, require

ROOT = Path(__file__).resolve().parents[1]
REPOSITORY = 'https://github.com/NoorChasib/cpa-plugins'
# load_catalog rejects divergent aliases, unknown IDs and duplicates but also
# supports a new plugin without a first release. Once published, add its ID here.
PUBLISHED = {'account-health-pushover', 'auto-baseline', 'chat-archive', 'codex-catalog-filter',
             'quota-cache', 'quota-glance', 'reset-priority', 'token-usage'}
catalog = load_catalog(ROOT)
ids = [p['id'] for p in catalog['plugins']]
missing = PUBLISHED - set(ids)
require(not missing, 'a published plugin was dropped: ' + str(sorted(missing)))
for plugin in catalog['plugins']:
    require(plugin['repository'] == REPOSITORY, plugin['id'] + ': legacy repository')
    require(plugin['homepage'] == REPOSITORY + '/tree/main/plugins/' + plugin['id'], plugin['id'] + ': homepage')
    require(plugin['install']['type'] == 'direct', plugin['id'] + ': unpinned release discovery')
    require(plugin['install']['artifacts'], plugin['id'] + ': missing artifacts')
    for artifact in plugin['install']['artifacts']:
        require(artifact['url'].startswith(REPOSITORY + '/releases/download/'), plugin['id'] + ': external download')
        require(re.fullmatch(r'[a-f0-9]{64}', artifact['sha256']), plugin['id'] + ': invalid SHA-256')
        require(artifact['size'] > 0, plugin['id'] + ': invalid artifact size')
        name = '_'.join((plugin['id'], plugin['version'], artifact['goos'], artifact['goarch'])) + '.zip'
        require(artifact['url'].endswith('/' + name), plugin['id'] + ': unexpected artifact name')
print('PASS: both catalogs list ' + str(len(ids)) + ' plugins with pinned downloads exclusively from NoorChasib/cpa-plugins')

# Guard source identity in modules, imports, documentation, and packaging too.
# Construct the retired naming pattern so the check does not introduce a
# forbidden reference into the very source tree it audits.
pattern = re.compile(rb"cpa-" + rb"plugin-(?:account-health-pushover|auto-baseline|reset-priority|token-usage)")
for name in subprocess.check_output(['git', 'ls-files', '-z'], cwd=ROOT).split(b'\0'):
    if not name:
        continue
    path = ROOT / name.decode()
    if path.is_file():
        require(not pattern.search(path.read_bytes()), str(path.relative_to(ROOT)) + ': repository reference outside the unified naming')
for plugin_id in ids:
    module = (ROOT / 'plugins' / plugin_id / 'go.mod').read_text().splitlines()[0]
    require(module == 'module github.com/NoorChasib/cpa-plugins/plugins/' + plugin_id, plugin_id + ': module identity')
print('PASS: current tracked files and all Go modules use unified repository identity')
