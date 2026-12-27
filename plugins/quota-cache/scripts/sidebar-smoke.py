#!/usr/bin/env python3
"""Real-browser acceptance of the native sidebar using synthetic account data."""
import argparse
import base64
import calendar
import copy
from datetime import datetime, timedelta, timezone
from decimal import Decimal
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--library', default=str(ROOT / 'dist/quota-cache.so'))
parser.add_argument('--artifacts', type=Path, default=ROOT / 'dist/sidebar-evidence')
parser.add_argument('--serve-only', action='store_true')
parser.add_argument('--mode', default='populated', help='the status --serve-only answers with: populated, credits or editor')
args = parser.parse_args()
args.artifacts.mkdir(parents=True, exist_ok=True)
# Exercise native registration/reconfiguration, cooldown/restart, and buffer
# checks first, then reuse those exact bindings for the browser's public shell.
sys.argv = [str(ROOT / 'scripts/native-probe.py'), args.library]
native = runpy.run_path(sys.argv[0])
native['mode']['status'] = 200
tmp = tempfile.TemporaryDirectory(prefix='quota-sidebar-')
api = native['start'](Path(tmp.name) / 'cache/snapshot.json')
base = native['await_result'](api, '')
shell = native['call'](api, 'management.handle', {'Method':'GET','Path':'/v0/resource/plugins/quota-cache/status'})
html = base64.b64decode(shell['Body'])
now = datetime.now(timezone.utc)
iso = lambda d: d.isoformat().replace('+00:00','Z')
state = {'mode':'populated', 'reads':0, 'keyless':0, 'requests':[], 'warmups':0, 'posts':[], 'answers':[], 'escaped':False}
fixture = copy.deepcopy(base)
fixture['provider_cooldown'] = {'claude':iso(now+timedelta(minutes=12))}
fixture['entries'] = {}
fixture['history'] = []
for index,(provider,status) in enumerate((('claude',429),('codex',200),('xai',503))):
    identifier = 'synthetic-' + provider
    entry = {'provider':provider,'auth_index':identifier,'used_percent':42+index*20,
             'observed_at':iso(now-timedelta(minutes=4)), 'reset_at':iso(now+timedelta(days=3)),
             'last_attempt':iso(now-timedelta(minutes=1)), 'next_attempt':iso(now+timedelta(minutes=12)),
             'failures':int(status!=200),'last_error':'' if status==200 else 'provider rate limited' if status==429 else 'quota fetch failed'}
    entry['quota'] = {'schema':1, 'observed_at':entry['observed_at'], 'windows':{'five_hour':{'used_percent':0,'resets_at':entry['reset_at']}}, 'limits':{'regular':{'allowed':False}}, 'balances':{'credits':{'unit':'credits','remaining':'0.00000000000000000001','unlimited':False}}}
    fixture['entries'][provider+':'+identifier] = entry
    fixture['history'].append({'provider':provider,'auth_index':identifier,'started_at':entry['last_attempt'],
                               'finished_at':entry['last_attempt'],'duration_ms':125,'request_sent':True,'http_status':status,
                               'outcome':'success' if status==200 else 'rate_limited' if status==429 else 'failed','error':entry['last_error']})
fixture['totals'] = {'attempts':3,'requests':3,'successes':1,'failures':2,'rate_limits':1}
# A round of polls Quota Glance asked for after a banked reset, two left.
fixture['refresh'] = {'requested_at':iso(now-timedelta(seconds=30)),'remaining':2}
# Claude API credit entries and the meter file, served only in the 'credits'
# mode: one metered organization, as listed on the page, never polled. The
# organization ids are placeholders.
midnight = now.replace(hour=0, minute=0, second=0, microsecond=0)
this_hour = now.replace(minute=0, second=0, microsecond=0)
fake_org = '00000000-0000-4000-8000-00000000000a'
credits = {
    'anthropic-api:org-1ad35d608dd7': {'provider':'anthropic-api','auth_index':'org-1ad35d608dd7','used_percent':0,
        'reset_at':'0001-01-01T00:00:00Z','observed_at':'0001-01-01T00:00:00Z','last_attempt':'0001-01-01T00:00:00Z',
        'next_attempt':'0001-01-01T00:00:00Z','failures':0,
        'api_credit':{'label':'sierra','position':0,'organization_id':fake_org}},
}
usage = [{'model':'claude-sonnet-5-5','requests':3,'failed':1,'input':1200,'output':800,'cache_read':50,'cache_write':10},
         {'model':'claude-haiku-5-5','prompt':'over_100k','requests':1,'input':150000}]
meter = {'schema':1,'since':iso(now-timedelta(days=3)),'started_at':iso(now-timedelta(hours=2)),'flushed_at':iso(now-timedelta(minutes=2)),
    'restarts':1,'received':120,'counted':100,'foreign':3,'rejected':1,'last_rejected_at':iso(now-timedelta(hours=1)),'unattributed':2,
    'last_unattributed_at':iso(now-timedelta(minutes=30)),
    'gaps':[{'from':iso(now-timedelta(hours=3)),'to':iso(now-timedelta(hours=2)),'reason':'shutdown'}],
    'organizations':{fake_org:{'since':iso(now-timedelta(days=3)),'last_seen_at':iso(now-timedelta(minutes=5)),'last_success_at':iso(now-timedelta(minutes=5)),
        'refusals':1,'last_refusal_at':iso(now-timedelta(hours=1)),
        'days':[{'start':iso(midnight-timedelta(days=1)),'usage':[{'model':'claude-sonnet-5-5','requests':9,'input':9000,'output':900}]},{'start':iso(midnight),'usage':usage}],
        'hours':[{'start':iso(this_hour),'usage':usage}]}},
    'unlinked':[{'organization_id':'00000000-0000-4000-8000-00000000000e','first_seen_at':iso(now-timedelta(days=1)),'last_seen_at':iso(now-timedelta(hours=2)),'requests':37}],
    'auths':{'0123456789abcdef':{'organization_id':fake_org,'seen_at':iso(now-timedelta(minutes=5))}}}
fixture['activity'] = {'last_scan':iso(now),'accounts':3}

# The editor's status (mode 'editor'): credit_state and editor as Quota Cache
# 0.2.0 publishes them, with placeholder organizations, addresses and auth
# indexes. One label and one sentence carry an apostrophe and an ampersand,
# which CPA escapes on a host below schema 6 (strings_escaped).
epoch = lambda d: int(d.timestamp())
def refill_in(year, month, day):
    year += (month - 1) // 12; month = (month - 1) % 12 + 1
    return datetime(year, month, min(day, calendar.monthrange(year, month)[1]), tzinfo=timezone.utc)
def cycle_of(day):
    this = refill_in(now.year, now.month, day)
    return (this, refill_in(now.year, now.month + 1, day)) if this <= now else (refill_in(now.year, now.month - 1, day), this)
org_id = lambda n: '00000000-0000-4000-8000-%012x' % n
org_account = lambda organization: 'org-' + hashlib.sha256(organization.encode()).hexdigest()[:12]
ESCAPED_LABEL = "o'neil & co"
ESCAPED_ISSUE = "Quota Cache's meter was full & dropped records, so this is a lower bound."
def account(order, label, organization, state_, monthly='', renews='', reading=None, issue='', issues=(),
            used='$40.00', left='$160.00', credit='$200.00', estimate=True, remaining=80, revision=''):
    # The values are the ones entered on the page; the config fields stay
    # empty, as Quota Cache publishes them.
    start, end = cycle_of(int(renews[8:10])) if renews else (None, None)
    return {'id': org_account(organization), 'label': label, 'order': order, 'organizationId': organization,
        'state': state_, 'counted': estimate, 'hasEstimate': estimate, 'basis': 'reading' if reading else 'credit', 'lowerBound': False,
        'monthlyCredit': 0, 'monthlyCreditText': credit if monthly else '', 'monthlyCreditSource': 'dashboard' if monthly else 'none',
        'spent': 0, 'spentText': used, 'spentSinceEpoch': epoch(start) if start else None, 'used': 0, 'usedText': used, 'left': 0, 'leftText': left,
        'estimateLeftText': '', 'overage': 0, 'overageText': '$0.00', 'remainingFraction': remaining / 100, 'remainingPercent': remaining, 'level': 'ok',
        'cycleStartEpoch': epoch(start) if start else None, 'renewsAtEpoch': epoch(end) if end else None, 'renewsInSeconds': epoch(end) - epoch(now) if end else None,
        'renewsSource': 'dashboard' if renews else 'none', 'reading': None, 'cacheWriteExtra': 0, 'cacheWriteExtraText': '', 'unpriced': [],
        'refusals': {'total': 0, 'lastAtEpoch': None, 'claudeCodeTotal': 0, 'claudeCodeLastAtEpoch': None},
        'meterSinceEpoch': epoch(now - timedelta(days=3)), 'lastSeenEpoch': epoch(now - timedelta(minutes=5)), 'dataIssues': list(issues), 'issue': issue,
        'settings': {'editable': True, 'notEditableReason': '', 'revision': revision, 'monthlyUsd': monthly, 'configMonthlyUsd': '',
            'configMonthlyUsdInvalid': False, 'renews': renews, 'configRenews': '', 'configRenewsInvalid': False, 'reading': reading,
            'readingUnusedReason': '', 'updatedAtEpoch': epoch(now - timedelta(days=1)) if revision else None}}
def editor_state():
    reading_at = epoch(now - timedelta(hours=20))
    accounts = [
        account(0, 'alpha', org_id(1), 'ok', monthly='200', renews='2026-09-29', revision='11'),
        account(1, ESCAPED_LABEL, org_id(2), 'ok', monthly='260.50', renews='2026-09-20', revision='12',
                reading={'remainingUsd': '180.00', 'atEpoch': reading_at, 'enteredAtEpoch': reading_at}, issue=ESCAPED_ISSUE, issues=['meterFull'],
                used='$88.50', left='$172.00', credit='$260.50', remaining=66),
        account(2, 'charlie', org_id(3), 'needsSettings', monthly='100', revision='10', issue='Set the refill date, or enter a Console reading.', issues=['needsRefillDate'], estimate=False),
    ]
    alpha_end, oneil_end = accounts[0]['renewsAtEpoch'], accounts[1]['renewsAtEpoch']
    renewal = {'date': '2026-09-10', 'revision': '3', 'updatedAtEpoch': epoch(now - timedelta(days=2))}
    orphan_renewal = {'id': '9c1e00000000a1a1', 'date': '2026-08-01', 'revision': '2', 'updatedAtEpoch': epoch(now - timedelta(days=9))}
    organizations = [{'id': org_account(org_id(n)), 'label': label, 'organization_id': org_id(n)} for n, label in ((1, 'alpha'), (2, ESCAPED_LABEL), (3, 'charlie'))]
    return {
        'credit_state': {'schema': 1, 'quota_cache_version': '0.2.0', 'computed_at': iso(now), 'valid_until': None,
            'inputs': {'snapshot_written_at': iso(now), 'meter_flushed_at': iso(now - timedelta(minutes=2)), 'meter_error': '', 'settings_revision': '12'},
            'settings': {'state': 'ok', 'editable': True, 'revision': '12'},
            'api_credits': {'title': 'Monthly API Credit', 'currency': 'USD', 'pricing': {'asOf': '2026-10-09', 'source': 'https://docs.anthropic.com/pricing', 'cacheWrites': '5m'},
                'meter': None, 'editing': {'available': True, 'reason': ''},
                'pool': {'hasEstimate': True, 'lowerBound': False, 'monthlyCredit': 0, 'monthlyCreditText': '$460.50', 'used': 0, 'usedText': '$128.50', 'left': 0,
                    'leftText': '$332.00', 'overage': 0, 'overageText': '$0.00', 'remainingFraction': .72, 'remainingPercent': 72, 'level': 'ok',
                    'nextRefill': {'accountIds': [accounts[1]['id']], 'refillAtEpoch': oneil_end, 'refillInSeconds': 0, 'gain': 0, 'gainText': '$88.50', 'gainFraction': .2, 'gainPercent': 20},
                    'fullAtEpoch': max(alpha_end, oneil_end), 'fullInSeconds': 0, 'accountCount': 3, 'countedCount': 2, 'missingCount': 1},
                'accounts': accounts, 'unlinked': [],
                'orphans': [{'id': 'org-7c1e09a4d2b3', 'monthlyUsd': '50', 'renews': '', 'hasReading': False, 'revision': '3', 'updatedAtEpoch': epoch(now - timedelta(days=5))}]},
            'renewals': {'5f2b8c41d09e7a36': renewal, orphan_renewal['id']: {k: orphan_renewal[k] for k in ('date', 'revision', 'updatedAtEpoch')}},
            'organizations': {'state': 'ok', 'revision': '4', 'config_items_ignored': 3}},
        'editor': {'available': True, 'reason': '', 'revision': '12', 'max_api_credit_items': 16, 'max_renewal_items': 32, 'max_batch_bytes': 4096,
            'credentials': [
                {'auth_index': '5f2b8c41d09e7a36', 'name': 'foxtrot@example.com', 'disabled': False, 'billing_period': 'monthly', 'renewal_editable': True, 'renewal': renewal,
                 'renewal_at_epoch': epoch(cycle_of(10)[1]), 'renewal_source': 'dashboard', 'renewal_estimate_at_epoch': epoch(cycle_of(12)[1])},
                {'auth_index': '0a1b2c3d4e5f6071', 'name': 'golf@example.com', 'disabled': False, 'billing_period': 'monthly', 'renewal_editable': True, 'renewal': None,
                 'renewal_at_epoch': epoch(now + timedelta(days=23)), 'renewal_source': 'estimated', 'renewal_estimate_at_epoch': epoch(now + timedelta(days=23))},
                {'auth_index': 'feedface00000001', 'name': 'india@example.com', 'disabled': True, 'billing_period': '', 'renewal_editable': True, 'renewal': None,
                 'renewal_at_epoch': None, 'renewal_source': '', 'renewal_estimate_at_epoch': None}],
            'renewal_orphans': [orphan_renewal], 'api_credit_orphans': [], 'held_api_credits': [],
            'organizations': {'available': True, 'reason': '', 'revision': '4', 'max_items': 16, 'max_ops': 16, 'items': organizations}},
        **openai_state(),
        **google_state(),
    }
# The OpenAI API credit's part of the editor's status, as Quota Cache 0.6.0
# publishes it: one OpenAI organization listed and counted, and one its meter
# saw in traffic that none lists, which the OpenAI organizations card offers
# to add. The organizations are placeholders, named as OpenAI's responses
# name them, and their accounts are oai- and 12 hex digits of the SHA-256 of
# the name, case kept.
OPENAI_LISTED, OPENAI_SEEN = 'user-AbCdEfGhIjKlMnOpQrStUvWx', 'acme-x1wegt'
oai_account = lambda organization: 'oai-' + hashlib.sha256(organization.encode()).hexdigest()[:12]
def openai_account(order, label, organization, state_, **values):
    return dict(account(order, label, organization, state_, **values), id=oai_account(organization))
def openai_state():
    listed = openai_account(0, 'Pro', OPENAI_LISTED, 'ok', monthly='200', renews='2026-09-28', revision='4')
    seen_at = now - timedelta(minutes=20)
    return {
        'openai_credits': {'schema': 1, 'quota_cache_version': '0.6.0', 'computed_at': iso(now), 'valid_until': None,
            'inputs': {'snapshot_written_at': iso(now), 'meter_flushed_at': iso(now - timedelta(minutes=2)), 'meter_error': '', 'settings_revision': '4'},
            'settings': {'state': 'ok', 'editable': True, 'revision': '4'},
            'api_credits': {'provider': 'openai-api', 'title': 'Monthly OpenAI API Credit', 'currency': 'USD',
                'pricing': {'asOf': '2026-11-18', 'source': 'https://developers.openai.com/api/docs/pricing', 'cacheWrites': '30m'},
                'meter': None, 'editing': {'available': True, 'reason': ''},
                'pool': {'hasEstimate': True, 'lowerBound': False, 'monthlyCredit': 0, 'monthlyCreditText': '$200.00', 'used': 0, 'usedText': '$40.00', 'left': 0,
                    'leftText': '$160.00', 'overage': 0, 'overageText': '$0.00', 'remainingFraction': .8, 'remainingPercent': 80, 'level': 'ok',
                    'nextRefill': {'accountIds': [listed['id']], 'refillAtEpoch': listed['renewsAtEpoch'], 'refillInSeconds': 0, 'gain': 0, 'gainText': '$40.00', 'gainFraction': .2, 'gainPercent': 20},
                    'fullAtEpoch': listed['renewsAtEpoch'], 'fullInSeconds': 0, 'accountCount': 1, 'countedCount': 1, 'missingCount': 0},
                'accounts': [listed],
                'unlinked': [{'organizationId': OPENAI_SEEN, 'firstSeenEpoch': epoch(now - timedelta(days=1)), 'lastSeenEpoch': epoch(seen_at), 'requests': 7, 'reason': 'notConfigured'}],
                'orphans': []},
            'renewals': {}, 'organizations': {'state': 'ok', 'revision': '3', 'config_items_ignored': 0}},
        'openai_editor': {'available': True, 'reason': '', 'revision': '4', 'max_api_credit_items': 16, 'max_renewal_items': 0, 'max_batch_bytes': 4096,
            'credentials': [], 'renewal_orphans': [], 'api_credit_orphans': [], 'held_api_credits': [],
            'organizations': {'available': True, 'reason': '', 'revision': '3', 'max_items': 16, 'max_ops': 16,
                'items': [{'id': listed['id'], 'label': 'Pro', 'organization_id': OPENAI_LISTED}]}},
        'openai_meter': {'schema': 1, 'since': iso(now - timedelta(days=3)), 'started_at': iso(now - timedelta(hours=2)), 'flushed_at': iso(now - timedelta(minutes=2)),
            'restarts': 1, 'received': 140, 'counted': 30, 'rejected': 0,
            'gaps': [{'from': iso(now - timedelta(hours=3)), 'to': iso(now - timedelta(hours=2)), 'reason': 'shutdown'}],
            'organizations': {OPENAI_LISTED: {'since': iso(now - timedelta(days=3)), 'last_seen_at': iso(now - timedelta(minutes=5)), 'last_success_at': iso(now - timedelta(minutes=5)),
                'days': [{'start': iso(midnight), 'usage': [{'model': 'gpt-6-sol', 'tier': 'flex', 'requests': 30, 'input': 9000, 'output': 900}]}],
                'hours': [{'start': iso(this_hour), 'usage': [{'model': 'gpt-6-sol', 'tier': 'flex', 'requests': 30, 'input': 9000, 'output': 900}]}]}},
            'unlinked': [{'organization_id': OPENAI_SEEN, 'first_seen_at': iso(now - timedelta(days=1)), 'last_seen_at': iso(seen_at), 'requests': 7}],
            'auths': {'fedcba9876543210': {'organization_id': OPENAI_LISTED, 'seen_at': iso(now - timedelta(minutes=5))}}, 'auth_ids': {}},
    }
# The Google Cloud credit's part of the editor's status, as Quota Cache 0.10.0
# publishes it: two Cloud Billing accounts listed, Ultra 20x counted with one
# key and Pro waiting for an AI Studio reading with none, and one key its
# meter saw in traffic that neither lists, which the Google billing accounts
# card offers to assign. The billing account IDs and keys are placeholders;
# a key is CPA's auth index, and an account is gcb- and 12 hex digits of the
# SHA-256 of the billing account ID.
GOOGLE_ULTRA, GOOGLE_PRO = '010101-F0FFF0-10XX01', '0A1B2C-3D4E5F-6A7B8C'
GOOGLE_KEY, GOOGLE_SEEN = '3a2459eb8a461103', 'c0ffee00000000ff'
short_key = lambda key: key[:4] + '…' + key[-4:]
gcb_account = lambda billing: 'gcb-' + hashlib.sha256(billing.strip().upper().encode()).hexdigest()[:12]
def google_account(order, label, billing, state_, **values):
    return dict(account(order, label, billing, state_, **values), id=gcb_account(billing))
def google_state():
    reading_at = epoch(now - timedelta(days=6))
    ultra = google_account(0, 'Ultra 20x', GOOGLE_ULTRA, 'ok', monthly='100', renews='2026-08-20', revision='6', used='$18.20', left='$714.55', credit='$100.00', remaining=98,
                           reading={'remainingUsd': '640.25', 'atEpoch': reading_at, 'enteredAtEpoch': reading_at})
    ultra.update(available=732.75, availableText='$732.75')
    pro = google_account(1, 'Pro', GOOGLE_PRO, 'needsSettings', monthly='10', renews='2026-08-28', revision='3', estimate=False, issues=['needsReading'], credit='$10.00', used='',
                         issue="Enter an AI Studio reading of the credit left. Google's credit carries over from month to month, so it cannot be worked out from the monthly credit alone.")
    seen_at = now - timedelta(minutes=12)
    return {
        'google_credits': {'schema': 1, 'quota_cache_version': '0.10.0', 'computed_at': iso(now), 'valid_until': None,
            'inputs': {'snapshot_written_at': iso(now), 'meter_flushed_at': iso(now - timedelta(minutes=2)), 'meter_error': '', 'settings_revision': '6'},
            'settings': {'state': 'ok', 'editable': True, 'revision': '6'},
            'api_credits': {'provider': 'google-cloud', 'title': 'Google Cloud Credit', 'currency': 'USD',
                'pricing': {'asOf': '2026-12-24', 'source': 'https://ai.google.dev/gemini-api/docs/pricing', 'cacheWrites': '5m'}, 'grantModel': 'stacking',
                'meter': None, 'editing': {'available': True, 'reason': ''},
                'pool': {'hasEstimate': True, 'lowerBound': False, 'monthlyCredit': 0, 'monthlyCreditText': '$100.00', 'available': 732.75, 'availableText': '$732.75',
                    'used': 0, 'usedText': '$18.20', 'left': 0, 'leftText': '$714.55', 'overage': 0, 'overageText': '$0.00', 'remainingFraction': .98, 'remainingPercent': 98, 'level': 'ok',
                    'nextRefill': {'accountIds': [ultra['id']], 'refillAtEpoch': ultra['renewsAtEpoch'], 'refillInSeconds': 0, 'gain': 100, 'gainText': '$100.00', 'gainFraction': .02, 'gainPercent': 2},
                    'fullAtEpoch': None, 'fullInSeconds': None, 'accountCount': 2, 'countedCount': 1, 'missingCount': 1},
                'accounts': [ultra, pro],
                'unlinked': [{'organizationId': GOOGLE_SEEN, 'firstSeenEpoch': epoch(now - timedelta(days=1)), 'lastSeenEpoch': epoch(seen_at), 'requests': 4, 'reason': 'notConfigured'}],
                'orphans': []},
            'renewals': {}, 'organizations': {'state': 'ok', 'revision': '7', 'config_items_ignored': 0}},
        'google_editor': {'available': True, 'reason': '', 'revision': '6', 'max_api_credit_items': 16, 'max_renewal_items': 0, 'max_batch_bytes': 4096,
            'credentials': [], 'renewal_orphans': [], 'api_credit_orphans': [], 'held_api_credits': [],
            'organizations': {'available': True, 'reason': '', 'revision': '7', 'max_items': 16, 'max_ops': 16,
                'items': [{'id': ultra['id'], 'label': 'Ultra 20x', 'organization_id': GOOGLE_ULTRA, 'credentials': [GOOGLE_KEY]},
                          {'id': pro['id'], 'label': 'Pro', 'organization_id': GOOGLE_PRO, 'credentials': []}]}},
        'google_meter': {'schema': 1, 'since': iso(now - timedelta(days=3)), 'started_at': iso(now - timedelta(hours=2)), 'flushed_at': iso(now - timedelta(minutes=2)),
            'restarts': 1, 'received': 60, 'counted': 40, 'rejected': 0,
            'gaps': [{'from': iso(now - timedelta(hours=3)), 'to': iso(now - timedelta(hours=2)), 'reason': 'shutdown'}],
            'organizations': {GOOGLE_KEY: {'since': iso(now - timedelta(days=3)), 'last_seen_at': iso(now - timedelta(minutes=5)), 'last_success_at': iso(now - timedelta(minutes=5)),
                'days': [{'start': iso(midnight), 'usage': [{'model': 'gemini-3.8-flash', 'requests': 40, 'input': 9000, 'output': 900}]}],
                'hours': [{'start': iso(this_hour), 'usage': [{'model': 'gemini-3.8-flash', 'requests': 40, 'input': 9000, 'output': 900}]}]}},
            'unlinked': [{'organization_id': GOOGLE_SEEN, 'first_seen_at': iso(now - timedelta(days=1)), 'last_seen_at': iso(seen_at), 'requests': 4}],
            'auths': {}, 'auth_ids': {}},
    }
editor = editor_state()
plans = {'5f2b8c41d09e7a36': 'max_20x', '0a1b2c3d4e5f6071': 'team'}
def escape_values(value):
    # html.EscapeString, as CPA applies it to every string value (never a key).
    if isinstance(value, str):
        return value.replace('&', '&amp;').replace('<', '&lt;').replace('>', '&gt;').replace('"', '&#34;').replace("'", '&#39;')
    if isinstance(value, list):
        return [escape_values(item) for item in value]
    if isinstance(value, dict):
        return {key: escape_values(item) for key, item in value.items()}
    return value
def saved(body):
    # What Quota Cache would answer a save that commits, applied to the
    # editor's status so the page's next read shows it.
    state_ = editor['credit_state']
    if body['kind'] == 'apiCredits':
        blocks = {}
        for item in body['items']:
            found = [a for a in state_['api_credits']['accounts'] if a['id'] == item['id']] if state_['api_credits'] else []
            if not found:
                if state_['api_credits']:
                    state_['api_credits']['orphans'] = [o for o in state_['api_credits']['orphans'] if o['id'] != item['id']]
                editor['editor']['api_credit_orphans'] = [o for o in editor['editor']['api_credit_orphans'] if o['id'] != item['id']]
                blocks[item['id']] = None
                continue
            s_ = found[0]['settings']
            s_['monthlyUsd'] = item['monthlyUsd'] or ''
            found[0]['monthlyCreditSource'] = 'dashboard' if item['monthlyUsd'] else 'none'
            found[0]['monthlyCreditText'] = f"${Decimal(item['monthlyUsd']):,.2f}" if item['monthlyUsd'] else ''
            s_['revision'] = '13'
            blocks[item['id']] = s_
        return 200, {'ok': True, 'unchanged': False, 'revision': '13', 'settings': blocks}
    if body['kind'] == 'renewals':
        blocks = {}
        for item in body['items']:
            blocks[item['id']] = None
            for c in editor['editor']['credentials']:
                if c['auth_index'] == item['id']:
                    c['renewal'] = {'date': item['date'], 'revision': '13', 'updatedAtEpoch': epoch(now)} if item['date'] else None
                    c['renewal_source'] = 'dashboard' if item['date'] else ('estimated' if c['renewal_estimate_at_epoch'] else '')
                    blocks[item['id']] = c['renewal']
            editor['editor']['renewal_orphans'] = [o for o in editor['editor']['renewal_orphans'] if o['id'] != item['id']]
        return 200, {'ok': True, 'unchanged': False, 'revision': '13', 'settings': blocks}
    if body['kind'] == 'openaiApiCredits':
        blocks = {}
        for item in body['items']:
            for found in editor['openai_credits']['api_credits']['accounts']:
                if found['id'] == item['id']:
                    found['settings'].update(monthlyUsd=item['monthlyUsd'] or '', revision='5')
                    found['monthlyCreditSource'] = 'dashboard' if item['monthlyUsd'] else 'none'
                    blocks[item['id']] = found['settings']
        return 200, {'ok': True, 'unchanged': False, 'revision': '5', 'settings': blocks}
    if body['kind'] == 'openaiOrganizations':
        # Only adds: one is listed, and the credit state lists it at once,
        # as a publish after the save does, no longer seen unlisted.
        organizations = editor['openai_editor']['organizations']
        if body['baseRevision'] != organizations['revision']:
            return 409, {'error': 'conflict', 'revision': organizations['revision'], 'organizations': organizations['items']}
        doc = editor['openai_credits']['api_credits']
        for op in body['ops']:
            organizations['items'].append({'id': oai_account(op['organizationId']), 'label': op['label'], 'organization_id': op['organizationId']})
            doc['accounts'].append(openai_account(len(doc['accounts']), op['label'], op['organizationId'], 'needsSettings', estimate=False,
                                                  issue='Set the monthly credit and refill date.', issues=['needsCredit', 'needsRefillDate']))
            doc['unlinked'] = [u for u in doc['unlinked'] if u['organizationId'] != op['organizationId']]
        doc['pool']['accountCount'] = len(doc['accounts'])
        organizations['revision'] = str(int(organizations['revision'] or '0') + 1)
        return 200, {'ok': True, 'unchanged': False, 'revision': organizations['revision'], 'organizations': organizations['items']}
    if body['kind'] == 'googleCloudCredits':
        blocks = {}
        for item in body['items']:
            for found in editor['google_credits']['api_credits']['accounts']:
                if found['id'] == item['id']:
                    found['settings'].update(monthlyUsd=item['monthlyUsd'] or '', renews=item['renews'] or '', revision='7')
                    if item['reading']:
                        found['settings']['reading'] = {'remainingUsd': item['reading']['remainingUsd'], 'atEpoch': calendar.timegm(time.strptime(item['reading']['at'], '%Y-%m-%dT%H:%M:%SZ')), 'enteredAtEpoch': epoch(now)}
                    blocks[item['id']] = found['settings']
        return 200, {'ok': True, 'unchanged': False, 'revision': '7', 'settings': blocks}
    if body['kind'] == 'googleOrganizations':
        # Adds and credentials ops, as the plugin applies them: a billing
        # account added is listed at once, and a key assigned is no longer
        # seen unassigned.
        organizations = editor['google_editor']['organizations']
        if body['baseRevision'] != organizations['revision']:
            return 409, {'error': 'conflict', 'revision': organizations['revision'], 'organizations': organizations['items']}
        doc = (editor['google_credits'] or {}).get('api_credits')
        for op in body['ops']:
            if op['op'] == 'add':
                organizations['items'].append({'id': gcb_account(op['organizationId']), 'label': op['label'], 'organization_id': op['organizationId'], 'credentials': sorted(op.get('credentials', []))})
            elif op['op'] == 'credentials':
                for item in organizations['items']:
                    if item['id'] == op['id']: item['credentials'] = sorted(op['credentials'])
        listed = {key for item in organizations['items'] for key in item['credentials']}
        if doc:
            doc['unlinked'] = [u for u in doc['unlinked'] if u['organizationId'] not in listed]
        if 'google_meter' in editor:
            editor['google_meter']['unlinked'] = [u for u in editor['google_meter']['unlinked'] if u['organization_id'] not in listed]
        organizations['revision'] = str(int(organizations['revision'] or '0') + 1)
        return 200, {'ok': True, 'unchanged': False, 'revision': organizations['revision'], 'organizations': organizations['items']}
    organizations = editor['editor']['organizations']
    if body['baseRevision'] != organizations['revision']:
        return 409, {'error': 'conflict', 'revision': organizations['revision'], 'organizations': organizations['items']}
    for op in body['ops']:
        if op['op'] == 'remove':
            organizations['items'] = [i for i in organizations['items'] if i['id'] != op['id']]
        elif op['op'] == 'rename':
            for i in organizations['items']:
                if i['id'] == op['id']: i['label'] = op['label']
        else:
            organizations['items'].append({'id': org_account(op['organizationId']), 'label': op['label'], 'organization_id': op['organizationId']})
    organizations['revision'] = str(int(organizations['revision']) + 1)
    return 200, {'ok': True, 'unchanged': False, 'revision': organizations['revision'], 'organizations': organizations['items']}

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *unused):
        pass

    def parse_request(self):
        if not super().parse_request():
            return False
        state['requests'].append((self.command, self.path))
        return True

    def route_path(self):
        # /a and /b stand for two CPAs behind this one origin under different
        # prefixes; both answer exactly as the unprefixed one does.
        return self.path[2:] if self.path.startswith(('/a/v0/', '/b/v0/')) else self.path

    def do_GET(self):
        path = self.route_path()
        if path == '/v0/resource/plugins/quota-cache/status':
            self.send_response(200)
            for name,values in shell['Headers'].items():
                for value in values: self.send_header(name,value)
            self.end_headers(); self.wfile.write(html)
        elif path == '/v0/management/plugins/quota-cache/status':
            # Refusals carry CPA's own messages (AuthenticateManagementKey),
            # which the page uses to explain why it stopped asking.
            state['reads'] += 1
            gate = state.get('hold_status')
            if gate is not None:
                assert gate.wait(8), 'test did not release the held status response'
            if state['mode'] in ('drop', 'slowdrop'):
                # The link drops after the request went out: no status at all;
                # slowdrop first waits long enough to open a card meanwhile.
                if state['mode'] == 'slowdrop':
                    time.sleep(4)
                self.close_connection = True
                return
            if state['mode'] == 'hang':
                # CPA refuses at once, but its answer arrives only after the
                # page has given up waiting.
                time.sleep(11)
                try:
                    raw = json.dumps({'error':'invalid management key'}).encode()
                    self.send_response(401); self.send_header('Content-Type','application/json'); self.end_headers(); self.wfile.write(raw)
                except OSError:
                    pass
                return
            key = self.headers.get('Authorization')
            if key is None:
                state['keyless'] += 1
                code,data = 401,{'error':'missing management key'}
            elif key != 'Bearer synthetic-sidebar-key' or state['mode']=='unauthorized':
                code,data = 401,{'error':'invalid management key'}
            elif state['mode']=='banned':
                code,data = 403,{'error':'IP banned due to too many failed attempts. Try again in 29m40s'}
            elif state['mode']=='unavailable':
                code,data = 503,{'error':'cache_unavailable'}
            else:
                code,data = 200,copy.deepcopy(fixture)
                if state['mode']=='empty':
                    data.update(entries={},history=[],provider_cooldown={},refresh={'requested_at':None,'remaining':0})
                if state['mode']=='credits':
                    data['entries'].update(copy.deepcopy(credits))
                    data['api_meter'] = copy.deepcopy(meter)
                if state['mode']=='untrusted':
                    data['entries']['codex:synthetic-codex']['last_error'] = '<img src=x onerror="window.injected=true">'
                if state['mode']=='editor':
                    data.update(copy.deepcopy(editor))
                    for auth, plan in plans.items():
                        data['entries']['claude:' + auth] = dict(copy.deepcopy(data['entries']['claude:synthetic-claude']), auth_index=auth, plan=plan)
                data['status_reads'] = state['reads']
                data['strings_escaped'] = state['escaped']
                if state['escaped']:
                    data = escape_values(data)
            raw=json.dumps(data).encode()
            self.send_response(code); self.send_header('Content-Type','application/json'); self.end_headers(); self.wfile.write(raw)
        else:
            self.send_response(404); self.end_headers()

    def do_POST(self):
        # The save route. Every request is recorded with the headers the page
        # sent; the answer is the next queued one, else a committed save.
        path = self.route_path()
        raw = self.rfile.read(int(self.headers.get('Content-Length') or 0))
        if path == '/v0/management/plugins/quota-cache/warmup':
            assert self.headers.get('Authorization') == 'Bearer synthetic-sidebar-key'
            state['warmups'] += 1
            self.send_response(202); self.end_headers()
            return
        if path != '/v0/management/plugins/quota-cache/settings':
            self.send_response(404); self.end_headers(); return
        body = json.loads(raw)
        state['posts'].append({'auth': self.headers.get('Authorization'), 'type': self.headers.get('Content-Type'), 'site': self.headers.get('Sec-Fetch-Site'), 'body': body})
        headers = {}
        if self.headers.get('Authorization') is None:
            state['keyless'] += 1
            code, data = 401, {'error': 'missing management key'}
        elif state['answers'] and state['answers'][0] == 'drop':
            # The link drops after the save went out: no answer at all.
            state['answers'].pop(0)
            self.close_connection = True
            return
        elif state['answers']:
            code, data, headers = state['answers'].pop(0)
        else:
            code, data = saved(body)
        if state['escaped']:
            data = escape_values(data)
        out = json.dumps(data).encode()
        self.send_response(code); self.send_header('Content-Type', 'application/json'); self.send_header('Cache-Control', 'no-store')
        for name, value in headers.items(): self.send_header(name, value)
        self.end_headers(); self.wfile.write(out)

server = ThreadingHTTPServer(('127.0.0.1',0), Handler)
threading.Thread(target=server.serve_forever,daemon=True).start()
origin = f'http://127.0.0.1:{server.server_port}'
session = 'quota-sidebar-' + str(os.getpid())
binary = os.environ.get('QUOTA_CACHE_AGENT_BROWSER','agent-browser')

# Holds the page's 30-second timer so the test can fire its ticks on demand
# instead of waiting for them. Other timers run as normal.
hook = Path(tmp.name) / 'ticks.js'
hook.write_text('''
window.__quotaCacheTicks = [];
const setIntervalNative = window.setInterval;
window.setInterval = function (callback, delay, ...rest) {
  if (delay === 30000) { window.__quotaCacheTicks.push(callback); return 0; }
  return setIntervalNative.call(this, callback, delay, ...rest);
};
''')
REFUSED = 'quota-cache.console-refused'

def browser(*command):
    result = subprocess.run([binary,'--session',session,'--json',*command],text=True,capture_output=True,timeout=45)
    if result.returncode:
        raise AssertionError(result.stdout + result.stderr)
    data = json.loads(result.stdout)
    if data.get('success') is False: raise AssertionError(data)
    return data.get('data',{})

def check(expression):
    try:
        browser('wait','--fn',expression)
    except AssertionError:
        # Say what the page showed, which is all synthetic.
        shown = browser('eval', "document.querySelector('main').innerText.slice(0, 6000)")
        raise AssertionError('%s\n--- the page showed ---\n%s' % (expression, shown.get('result', shown)))

def until(predicate, message):
    deadline = time.monotonic() + 10
    while not predicate():
        if time.monotonic() > deadline: raise AssertionError(message)
        time.sleep(.05)

def ticks(count):
    # Fire the page's automatic update count times, then give anything it
    # sent time to arrive.
    browser('eval', 'for (let i = 0; i < %d; i++) window.__quotaCacheTicks.forEach(tick => tick())' % count)
    time.sleep(.5)

def stored(value, name='cli-proxy-auth'):
    return "localStorage.setItem('%s', JSON.stringify(%s))" % (name, value)

def remembered(key, base='location.origin', extra=''):
    return stored("{version:0, state:{managementKey:'%s', rememberPassword:true, apiBase:%s%s}}" % (key, base, extra))

# The console's obfuscated form of a remembered session, as it stores it.
# Management Center v1.27.0 and later write enc::v2::, keyed by the address
# alone; older consoles wrote enc::v1::, keyed by the address and the
# browser's user agent. scripts/tests/session.test.mjs checks the page against
# upstream's own output for both.
def obfuscated(version):
    agent = " + '|' + navigator.userAgent" if version == 'v1' else ''
    return '''(() => {
  const plain = new TextEncoder().encode(JSON.stringify({version:0, state:{managementKey:'synthetic-sidebar-key', rememberPassword:true, apiBase:location.origin + '/v8/management'}}));
  const salt = new TextEncoder().encode('cli-proxy-api-webui::secure-storage|' + location.host%s);
  let raw = '';
  plain.forEach((byte, i) => { raw += String.fromCharCode(byte ^ salt[i %% salt.length]); });
  localStorage.setItem('cli-proxy-auth', 'enc::%s::' + btoa(raw));
})()''' % (agent, version)
OBFUSCATED = obfuscated('v2')
LEGACY_OBFUSCATED = obfuscated('v1')

def load(*seeds):
    browser('eval', 'localStorage.removeItem("cli-proxy-auth"); localStorage.removeItem("managementKey"); localStorage.removeItem("apiBase"); localStorage.removeItem("isLoggedIn");' + ';'.join(seeds))
    browser('reload')

def press(container, text):
    # A button by its accessible name, inside one card: its aria-label when
    # it has one, else its text.
    browser('eval', "(() => { const b = [...document.querySelectorAll(%s)].find(b => (b.getAttribute('aria-label') || b.textContent.trim()) === %s); if (!b) throw new Error('no button ' + %s + ' among ' + JSON.stringify([...document.querySelectorAll(%s)].map(b => b.getAttribute('aria-label') || b.textContent.trim()))); b.click(); })()"
            % (json.dumps(container + ' button'), json.dumps(text), json.dumps(text), json.dumps(container + ' button')))

def pick_date(selector, value):
    # A date picked in the browser's date control. Typing cannot fill one
    # (its segments follow the locale), so the value is set and the control's
    # own input event dispatched, as a pick does.
    browser('eval', "(e => { e.focus(); e.value = %s; e.dispatchEvent(new Event('input', {bubbles: true})); e.dispatchEvent(new Event('change', {bubbles: true})); })(document.querySelector(%s))" % (json.dumps(value), json.dumps(selector)))

def text_of(selector):
    return "document.querySelector(%s).textContent" % json.dumps(selector)

def posted(count, message):
    until(lambda: len(state['posts']) == count, message)
    time.sleep(.3)
    assert len(state['posts']) == count, message
    return state['posts'][-1]

def refreshed():
    # Refresh view, then wait until the status it read has been drawn: the
    # request has been answered and the button is back.
    before = state['reads']
    browser('click', '#refresh')
    until(lambda: state['reads'] > before, 'Refresh view did not read the status')
    check("!document.querySelector('#refresh').disabled")

def tick_drawn():
    # Fire the page's automatic update once and wait until it is drawn: the
    # first organization's label is changed for that read alone, which only
    # the Organizations card shows.
    items = editor['editor']['organizations']['items']
    label = items[0]['label']
    marker = label + '-drawn-' + str(state['reads'] + 1)
    items[0]['label'] = marker
    try:
        ticks(1)
        check("document.querySelector('#organizations').textContent.includes(%s) && !document.querySelector('#refresh').disabled" % json.dumps(marker))
    finally:
        items[0]['label'] = label

def partial_renewal():
    press('#renewals', 'Set renewal dates')
    check("document.activeElement === document.querySelector('#qc-renewal-0')")
    browser('focus', '#qc-renewal-1')
    browser('press', '1')
    browser('press', '0')
    browser('eval', "window.__date = document.querySelector('#qc-renewal-1')")
    check("window.__date.validity.badInput && document.activeElement === window.__date")

def deferred_view_checks():
    """A warm-up cannot replace partly typed date digits while updates are paused."""
    global editor
    editor = editor_state()
    editor['warmup'] = {'enabled': True, 'hours': '00:00-24:00', 'timezone': 'UTC',
                        'model': 'synthetic', 'effort': 'low', 'accounts': []}
    state.update(mode='editor', escaped=False, answers=[])
    refreshed()
    for in_flight in (False, True):
        reads, warmups = state['reads'], state['warmups']
        if in_flight:
            # Hold the response until the draft has opened.
            gate = threading.Event()
            state['hold_status'] = gate
            browser('eval', 'performance.clearResourceTimings()')
        else:
            partial_renewal()
        browser('eval', "document.querySelector('#warm-all').click()")
        until(lambda: state['warmups'] == warmups + 1, 'missing authenticated warm-up')
        check("!document.querySelector('#warm-all').disabled && document.querySelector('#warmup-result').textContent.includes('Queued idle accounts')")
        if in_flight:
            try:
                until(lambda: state['reads'] == reads + 1, 'warm-up did not refresh the idle view')
                partial_renewal()
            finally:
                state.pop('hold_status')
                gate.set()
            check("performance.getEntriesByType('resource').some(e => e.name.endsWith('/quota-cache/status') && e.responseEnd)")
        ticks(1)
        check("window.__date.isConnected && window.__date.validity.badInput && document.activeElement === window.__date")
        assert state['reads'] == reads + int(in_flight), 'a visible draft was refreshed'
        press('#renewals .edit-foot', 'Cancel')
        until(lambda: state['reads'] == reads + int(in_flight) + 1, 'deferred update did not run after Cancel')
        check("!document.querySelector('#refresh').disabled && !document.querySelector('#renewals form')")
        assert state['reads'] == reads + int(in_flight) + 1, 'duplicate deferred update'

    # A lost save pauses the timer independently of a visible editor.
    posts, reads = len(state['posts']), state['reads']
    state['answers'] = ['drop']
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '291')
    press('#api-credits', 'Save')
    posted(posts + 1, 'missing dropped save')
    check("%s.includes('No answer came back')" % text_of('#api-credits .edit-foot'))
    press('#api-credits .edit-foot', 'Cancel')
    check("!document.querySelector('#refresh').disabled && !document.querySelector('#api-credits form')")
    ticks(3)
    assert state['reads'] == reads and len(state['posts']) == posts + 1, 'Cancel resumed a lost save or status timer'
    refreshed()
    assert state['reads'] == reads + 1 and len(state['posts']) == posts + 1
    ticks(1)
    assert state['reads'] == reads + 2, 'manual refresh did not resume the timer'

def desktop_editor():
    browser('set', 'viewport', '1280', '900')
    browser('set', 'media', 'light')
    state.update(mode='editor', escaped=False, answers=[])
    refreshed()

def check_fragments(*sections):
    browser('set', 'viewport', '1280', '600')
    for section in sections:
        browser('eval', "scrollTo(0, 0); history.replaceState(null, '', location.pathname + '#%s')" % section)
        browser('reload')
        check("!document.querySelector('#content').hidden && scrollY > 0 && document.querySelector('#%s').getBoundingClientRect().top < innerHeight / 2" % section)
    browser('eval', "history.replaceState(null, '', location.pathname); scrollTo(0, 0)")
    browser('set', 'viewport', '1280', '900')

def editor_checks():
    """The editor's cards, against the editor status."""
    global editor
    desktop_editor()
    check("!document.querySelector('#organizations').hidden && !document.querySelector('#api-credits').hidden && !document.querySelector('#renewals').hidden")
    # At rest: the organizations, their notes, and the cards' rows with the
    # marks that say where each value comes from.
    check("(t => t.includes('alpha') && t.includes('00000000…0001') && t.includes('Edit organizations') && t.includes('still lists 3 organizations under claude-api-credits. This version doesn’t read them') && !t.includes('Moved'))(%s)" % text_of('#organizations'))
    check("document.querySelector('#organizations span.org-id').title === '00000000-0000-4000-8000-000000000001'")
    check("document.querySelector('#api-credits tbody td.account .secondary').textContent === '00000000…0001'")
    check("(t => t.includes('$260.50') && t.includes('entered here') && !t.includes('config') && t.includes('$180.00') && t.includes('in use') && t.includes('Needs refill date') && t.includes('Enter Console reading') && t.includes('org-7c1e09a4d2b3'))(%s)" % text_of('#api-credits'))
    check("(t => t.includes('foxtrot@example.com') && t.includes('Max 20x') && t.includes('entered here') && t.includes('estimated') && t.includes('not known yet') && t.includes('9c1e…a1a1'))(%s)" % text_of('#renewals'))
    screenshot = lambda name: browser('screenshot', str(args.artifacts / name), '--full')
    def named_by_text(container):
        # Every button with an aria-label is named with the words it shows,
        # so speech input reaches it by them (WCAG 2.5.3, Label in Name, which
        # the audit's wcag2a and wcag2aa rules do not cover).
        found = browser('eval', "[...document.querySelectorAll(%s)].map(b => [b.textContent.replace(/\\s+/g, ' ').trim(), (b.getAttribute('aria-label') || '').replace(/\\s+/g, ' ').trim()]).filter(([text, label]) => label && !label.toLowerCase().includes(text.toLowerCase()))" % json.dumps(container + ' button'))
        assert found.get('result') == [], 'buttons named without the words they show: %r' % found.get('result', found)
    def audit(name):
        result = browser('a11y', '--tags', 'wcag2a,wcag2aa')
        (args.artifacts / (name + '-a11y.json')).write_text(json.dumps(result, indent=2))
        assert result.get('violations') == [], result
        named_by_text('main')
    screenshot('editor-rest.png')
    audit('editor-rest')
    assert browser('errors').get('errors', []) == [], 'the page threw'
    # A view update at rest keeps every node whose content did not change, so
    # focus stays on the control the reader is on; a card that changed puts
    # focus back on its control by id.
    browser('eval', "(b => { b.focus(); b.kept = true; })(document.querySelector('#qc-renewals-edit'))")
    tick_drawn()
    check("document.activeElement === document.querySelector('#qc-renewals-edit') && document.activeElement.kept === true")
    editor['credit_state']['api_credits']['pool']['leftText'] = '$331.00'
    browser('eval', "(b => { b.focus(); b.kept = true; })(document.querySelector('#qc-credits-edit'))")
    tick_drawn()
    check("%s.includes('$331.00 left') && document.activeElement.id === 'qc-credits-edit' && document.activeElement.kept !== true" % text_of('#api-credits .section-head'))
    editor['credit_state']['api_credits']['pool']['leftText'] = '$332.00'
    tick_drawn()
    check("%s.includes('$332.00 left')" % text_of('#api-credits .section-head'))
    # Quota Glance's Edit in Quota Cache links name a section, which the page
    # scrolls to once the first status has drawn it.
    check_fragments('renewals', 'api-credits')
    reads = state['reads']

    # Edit, change a credit, save: exactly one POST, JSON, with the
    # remembered key, and the view read again with the new figures.
    press('#api-credits', 'Edit credits and dates')
    check("document.querySelector('#api-credits form') && document.querySelector('#view-status').textContent === 'View updates paused while you edit' && document.querySelector('#refresh').disabled")
    check("document.activeElement === document.querySelector('#qc-credit-0-monthly')")
    # The foot says where organizations are edited.
    check("%s.includes('Labels and Organization IDs are edited under Organizations.')" % text_of('#api-credits'))
    # Every row's fields share their labels, so each is named by its
    # organization first.
    named = "(e => e.getAttribute('aria-labelledby').split(' ').map(id => document.getElementById(id).textContent).join(' '))(document.querySelector(%s))"
    check("%s === 'alpha Monthly credit, USD' && %s === \"o'neil & co Refills on, UTC\"" % (named % json.dumps('#qc-credit-0-monthly'), named % json.dumps('#qc-credit-1-refill')))
    # The foot stays pinned to the bottom of a short window while the rows
    # above it run past.
    browser('set', 'viewport', '1280', '400')
    browser('eval', "document.querySelector('#api-credits form').scrollIntoView({block: 'start'})")
    check("document.querySelector('#api-credits .edit-foot').getBoundingClientRect().bottom <= innerHeight + 1 && document.querySelector('#api-credits form').getBoundingClientRect().bottom > innerHeight + 40")
    # Keyboard focus is never hidden under the pinned foot (WCAG 2.4.11, Focus
    # Not Obscured): in a sidebar as narrow as the console's, each control Tab
    # reaches in a card is scrolled clear of the foot, its focus ring
    # included, and Tab onto the foot's own controls, always in view, scrolls
    # nothing. Real key presses, so the browser does the scrolling.
    browser('set', 'viewport', '420', '800')
    clear = "(e => { const form = e.closest('form'), foot = form && form.querySelector(':scope > .edit-foot'); return !foot || foot.contains(e) || (e.closest('.box') || e).getBoundingClientRect().bottom + 6 <= foot.getBoundingClientRect().top })(document.activeElement)"
    def tab_through(first, last):
        browser('eval', 'scrollTo(0, 0)')
        browser('focus', first)
        reached = []
        while last not in reached:
            assert len(reached) < 40, 'Tab never reached %s: %r' % (last, reached)
            before = browser('eval', 'scrollY').get('result')
            browser('press', 'Tab')
            check(clear)
            focused, after = browser('eval', '[document.activeElement.id, scrollY]').get('result')
            reached.append(focused)
        assert after == before, 'Tab onto %s scrolled the page from %s to %s' % (last, before, after)
        return reached
    assert 'qc-credit-1-monthly' in tab_through('#qc-credit-0-monthly', 'qc-credits-cancel')
    # One card is edited at a time.
    press('#api-credits .edit-foot', 'Cancel')
    check("!document.querySelector('#qc-renewals-edit').disabled")
    press('#renewals', 'Set renewal dates')
    check("document.activeElement === document.querySelector('#qc-renewal-0')")
    assert 'qc-renewal-2' in tab_through('#qc-renewal-0', 'qc-renewals-cancel')
    press('#renewals .edit-foot', 'Cancel')
    check("!document.querySelector('#qc-credits-edit').disabled")
    press('#api-credits', 'Edit credits and dates')
    check("document.activeElement === document.querySelector('#qc-credit-0-monthly')")
    browser('set', 'viewport', '1280', '900')
    browser('eval', 'scrollTo(0, 0)')
    ticks(3)
    assert state['reads'] == reads, 'the view updated while a card was being edited'
    # An edit still to fix is unsaved too: leaving asks first.
    browser('fill', '#qc-credit-0-monthly', '1,50')
    check("(t => t.includes('1 unsaved') && t.includes('1 to fix'))(%s) && (e => (dispatchEvent(e), e.defaultPrevented))(new Event('beforeunload', {cancelable: true}))" % text_of('#api-credits'))
    browser('fill', '#qc-credit-0-monthly', '275')
    check("(t => t.includes('changed') && t.includes('was $200.00') && t.includes('1 change'))(%s)" % text_of('#api-credits'))
    screenshot('editor-credits.png')
    audit('editor-credits')
    # Every press on a card says where focus goes next, since the card is
    # drawn afresh: Save from the keyboard keeps it through the save, and the
    # card at rest puts it on its Edit button.
    browser('focus', '#qc-credits-save')
    browser('press', 'Enter')
    post = posted(1, 'Save did not send exactly one request')
    assert post['type'] == 'application/json' and post['auth'] == 'Bearer synthetic-sidebar-key' and post['site'] == 'same-origin', post
    assert post['body'] == {'kind': 'apiCredits', 'items': [{'id': org_account(org_id(1)), 'baseRevision': '11', 'monthlyUsd': '275', 'renews': '2026-09-29', 'reading': None}]}, post['body']
    check("!document.querySelector('#api-credits form') && %s.includes('Saved 1 change')" % text_of('#api-credits'))
    until(lambda: state['reads'] > reads, 'the view was not read again after a save')
    check("(t => t.includes('$275.00') && t.includes('entered here'))(%s) && !document.querySelector('#refresh').disabled"
          % text_of('#api-credits tbody tr:first-child td:nth-child(2)'))
    check("document.activeElement === document.querySelector('#qc-credits-edit')")
    # The saved line goes after 20 seconds. That redraws only the cards at
    # rest: a card being edited keeps its nodes, so a date typed halfway,
    # which no draft can hold, and focus stay as they were.
    partial_renewal()
    time.sleep(21)
    check("!%s.includes('Saved 1 change') && window.__date.isConnected && window.__date.validity.badInput && document.activeElement === window.__date" % text_of('#api-credits'))
    # So does the Accounts table's provider filter, which draws the same
    # status again.
    for provider in ('claude', 'all'):
        browser('eval', "(s => { s.value = %s; s.dispatchEvent(new Event('change', {bubbles: true})); })(document.querySelector('#provider'))" % json.dumps(provider))
        check("window.__date.isConnected && window.__date.validity.badInput && document.activeElement === window.__date")
    press('#renewals .edit-foot', 'Cancel')
    check("!document.querySelector('#renewals form') && document.activeElement === document.querySelector('#qc-renewals-edit')")

    # A caption's links keep their nodes while their card is open. Focus
    # leaving a refill date hides its hint, and the window taking focus again
    # brings the card up to date with the console's session; neither takes
    # away the link the reader is pressing or is on. Real clicks: one lands
    # only if the button pressed is still there when the mouse comes up.
    press('#api-credits', 'Edit credits and dates')
    clear = lambda field: '#qc-credit-1-%s-caps button[aria-label^="Clear"]' % field
    browser('focus', '#qc-credit-1-refill')
    check("document.querySelector('#qc-credit-1-refill-caps .cap.help') !== null")
    browser('click', clear('refill'))
    check("%s.includes('cleared') && document.activeElement === document.querySelector('#qc-credit-1-refill')" % text_of('#qc-credit-1-refill-caps'))
    press('#qc-credit-1-refill-caps', 'Undo')
    browser('focus', '#qc-credit-1-refill')
    browser('click', clear('monthly'))
    check("%s.includes('cleared') && document.activeElement === document.querySelector('#qc-credit-1-monthly')" % text_of('#qc-credit-1-monthly-caps'))
    press('#qc-credit-1-monthly-caps', 'Undo')
    # From the keyboard: focus moves from the date to its Clear, then the
    # window takes focus again.
    def stays_on(link):
        browser('eval', "window.__link = document.querySelector(%s); window.__link.focus()" % json.dumps(link))
        check("document.activeElement === window.__link")
        browser('eval', "dispatchEvent(new Event('focus'))")
        check("document.activeElement === window.__link && window.__link.isConnected")
    browser('focus', '#qc-credit-1-refill')
    stays_on(clear('refill'))
    check("%s === 'no changes'" % text_of('#api-credits .edit-foot .count'))
    press('#api-credits .edit-foot', 'Cancel')
    press('#renewals', 'Set renewal dates')
    stays_on('#qc-renewal-0-caps button[aria-label^="Use estimate"]')
    press('#renewals .edit-foot', 'Cancel')
    press('#organizations', 'Edit organizations')
    browser('fill', '#qc-org-0-label', 'alpha-two')
    stays_on('#qc-org-0-label-caps button')
    press('#organizations .edit-foot', 'Cancel')
    check("!document.querySelector('#api-credits form') && !document.querySelector('#renewals form') && !document.querySelector('#organizations form')")

    # Clear sends null; an orphan is cleared with every value null.
    press('#api-credits', 'Edit credits and dates')
    named_by_text('#api-credits')
    press('#api-credits', "Clear the monthly credit for o'neil & co")
    check("%s.includes('cleared')" % text_of('#qc-credit-1-monthly-caps'))
    press('#api-credits', 'Remove saved values for org-7c1e09a4d2b3')
    check("%s.includes('2 changes') && /^qc-credit-orphan-\\d+-undo$/.test(document.activeElement.id)" % text_of('#api-credits'))
    press('#api-credits', 'Save')
    post = posted(2, 'Clear did not send one request')
    assert post['body']['items'] == [{'id': org_account(org_id(2)), 'baseRevision': '12', 'monthlyUsd': None, 'renews': '2026-09-20', 'reading': {'remainingUsd': '180.00', 'at': iso(datetime.fromtimestamp(editor['credit_state']['api_credits']['accounts'][1]['settings']['reading']['atEpoch'], timezone.utc))}},
                                     {'id': 'org-7c1e09a4d2b3', 'baseRevision': '3', 'monthlyUsd': None, 'renews': None, 'reading': None}], post['body']
    check("!document.querySelector('#api-credits form')")

    # Values that cannot be sent are said under their field, and nothing goes.
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '260,50')
    check("(t => t.includes('A comma is ambiguous. Did you mean 260.50 or 26,050.00?') && t.includes('1 to fix'))(%s) && document.querySelector('#api-credits button.save').disabled" % text_of('#api-credits'))
    press('#api-credits', 'Use 260.50')
    check("document.querySelector('#qc-credit-0-monthly').value === '260.50' && !document.querySelector('#api-credits button.save').disabled")
    # Without a session nothing is sent, even if the form is submitted anyway.
    browser('eval', "localStorage.removeItem('cli-proxy-auth')")
    browser('fill', '#qc-credit-0-monthly', '261')
    check("document.querySelector('#api-credits button.save').disabled && %s.includes('Sign in to CPA’s management console')" % text_of('#api-credits .edit-foot'))
    # A keystroke updates the foot in place: its alert and its count keep
    # their nodes, so a screen reader announces each once.
    browser('eval', "window.__foot = ['[role=alert]', '.count'].map(s => document.querySelector('#api-credits .edit-foot ' + s))")
    browser('fill', '#qc-credit-0-monthly', '2610')
    check("window.__foot.every(e => e.isConnected) && window.__foot[0] === document.querySelector('#api-credits .edit-foot [role=alert]') && window.__foot[1] === document.querySelector('#api-credits .edit-foot .count')")
    # So does a press, which renders the whole card afresh: only what changed
    # in them changes.
    browser('eval', "window.__readded = false; window.__watch = new MutationObserver(records => { window.__readded ||= records.some(r => [...r.addedNodes].some(n => window.__foot.includes(n))); }); window.__watch.observe(document.querySelector('#api-credits'), {childList: true, subtree: true})")
    press('#api-credits', 'Undo')
    check("window.__foot.every(e => e.isConnected) && window.__foot[0] === document.querySelector('#api-credits .edit-foot [role=alert]') && window.__foot[1] === document.querySelector('#api-credits .edit-foot .count') && window.__foot[1].textContent === 'no changes' && document.querySelector('#qc-credit-0-monthly').value !== '2610'")
    check("(() => { window.__watch.takeRecords().forEach(r => { window.__readded ||= [...r.addedNodes].some(n => window.__foot.includes(n)); }); window.__watch.disconnect(); return !window.__readded; })()")
    # Undo emptied the batch. Restore one otherwise valid change so the
    # forced submit has to pass the session check before it could send.
    browser('fill', '#qc-credit-0-monthly', '261')
    check("%s.includes('1 change') && %s.includes('Sign in to CPA’s management console')" %
          (text_of('#api-credits .edit-foot .count'), text_of('#api-credits .edit-foot')))
    browser('eval', "document.querySelector('#api-credits form').requestSubmit()")
    time.sleep(.5)
    assert len(state['posts']) == 2, 'the editor saved without a remembered session'
    check("document.querySelector('#qc-credit-0-monthly').value === '261' && document.querySelector('#qc-credits-save').disabled")
    browser('eval', OBFUSCATED)
    browser('fill', '#qc-credit-0-monthly', '262')
    check("!document.querySelector('#api-credits button.save').disabled")

    # A refused key latches: one request, then Save stays off, nothing is
    # retried on a press or on the timer, and a reload does not present it.
    state['answers'] = [(401, {'error': 'invalid management key'}, {})]
    reads = state['reads']
    press('#api-credits', 'Save')
    posted(3, 'a refused save was not sent once')
    check("(t => t.includes('CPA refused the remembered management key, so nothing was saved'))(%s) && document.querySelector('#api-credits button.save').disabled" % text_of('#api-credits .edit-foot'))
    # Save cannot be pressed, so focus is on the foot's notice that says why.
    check("document.activeElement === document.querySelector('#qc-credits-notice')")
    check("JSON.parse(localStorage.getItem('%s')).reason === 'refused' && !document.querySelector('#error').hidden" % REFUSED)
    browser('eval', "document.querySelector('#api-credits form').requestSubmit()")
    ticks(3)
    assert len(state['posts']) == 3 and state['reads'] == reads, 'a refused key was presented again'
    press('#api-credits .edit-foot', 'Cancel')
    check("document.activeElement === document.querySelector('#qc-credits-edit')")
    check("(t => t.includes('then select Refresh view.') && !t.includes('save again'))(%s)" % text_of('#error'))
    ticks(3)
    assert state['reads'] == reads, 'the timer resumed after a refused save'
    browser('reload')
    check("document.querySelector('#error').textContent.includes('CPA refused the console session')")
    ticks(2)
    assert state['reads'] == reads and len(state['posts']) == 3, 'a reload presented the refused key'
    refreshed()
    check("!document.querySelector('#content').hidden && document.querySelector('#error').hidden && !document.querySelector('#api-credits').hidden")
    assert state['reads'] == reads + 1

    # A lost answer may or may not have saved: the page says so, stops its
    # timer, and sends again only on Try again.
    state['answers'] = ['drop']
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '290')
    pick_date('#qc-credit-2-refill', '2026-10-15')
    press('#api-credits', 'Save')
    lost = posted(4, 'a save whose answer was lost was not sent once')['body']
    assert lost == {'kind': 'apiCredits', 'items': [
        {'id': org_account(org_id(1)), 'baseRevision': '13', 'monthlyUsd': '290', 'renews': '2026-09-29', 'reading': None},
        {'id': org_account(org_id(3)), 'baseRevision': '10', 'monthlyUsd': '100', 'renews': '2026-10-15', 'reading': None},
    ]}, lost
    check("%s.includes('No answer came back, so this may or may not have saved.') && %s.includes('Try again') && document.activeElement === document.querySelector('#qc-credits-save')" % (text_of('#api-credits .edit-foot'), text_of('#api-credits button.save')))
    time.sleep(.5)
    assert len(state['posts']) == 4, 'a lost save was sent again on its own'
    state['answers'] = [(409, {'error': 'conflict', 'revision': '14', 'conflicts': [org_account(org_id(1))],
        'current': {org_account(org_id(1)): dict(editor['credit_state']['api_credits']['accounts'][0]['settings'], monthlyUsd='280', revision='14')}}, {})]
    press('#api-credits', 'Try again')
    post = posted(5, 'a conflicting save was not sent once')
    assert post['body'] == lost, 'retry changed the original draft'
    # The conflict takes the other device's value, says so under it, and
    # keeps the other row's change.
    check("(t => t.includes('Not saved. Another device saved first.') && t.includes('Changed from another device'))(%s) && document.querySelector('#qc-credit-0-monthly').value === '280' && document.querySelector('#qc-credit-2-refill').value === '2026-10-15'" % text_of('#api-credits'))
    check("%s.includes('Try again') && document.activeElement === document.querySelector('#qc-credits-save')" % text_of('#api-credits button.save'))
    reads = state['reads']
    press('#api-credits', 'Try again')
    post = posted(6, 'Try again did not send once')
    assert post['body'] == {'kind': 'apiCredits', 'items': [lost['items'][1]]}, post['body']
    check("!document.querySelector('#api-credits form')")
    # The plugin answered, so the pause the lost answer put on the view ends.
    until(lambda: state['reads'] > reads, 'the view was not read again after a save that followed a lost answer')
    check("!document.querySelector('#view-status').textContent.includes('paused')")

    # Enter Console reading opens the editor on that row's reading.
    press('#api-credits', 'Enter Console reading for charlie')
    check("document.activeElement === document.querySelector('#qc-credit-2-amount')")
    browser('fill', '#qc-credit-2-amount', '31.80')
    check("%s.includes('Left in Console') && %s.includes('= ')" % (text_of('#api-credits'), text_of('#api-credits')))
    press('#api-credits .edit-foot', 'Cancel')

    # Claude renewal dates: a date set, one back to the estimate, and a
    # leftover date named by its shortened auth index.
    press('#renewals', 'Set renewal dates')
    pick_date('#qc-renewal-1', '2026-11-05')
    named_by_text('#renewals')
    press('#renewals', 'Use estimate for foxtrot@example.com')
    press('#renewals', 'Remove the saved renewal date for 9c1e…a1a1')
    check("/^qc-renewal-orphan-\\d+-undo$/.test(document.activeElement.id)")
    check("(t => t.includes('back to the estimate') && t.includes('was ') && t.includes('estimated') && t.includes('9c1e…a1a1') && t.includes('removing') && t.includes('3 changes'))(%s)" % text_of('#renewals'))
    screenshot('editor-renewals.png')
    audit('editor-renewals')
    press('#renewals', 'Save')
    post = posted(7, 'the renewal save was not sent once')
    assert post['body'] == {'kind': 'renewals', 'items': [{'id': '5f2b8c41d09e7a36', 'baseRevision': '3', 'date': None}, {'id': '0a1b2c3d4e5f6071', 'baseRevision': '', 'date': '2026-11-05'},
                                                       {'id': '9c1e00000000a1a1', 'baseRevision': '2', 'date': None}]}, post['body']
    check("!document.querySelector('#renewals form') && %s.includes('Saved 3 renewal dates')" % text_of('#renewals'))

    # Organizations: rename, remove after confirming, add with the ID as it
    # will be saved; a conflict takes the other device's list and keeps the
    # add row.
    press('#organizations', 'Edit organizations')
    browser('fill', '#qc-org-0-label', 'alpha-one')
    press('#organizations', 'Remove charlie')
    check("%s.includes('Remove charlie? Its amounts and readings entered here stay as an orphan you can clear below, and adding the same Organization ID again brings them back.')" % text_of('#organizations'))
    check("document.activeElement === document.querySelector('#qc-org-keep')")
    press('#organizations', 'Keep')
    check("!document.querySelector('#qc-org-keep') && document.activeElement.getAttribute('aria-label') === 'Remove charlie'")
    press('#organizations', 'Remove charlie')
    browser('eval', "document.querySelector('#organizations button.danger').click()")
    check("%s.includes('removing') && /^qc-org-\\d+-undo$/.test(document.activeElement.id)" % text_of('#organizations'))
    # The add row's fields say they are invalid exactly when their boxes
    # show it, as they are typed in and after the card is drawn again.
    invalid = lambda field, bad: check("(e => e.getAttribute('aria-invalid') === %s && e.parentElement.classList.contains('is-bad') === %s)(document.querySelector(%s))"
                                       % (json.dumps('true' if bad else 'false'), json.dumps(bad), json.dumps(field)))
    browser('fill', '#qc-org-add-label', 'Alpha-One')
    check("%s.includes('Another organization already has this label.') && document.querySelector('#organizations button.save').disabled" % text_of('#organizations'))
    invalid('#qc-org-add-label', True)
    browser('fill', '#qc-org-add-label', 'team-2')
    invalid('#qc-org-add-label', False)
    browser('fill', '#qc-org-add-id', '0000-1111')
    invalid('#qc-org-add-id', True)
    press('#organizations', 'Remove alpha')
    press('#organizations', 'Keep')
    invalid('#qc-org-add-id', True)
    browser('fill', '#qc-org-add-id', ' 00000000-0000-4000-8000-0000000000AA')
    invalid('#qc-org-add-id', False)
    check("(t => t.includes('Will be saved as 00000000-0000-4000-8000-0000000000aa') && t.includes('3 changes') && t.includes('Console → Settings → Organization. It is not a secret.'))(%s)" % text_of('#organizations'))
    screenshot('editor-organizations.png')
    audit('editor-organizations')
    elsewhere = copy.deepcopy(editor['editor']['organizations']['items']) + [{'id': org_account(org_id(4)), 'label': 'delta', 'organization_id': org_id(4)}]
    editor['editor']['organizations'].update(items=elsewhere, revision='5')
    press('#organizations', 'Save')
    post = posted(8, 'the organizations save was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '4', 'ops': [{'op': 'remove', 'id': org_account(org_id(3))}, {'op': 'rename', 'id': org_account(org_id(1)), 'label': 'alpha-one'},
                                                                              {'op': 'add', 'label': 'team-2', 'organizationId': '00000000-0000-4000-8000-0000000000aa'}]}, post['body']
    check("(t => t.includes('Another device changed the organizations first') && t.includes('1 change'))(%s) && document.querySelector('#qc-org-3-label').value === 'delta' && document.querySelector('#qc-org-0-label').value === 'alpha' && document.querySelector('#qc-org-add-label').value === 'team-2'" % text_of('#organizations'))
    press('#organizations', 'Try again')
    post = posted(9, 'the organizations retry was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '5', 'ops': [{'op': 'add', 'label': 'team-2', 'organizationId': '00000000-0000-4000-8000-0000000000aa'}]}, post['body']
    check("!document.querySelector('#organizations form') && %s.includes('Saved 1 change')" % text_of('#organizations'))
    check("%s.includes('team-2')" % text_of('#organizations tbody'))
    # A note's Dismiss puts focus on what followed the note: the table.
    browser('focus', '#qc-orgs-config-dismiss')
    browser('press', 'Enter')
    check("!%s.includes('under claude-api-credits') && document.activeElement === document.querySelector('#qc-orgs-table')" % text_of('#organizations'))
    # The note is dismissed for the count it showed: listing another item
    # brings it back, and the count dismissed stays dismissed.
    editor['credit_state']['organizations']['config_items_ignored'] = 4
    refreshed()
    check("%s.includes('still lists 4 organizations under claude-api-credits')" % text_of('#organizations'))
    editor['credit_state']['organizations']['config_items_ignored'] = 3
    refreshed()
    check("!%s.includes('under claude-api-credits')" % text_of('#organizations'))

    # Strings CPA escaped below schema 6 render as they were meant.
    state['escaped'] = True
    refreshed()
    check("(t => t.includes(\"o'neil & co\") && t.includes(\"Quota Cache's meter was full & dropped records\") && !t.includes('&#39;') && !t.includes('&amp;'))(%s)" % text_of('#content'))
    state['escaped'] = False

    # Unreadable files: no organization is listed, the cards are read-only,
    # and they say why and what to do.
    editor['credit_state']['api_credits'] = None
    editor['credit_state']['organizations'].update(state='unreadable', revision='')
    editor['editor']['organizations'].update(available=False, reason='organizationsUnreadable', revision='', items=[])
    editor['editor'].update(available=False, reason='settingsUnreadable')
    refreshed()
    check("(t => t.includes('Quota Cache cannot read its organizations file, so no organization is counted and editing them here is unavailable. Fix the file’s owner or permissions, or move snapshot.organizations.json aside and add the organizations again. The page picks that up within a few seconds.'))(%s) && !document.querySelector('#organizations .head-actions')" % text_of('#organizations'))
    check("(t => !t.includes('No Console organizations yet') && !t.includes('configuration’s'))(%s) && !document.querySelector('#organizations table') && !document.querySelector('#organizations button:not(.link)')" % text_of('#organizations'))
    # A good copy put back comes first; moved aside, the values have to be
    # entered again.
    check("(t => t.includes('Quota Cache cannot read its saved settings, so no value saved here applies. To keep the values saved here, put back a good copy of snapshot.settings.json. Moving it aside instead starts Quota Cache empty, and every value saved here has to be entered again.'))(%s) && !document.querySelector('#api-credits .head-actions') && !document.querySelector('#renewals .head-actions')" % text_of('#api-credits'))
    # A view update keeps each alert's node, so a screen reader announces
    # each once, not at every update.
    kept = "[...['#organizations', '#api-credits', '#renewals'].map(s => document.querySelector(s + ' .alert.error'))]"
    browser('eval', kept + ".forEach(node => { node.kept = true })")
    refreshed()
    check(kept + ".every(node => node.isConnected && node.kept === true)")
    screenshot('editor-unavailable.png')
    editor = editor_state()

    # With the last organization removed api_credits is null; what was saved
    # for it is still listed, from the editor, and can be cleared.
    alpha = org_account(org_id(1))
    editor['credit_state']['api_credits'] = None
    editor['editor']['organizations'].update(items=[])
    editor['editor']['api_credit_orphans'] = [{'id': alpha, 'monthlyUsd': '275', 'renews': '', 'hasReading': False, 'revision': '13', 'updatedAtEpoch': epoch(now)}]
    refreshed()
    check("(t => t.includes('No Claude Console organizations yet') && t.includes('Saved values for an organization no longer listed under Organizations: %s') && t.includes('Edit credits and dates'))(%s)" % (alpha, text_of('#api-credits')))
    press('#api-credits', 'Edit credits and dates')
    press('#api-credits', 'Remove saved values for ' + alpha)
    # Saved from the keyboard, the card puts focus on its Edit button, which
    # the status the save asked for takes away with the orphan. Focus then
    # goes to the card's heading, never to the top of the page.
    browser('focus', '#qc-credits-save')
    browser('press', 'Enter')
    post = posted(10, 'clearing an orphan with no organization listed was not sent once')
    assert post['body'] == {'kind': 'apiCredits', 'items': [{'id': alpha, 'baseRevision': '13', 'monthlyUsd': None, 'renews': None, 'reading': None}]}, post['body']
    check("!document.querySelector('#api-credits form') && !%s.includes('Saved values for an organization') && !document.querySelector('#qc-credits-edit') && document.activeElement === document.querySelector('#api-credits-heading')" % text_of('#api-credits'))
    editor = editor_state()
    refreshed()

    # A save refused by something in front of CPA, not for the key: Save
    # stays on, nothing is sent again on its own, and the next press is the
    # one deliberate try, which clears the refusal and reads the view again.
    reads = state['reads']
    state['answers'] = [(403, {'error': 'Forbidden by the proxy'}, {})]
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '263')
    press('#api-credits', 'Save')
    posted(11, 'a save a proxy refused was not sent once')
    check("(t => t.includes('Something in front of CPA refused the save (HTTP 403)') && t.includes('Select Save to try once more.'))(%s) && !document.querySelector('#api-credits button.save').disabled" % text_of('#api-credits .edit-foot'))
    check("(t => t.includes('refused the save (HTTP 403)') && t.includes('Save again to try once more.') && !t.includes('Refresh view'))(%s)" % text_of('#error'))
    # Once the card is cancelled Refresh view is the way to try again, and the
    # banner says so; a card opened again makes its Save the way once more.
    press('#api-credits', 'Cancel')
    check("(t => t.includes('refused the request (HTTP 403)') && t.includes('Select Refresh view to try once more.') && !t.includes('Save again'))(%s) && !document.querySelector('#refresh').disabled" % text_of('#error'))
    press('#api-credits', 'Edit credits and dates')
    check("(t => t.includes('refused the save (HTTP 403)') && t.includes('Save again to try once more.'))(%s) && document.querySelector('#refresh').disabled" % text_of('#error'))
    browser('fill', '#qc-credit-0-monthly', '263')
    ticks(3)
    assert len(state['posts']) == 11 and state['reads'] == reads, 'a refused save was sent again on its own'
    press('#api-credits', 'Save')
    posted(12, 'Save after a proxy refusal did not send once')
    check("!document.querySelector('#api-credits form') && localStorage.getItem('%s') === null" % REFUSED)
    until(lambda: state['reads'] > reads, 'the view was not read again after the save that followed a refusal')
    check("document.querySelector('#error').hidden && document.querySelector('#health').textContent !== 'Session refused'")

    # A lockout met by a save keeps Save off until it ends, then turns it back
    # on by itself, with the draft kept.
    state['answers'] = [(403, {'error': 'IP banned due to too many failed attempts. Try again in 0m2s'}, {})]
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '264')
    press('#api-credits', 'Save')
    posted(13, 'a save met by a lockout was not sent once')
    check("(t => t.includes('until about') && t.includes('Save turns back on then.'))(%s) && document.querySelector('#api-credits button.save').disabled" % text_of('#api-credits .edit-foot'))
    check("(t => t.includes('should be over') && t.includes('Select Save to try once more.'))(%s) && !document.querySelector('#api-credits button.save').disabled && document.querySelector('#qc-credit-0-monthly').value === '264'" % text_of('#api-credits .edit-foot'))
    assert len(state['posts']) == 13, 'a save was sent when the lockout ended'
    press('#api-credits', 'Save')
    posted(14, 'Save after the lockout did not send once')
    check("!document.querySelector('#api-credits form')")
    refreshed()

    # A status read already under way when a card opens, which then gets no
    # answer, hides the view and the card with it. Refresh view stays on, and
    # the card comes back with its draft.
    state['mode'] = 'slowdrop'
    ticks(1)
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '266')
    check("document.querySelector('#content').hidden && !document.querySelector('#refresh').disabled && %s.includes('select Refresh view')" % text_of('#error'))
    state['mode'] = 'editor'
    reads = state['reads']
    browser('click', '#refresh')
    until(lambda: state['reads'] > reads, 'Refresh view did not read the status')
    check("!document.querySelector('#content').hidden && document.querySelector('#qc-credit-0-monthly').value === '266' && document.querySelector('#refresh').disabled")
    press('#api-credits .edit-foot', 'Cancel')
    check("!document.querySelector('#refresh').disabled")

    # A row another device took away: the plugin refuses it by id, and the
    # page drops that change by name, keeps the other, and sends only it next.
    orphan = 'org-7c1e09a4d2b3'
    remove_orphan = 'Remove saved values for ' + orphan
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '267')
    pick_date('#qc-credit-2-refill', '2026-10-16')
    press('#api-credits', remove_orphan)
    state['answers'] = [(409, {'error': 'not_editable', 'id': org_account(org_id(1)), 'ids': [org_account(org_id(1)), orphan]}, {})]
    press('#api-credits', 'Save')
    posted(15, 'a save the plugin refused rows of was not sent once')
    offered = "[...document.querySelectorAll('#api-credits button')].some(b => b.getAttribute('aria-label') === %s)" % json.dumps(remove_orphan)
    check("(t => t.includes('Not saved. alpha and %s can no longer be edited here, so their changes were dropped. Your other changes are kept.') && t.includes('no longer offers this organization'))(%s) && !document.querySelector('#qc-credit-0-monthly') && !%s && %s.includes('Try again')"
          % (orphan, text_of('#api-credits'), offered, text_of('#api-credits button.save')))
    press('#api-credits', 'Try again')
    post = posted(16, 'the save after a refusal was not sent once')
    assert [item['id'] for item in post['body']['items']] == [org_account(org_id(3))], post['body']
    check("!document.querySelector('#api-credits form')")
    # An orphan another device stored again conflicts; marked again, its
    # removal sends the revision it is stored at now.
    press('#api-credits', 'Edit credits and dates')
    press('#api-credits', remove_orphan)
    state['answers'] = [(409, {'error': 'conflict', 'revision': '20', 'conflicts': [orphan], 'current': {orphan: {'revision': '20', 'monthlyUsd': '50', 'renews': '', 'reading': None}}}, {})]
    press('#api-credits', 'Save')
    posted(17, 'a save that conflicted on an orphan was not sent once')
    check("%s.includes('Not saved. Another device saved first.') && %s" % (text_of('#api-credits .edit-foot'), offered))
    press('#api-credits', remove_orphan)
    press('#api-credits', 'Save')
    post = posted(18, 'the orphan removal was not sent again once')
    assert post['body'] == {'kind': 'apiCredits', 'items': [{'id': orphan, 'baseRevision': '20', 'monthlyUsd': None, 'renews': None, 'reading': None}]}, post['body']
    check("!document.querySelector('#api-credits form')")

    # While the organizations file cannot be read, no organization is listed,
    # and every value saved here is shown as kept, never offered for removal.
    held = 'org-0123456789ab'
    editor['credit_state']['api_credits'] = None
    editor['credit_state']['organizations'].update(state='unreadable', revision='')
    editor['editor']['organizations'].update(available=False, reason='organizationsUnreadable', revision='', items=[])
    editor['editor']['held_api_credits'] = [{'id': held, 'monthlyUsd': '40', 'renews': '', 'hasReading': False, 'revision': '9', 'updatedAtEpoch': epoch(now)}]
    refreshed()
    kept = 'Saved values kept while Quota Cache cannot read its organizations file: %s · used again once the file is fixed or a good copy put back' % held
    check("(t => t.includes(%s) && t.includes('No Claude Console organizations are listed: Quota Cache cannot read its organizations file. Organizations can be added above once it can read that file again.'))(%s)"
          % (json.dumps(kept), text_of('#api-credits')))
    check("!document.querySelector('#qc-credits-edit') && ![...document.querySelectorAll('#api-credits button')].some(b => (b.getAttribute('aria-label') || b.textContent).includes(%s))" % json.dumps(held))
    editor = editor_state()

    # A reading's time is judged by the page's rule, 48 hours back to 5
    # minutes ahead, never by the bounds its control was drawn with: a reading
    # taken a couple of minutes after the card opened saves, and so does a row
    # whose reading in use, older than the control's lower bound, is sent back
    # as it was.
    refreshed()
    press('#api-credits', 'Enter Console reading for charlie')
    browser('fill', '#qc-credit-2-amount', '31.80')
    selected = browser('eval', "(e => { const at = new Date(Date.now() + 120000), pad = n => String(n).padStart(2, '0'); e.value = at.getFullYear() + '-' + pad(at.getMonth() + 1) + '-' + pad(at.getDate()) + 'T' + pad(at.getHours()) + ':' + pad(at.getMinutes()); e.dispatchEvent(new Event('input', {bubbles: true})); return new Date(e.value).toISOString().replace('.000Z', 'Z'); })(document.querySelector('#qc-credit-2-at'))")['result']
    check("%s.includes('1 change') && !document.querySelector('#api-credits button.save').disabled" % text_of('#api-credits .edit-foot'))
    press('#api-credits', 'Save')
    post = posted(19, 'a reading taken after the card opened was not sent once')
    assert post['body']['items'][0]['reading']['at'] == selected, post['body']
    assert [(item['id'], item['reading']['remainingUsd']) for item in post['body']['items']] == [(org_account(org_id(3)), '31.80')], post['body']
    check("!document.querySelector('#api-credits form')")
    editor = editor_state()
    old_reading = epoch((now - timedelta(hours=50)).replace(second=25, microsecond=0))
    editor['credit_state']['api_credits']['accounts'][1]['settings']['reading'] = {'remainingUsd': '180.00', 'atEpoch': old_reading, 'enteredAtEpoch': old_reading}
    refreshed()
    press('#api-credits', 'Edit credits and dates')
    press('#api-credits', "Change the Console reading for o'neil & co")
    named_by_text('#api-credits')
    check("document.querySelector('#qc-credit-1-reading-cancel').textContent === 'Keep the saved one'")
    browser('fill', '#qc-credit-1-monthly', '270')
    check("document.querySelector('#qc-credit-1-at').validity.rangeUnderflow && %s.includes('1 change')" % text_of('#api-credits .edit-foot'))
    press('#api-credits', 'Save')
    post = posted(20, 'a row whose reading is older than the time control allows was not sent once')
    assert post['body']['items'] == [{'id': org_account(org_id(2)), 'baseRevision': '12', 'monthlyUsd': '270', 'renews': '2026-09-20',
                                      'reading': {'remainingUsd': '180.00', 'at': iso(datetime.fromtimestamp(old_reading, timezone.utc))}}], post['body']
    check("!document.querySelector('#api-credits form')")
    editor = editor_state()

    # A label is counted in characters, never in the UTF-16 units a browser's
    # maxlength counts: a rename to 39 emoji, 78 units, saves.
    refreshed()
    press('#organizations', 'Edit organizations')
    browser('eval', "(e => { e.focus(); e.value = '\\u{1F600}'.repeat(40); e.dispatchEvent(new Event('input', {bubbles: true})); })(document.querySelector('#qc-org-0-label'))")
    browser('press', 'End')
    browser('press', 'Backspace')
    check("document.querySelector('#qc-org-0-label').value.length === 78 && %s.includes('1 change')" % text_of('#organizations .edit-foot'))
    press('#organizations', 'Save')
    post = posted(21, 'a rename to 39 emoji was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '4', 'ops': [{'op': 'rename', 'id': org_account(org_id(1)), 'label': '\U0001F600' * 39}]}, post['body']
    check("!document.querySelector('#organizations form')")
    editor = editor_state()

    # A rename made against one revision and carried onto a newer status
    # while the card is open still goes out at the revision it was made
    # against, so another device's rename meets a conflict instead of being
    # overwritten, and the dropped rename is named.
    refreshed()
    state['mode'] = 'slowdrop'
    ticks(1)
    press('#organizations', 'Edit organizations')
    browser('fill', '#qc-org-0-label', 'alpha-mine')
    check("document.querySelector('#content').hidden && !document.querySelector('#refresh').disabled")
    theirs = copy.deepcopy(editor['editor']['organizations']['items'])
    theirs[0]['label'] = 'alpha-theirs'
    editor['editor']['organizations'].update(items=theirs, revision='5')
    state['mode'] = 'editor'
    reads = state['reads']
    browser('click', '#refresh')
    until(lambda: state['reads'] > reads, 'Refresh view did not read the status')
    check("!document.querySelector('#content').hidden && document.querySelector('#qc-org-0-label').value === 'alpha-mine'")
    press('#organizations', 'Save')
    post = posted(22, 'a rename carried onto a newer status was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '4', 'ops': [{'op': 'rename', 'id': org_account(org_id(1)), 'label': 'alpha-mine'}]}, post['body']
    check("%s.includes('so your change to alpha was dropped') && document.querySelector('#qc-org-0-label').value === 'alpha-theirs'" % text_of('#organizations'))
    press('#organizations .edit-foot', 'Cancel')
    check("!document.querySelector('#organizations form')")
    editor = editor_state()

    # The renewal card whose only row is a saved date for an account no
    # longer in CPA has nothing to type in: opening it puts focus on that
    # date's Remove.
    editor['editor']['credentials'] = []
    last_date = copy.deepcopy(editor['editor']['renewal_orphans'][0])
    refreshed()
    press('#renewals', 'Set renewal dates')
    check("/^qc-renewal-orphan-\\d+-remove$/.test(document.activeElement.id)")
    # Removing it from the keyboard leaves the card nothing to edit once the
    # status the save asked for arrives, so focus goes to its heading.
    browser('press', 'Enter')
    browser('focus', '#qc-renewals-save')
    browser('press', 'Enter')
    post = posted(23, 'removing the last renewal date was not sent once')
    assert post['body'] == {'kind': 'renewals', 'items': [{'id': last_date['id'], 'baseRevision': last_date['revision'], 'date': None}]}, post['body']
    check("!document.querySelector('#renewals form') && %s.includes('No Claude subscriptions in CPA yet') && document.activeElement === document.querySelector('#renewals-heading')" % text_of('#renewals'))
    editor = editor_state()

    # The first organization saved, from the keyboard: the card puts focus on
    # Add organization, which the status the save asked for replaces with
    # Edit organizations, so focus goes there. Removing the last one does the
    # reverse.
    editor['editor']['organizations'].update(items=[])
    refreshed()
    browser('focus', '#qc-orgs-add')
    browser('press', 'Enter')
    browser('fill', '#qc-org-add-label', 'lima')
    browser('fill', '#qc-org-add-id', org_id(6))
    browser('focus', '#qc-orgs-save')
    browser('press', 'Enter')
    post = posted(24, 'the first organization was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '4', 'ops': [{'op': 'add', 'label': 'lima', 'organizationId': org_id(6)}]}, post['body']
    check("!document.querySelector('#organizations form') && %s.includes('lima') && document.activeElement === document.querySelector('#qc-orgs-edit')" % text_of('#organizations'))
    browser('press', 'Enter')
    press('#organizations', 'Remove lima')
    browser('eval', "document.querySelector('#organizations button.danger').click()")
    browser('focus', '#qc-orgs-save')
    browser('press', 'Enter')
    post = posted(25, 'removing the last organization was not sent once')
    assert post['body'] == {'kind': 'organizations', 'baseRevision': '5', 'ops': [{'op': 'remove', 'id': org_account(org_id(6))}]}, post['body']
    check("!document.querySelector('#organizations form') && %s.includes('No Console organizations yet') && document.activeElement === document.querySelector('#qc-orgs-add')" % text_of('#organizations'))
    editor = editor_state()

    # Organizations listed, none counted and none with a monthly credit: the
    # button reads Set credits and dates, and the orphan line names it.
    credit_doc = editor['credit_state']['api_credits']
    credit_doc['accounts'] = [account(0, 'kilo', org_id(5), 'needsSettings', estimate=False)]
    credit_doc['pool'].update(hasEstimate=False, countedCount=0, accountCount=1)
    refreshed()
    check("(t => t.includes('Saved values for an organization no longer listed under Organizations: org-7c1e09a4d2b3 · clear them under Set credits and dates') && !t.includes('Edit credits and dates'))(%s) && document.querySelector('#qc-credits-edit').textContent === 'Set credits and dates'" % text_of('#api-credits'))
    check("%s === '1 organization · none counted yet: set each one’s monthly credit and refill date'" % text_of('#api-credits .section-head .hint'))
    # One with its credit and date, waiting on the meter: the head says none
    # is counted and leaves why to the row.
    credit_doc['accounts'] = [account(0, 'kilo', org_id(5), 'pending', monthly='200', renews='2026-09-29', estimate=False,
                                      issue='Quota Cache has not saved its API meter yet; counting starts when it next saves.', issues=['meterMissing'])]
    refreshed()
    check("%s === '1 organization · none counted yet' && %s.includes('Quota Cache has not saved its API meter yet')" % (text_of('#api-credits .section-head .hint'), text_of('#api-credits')))
    editor = editor_state()

    # A value Quota Cache refuses at a save is marked on its field as one the
    # page refuses is: a red box, aria-invalid, and the reason read with the
    # field. Typing in it again takes the mark away. A reading's time is
    # judged by CPA's clock, which this device's may not match, so the page
    # cannot always see that refusal coming.
    refreshed()
    def marked_bad(selector, reason):
        described = "(e.getAttribute('aria-describedby') || '').split(' ').map(id => (document.getElementById(id) || {}).textContent || '').join(' ')"
        return "(e => e.getAttribute('aria-invalid') === 'true' && e.parentElement.classList.contains('is-bad') && %s.includes(%s))(document.querySelector(%s))" % (described, json.dumps(reason), json.dumps(selector))
    def unmarked(selector):
        return "(e => e.getAttribute('aria-invalid') !== 'true' && !e.parentElement.classList.contains('is-bad'))(document.querySelector(%s))" % json.dumps(selector)
    state['answers'] = [(400, {'error': 'invalid_monthly_usd', 'id': org_account(org_id(1)), 'field': 'monthlyUsd'}, {})]
    press('#api-credits', 'Edit credits and dates')
    browser('fill', '#qc-credit-0-monthly', '268')
    press('#api-credits', 'Save')
    posted(26, 'a save the plugin refused a monthly credit of was not sent once')
    check("%s.includes('Not saved. Fix the marked field.') && %s" % (text_of('#api-credits .edit-foot'), marked_bad('#qc-credit-0-monthly', 'Enter a dollar amount, like 200 or 260.50.')))
    audit('editor-credits-refused')
    browser('fill', '#qc-credit-0-monthly', '269')
    check(unmarked('#qc-credit-0-monthly'))
    press('#api-credits .edit-foot', 'Cancel')
    state['answers'] = [(400, {'error': 'invalid_reading_time', 'id': org_account(org_id(3)), 'field': 'reading.at'}, {})]
    press('#api-credits', 'Enter Console reading for charlie')
    browser('fill', '#qc-credit-2-amount', '31.80')
    press('#api-credits', 'Save')
    posted(27, 'a save the plugin refused a reading time of was not sent once')
    check("%s && %s" % (marked_bad('#qc-credit-2-at', 'by CPA’s clock'), unmarked('#qc-credit-2-amount')))
    press('#api-credits .edit-foot', 'Cancel')
    state['answers'] = [(400, {'error': 'invalid_date', 'id': '0a1b2c3d4e5f6071', 'field': 'date'}, {})]
    press('#renewals', 'Set renewal dates')
    pick_date('#qc-renewal-1', '2026-11-06')
    press('#renewals', 'Save')
    posted(28, 'a save the plugin refused a renewal date of was not sent once')
    check("%s.includes('Not saved. Fix the marked field.') && %s" % (text_of('#renewals .edit-foot'), marked_bad('#qc-renewal-1', 'Enter a real date between 2000 and 2099.')))
    audit('editor-renewals-refused')
    pick_date('#qc-renewal-1', '2026-11-07')
    check(unmarked('#qc-renewal-1'))
    press('#renewals .edit-foot', 'Cancel')

    # Dark and narrow, while editing.
    refreshed()
    browser('set', 'media', 'dark')
    press('#api-credits', 'Edit credits and dates')
    screenshot('editor-dark.png')
    audit('editor-dark')
    browser('set', 'viewport', '390', '844')
    check('document.documentElement.scrollWidth <= innerWidth')
    screenshot('editor-mobile.png')
    press('#api-credits .edit-foot', 'Cancel')
    assert browser('errors').get('errors', []) == [], 'the page threw'
    assert len(state['posts']) == 28 and all(p['auth'] == 'Bearer synthetic-sidebar-key' and p['type'] == 'application/json' for p in state['posts']), state['posts']
    openai_editor_checks(screenshot, audit)
    google_editor_checks(screenshot, audit)
    cost_report_checks(screenshot, audit)
    deferred_view_checks()

def openai_editor_checks(screenshot, audit):
    """The OpenAI API credit's cards and meter panel, against the editor status."""
    global editor
    editor = editor_state()
    posts = len(state['posts'])
    desktop_editor()
    # Both cards and the meter panel, after Claude's, in OpenAI's words.
    check("!document.querySelector('#openai-organizations').hidden && !document.querySelector('#openai-api-credits').hidden && !document.querySelector('#openai-meter-section').hidden")
    check("(t => t.includes('1 OpenAI API organization') && t.includes('Organization in responses') && t.includes('user-AbCd…UvWx') && t.includes('Seen in traffic') && t.includes('acme-x1wegt·7 requests·last seen') && !t.includes('Console'))(%s)" % text_of('#openai-organizations'))
    check("document.querySelector('#openai-organizations span.org-id').title === %s" % json.dumps(OPENAI_LISTED))
    check("(t => t.includes('OpenAI API credits') && t.includes('$200.00') && t.includes('API Platform reading') && t.includes('OpenAI’s list prices of Nov 18') && t.includes('Quota Glance 0.11.0 or newer shows these figures; Reset Priority does not route on them.') && !t.includes('Console'))(%s)" % text_of('#openai-api-credits'))
    check("(t => t.includes('Records received') && t.includes('140') && t.includes('shutdown') && t.includes('acme-x1wegt') && !t.includes('Foreign') && !t.includes('Unattributed'))(%s)" % text_of('#openai-meter-section'))
    screenshot('openai-rest.png')
    audit('openai-rest')
    # Quota Glance links to either OpenAI card by its fragment.
    check_fragments('openai-organizations', 'openai-api-credits')

    # Add, from Seen in traffic, opens the card with the organization on its
    # add row and focus on its label; the help says where it came from, and
    # the label not yet typed in is not marked to fix.
    press('#openai-organizations', 'Add ' + OPENAI_SEEN)
    check("document.querySelector('#openai-organizations form') && document.querySelector('#qc-oai-org-add-id').value === %s && document.activeElement === document.querySelector('#qc-oai-org-add-label')" % json.dumps(OPENAI_SEEN))
    check("%s.includes('Pick one seen in traffic below, or type it.')" % text_of('#qc-oai-org-add-id-caps'))
    check("document.querySelector('#qc-oai-org-add-label').getAttribute('aria-invalid') !== 'true' && !%s.includes('Enter a label')" % text_of('#qc-oai-org-add-label-caps'))
    # An Organization ID is warned about, never refused.
    browser('fill', '#qc-oai-org-add-label', 'Business')
    browser('fill', '#qc-oai-org-add-id', 'org-AbCdEfGhIjKlMnOpQrStUvWx')
    check("%s.includes('This looks like the Organization ID from API Platform settings.') && !document.querySelector('#openai-organizations button.save').disabled" % text_of('#qc-oai-org-add-id-caps'))
    browser('fill', '#qc-oai-org-add-id', 'acme x1wegt')
    check("%s.includes('Enter the organization as OpenAI’s responses name it') && document.querySelector('#openai-organizations button.save').disabled" % text_of('#qc-oai-org-add-id-caps'))
    press('#openai-organizations', 'Add ' + OPENAI_SEEN)
    check("document.querySelector('#qc-oai-org-add-id').value === %s && document.querySelector('#qc-oai-org-add-label').value === 'Business' && %s.includes('1 change')" % (json.dumps(OPENAI_SEEN), text_of('#openai-organizations .edit-foot')))
    screenshot('openai-organizations.png')
    audit('openai-organizations')
    press('#openai-organizations', 'Save')
    post = posted(posts + 1, 'the OpenAI organizations save was not sent once')
    assert post['body'] == {'kind': 'openaiOrganizations', 'baseRevision': '3', 'ops': [{'op': 'add', 'label': 'Business', 'organizationId': OPENAI_SEEN}]}, post['body']
    check("!document.querySelector('#openai-organizations form') && %s.includes('Saved 1 change. OpenAI API credits below lists them from the next view update.')" % text_of('#openai-organizations'))
    check("(t => t.includes('Business') && t.includes(%s) && !t.includes('Seen in traffic'))(%s)" % (json.dumps(OPENAI_SEEN), text_of('#openai-organizations')))

    # Its monthly credit, saved on the OpenAI API credit card.
    press('#openai-api-credits', 'Edit credits and dates')
    check("document.activeElement === document.querySelector('#qc-oai-credit-0-monthly')")
    # What to enter is said under a row's field while it has no value yet.
    check("(t => t.includes('Pro: $100, $200 or $500 by plan.') && t.includes('The day your ChatGPT subscription renews'))(%s + %s)" % (text_of('#qc-oai-credit-1-monthly-caps'), text_of('#qc-oai-credit-1-refill-caps')))
    check("(t => !t.includes('Pro: $100') && !t.includes('The day your ChatGPT subscription renews'))(%s + %s)" % (text_of('#qc-oai-credit-0-monthly-caps'), text_of('#qc-oai-credit-0-refill-caps')))
    browser('fill', '#qc-oai-credit-1-monthly', '260')
    screenshot('openai-credits.png')
    audit('openai-credits')
    press('#openai-api-credits', 'Save')
    post = posted(posts + 2, 'the OpenAI API credit save was not sent once')
    assert post['body'] == {'kind': 'openaiApiCredits', 'items': [{'id': oai_account(OPENAI_SEEN), 'baseRevision': '', 'monthlyUsd': '260', 'renews': None, 'reading': None}]}, post['body']
    check("!document.querySelector('#openai-api-credits form') && %s.includes('Quota Glance 0.11.0 or newer shows them from its next read of the cache.')" % text_of('#openai-api-credits'))

    # Watching: no OpenAI organization listed and nothing published, so the
    # API credit card waits, and the organizations card offers what the
    # meter file saw.
    editor['openai_credits'] = None
    editor['openai_editor']['organizations'].update(items=[], revision='')
    refreshed()
    check("document.querySelector('#openai-api-credits').hidden && (t => t.includes('No OpenAI API organizations yet. Send a request through the openai-compatibility entry that uses your OpenAI API key') && t.includes('Seen in traffic') && t.includes(%s) && t.includes('but OpenAI does not document it'))(%s)"
          % (json.dumps(OPENAI_SEEN), text_of('#openai-organizations')))
    screenshot('openai-watching.png')
    audit('openai-watching')
    # Nothing seen yet: no meter file.
    del editor['openai_meter']
    refreshed()
    check("document.querySelector('#openai-meter-section').hidden && %s.includes('Nothing seen yet.')" % text_of('#openai-organizations'))
    browser('focus', '#qc-oai-orgs-add')
    browser('press', 'Enter')
    check("document.activeElement === document.querySelector('#qc-oai-org-add-label') && !%s.includes('seen in traffic')" % text_of('#qc-oai-org-add-id-caps'))
    press('#openai-organizations .edit-foot', 'Cancel')
    check("!document.querySelector('#openai-organizations form') && document.activeElement === document.querySelector('#qc-oai-orgs-add')")

    # Dark and narrow.
    editor = editor_state()
    refreshed()
    browser('set', 'media', 'dark')
    screenshot('openai-dark.png')
    audit('openai-dark')
    browser('set', 'viewport', '390', '844')
    check('document.documentElement.scrollWidth <= innerWidth')
    browser('eval', "document.querySelector('#openai-organizations').scrollIntoView()")
    screenshot('openai-mobile.png')
    press('#openai-organizations', 'Add ' + OPENAI_SEEN)
    check('document.documentElement.scrollWidth <= innerWidth')
    screenshot('openai-mobile-edit.png')
    press('#openai-organizations .edit-foot', 'Cancel')
    assert browser('errors').get('errors', []) == [], 'the page threw'
    assert len(state['posts']) == posts + 2 and all(p['auth'] == 'Bearer synthetic-sidebar-key' and p['type'] == 'application/json' for p in state['posts']), state['posts']

def google_editor_checks(screenshot, audit):
    """The Google Cloud credit's cards and meter panel, against the editor status."""
    global editor
    editor = editor_state()
    posts = len(state['posts'])
    ultra, pro, seen = gcb_account(GOOGLE_ULTRA), gcb_account(GOOGLE_PRO), short_key(GOOGLE_SEEN)
    desktop_editor()
    # Both cards and the meter panel, after OpenAI's, in Google's words: each
    # billing account with its keys, the key seen in traffic with Assign, and
    # the stacking credit's left of available.
    check("!document.querySelector('#google-billing-accounts').hidden && !document.querySelector('#google-cloud-credits').hidden && !document.querySelector('#google-meter-section').hidden")
    check("(t => t.includes('2 Cloud Billing accounts · their Google Cloud credit is counted below') && t.includes('Billing account ID') && t.includes(%s) && t.includes(%s) && t.includes('None assigned') && t.includes('Seen in traffic') && t.includes(%s) && !t.includes('Console'))(%s)"
          % (json.dumps(GOOGLE_ULTRA), json.dumps(short_key(GOOGLE_KEY)), json.dumps(seen + '·4 requests·last seen'), text_of('#google-billing-accounts')))
    check("document.querySelector('#google-billing-accounts .seen span.num').title === %s" % json.dumps(GOOGLE_SEEN))
    check("(t => t.includes('≈ $714.55 left of $732.75 available across 1 billing account · next grant Ultra 20x') && t.includes('adds $100.00') && t.includes('Next grant (UTC)') && t.includes('$18.20 of $732.75 available') && t.includes('AI Studio reading') && t.includes('Needs reading') && t.includes('Enter AI Studio reading') && t.includes('Gemini API’s list prices of Dec 24') && !t.includes('Console') && !t.includes('API Platform') && !t.includes('this cycle'))(%s)" % text_of('#google-cloud-credits'))
    check("(t => t.includes('Records received') && t.includes('60') && t.includes('shutdown') && t.includes('Keys not assigned') && t.includes(%s) && t.includes('4 requests') && !t.includes('Foreign') && !t.includes('Unattributed'))(%s)" % (json.dumps(seen), text_of('#google-meter-section')))
    check("document.querySelector('#google-meter-unlinked span.num').title === %s" % json.dumps(GOOGLE_SEEN))
    screenshot('google-rest.png')
    audit('google-rest')
    # Quota Glance links to either Google card by its fragment.
    check_fragments('google-billing-accounts', 'google-cloud-credits')

    # Assign, with two billing accounts listed, opens the card on where the
    # key is assigned, with neither picked; picking Pro sends a credentials op
    # with Pro's whole list.
    press('#google-billing-accounts', 'Assign key ' + seen)
    check("document.querySelector('#google-billing-accounts form') && document.activeElement === document.querySelector('#qc-gcb-org-seen-0-to') && document.activeElement.value === '' && %s.includes('no changes')" % text_of('#google-billing-accounts .edit-foot'))
    browser('select', '#qc-gcb-org-seen-0-to', pro)
    check("document.querySelector('#qc-gcb-org-seen-0-to').value === %s && document.activeElement === document.querySelector('#qc-gcb-org-seen-0-to') && %s.includes('1 change')" % (json.dumps(pro), text_of('#google-billing-accounts .edit-foot')))
    check("(t => t.includes(%s) && t.includes('assigning'))(document.querySelector('#qc-gcb-org-1-label').closest('.org-edit').textContent)" % json.dumps(seen))
    screenshot('google-assign.png')
    audit('google-assign')
    press('#google-billing-accounts', 'Save')
    post = posted(posts + 1, 'the Google billing accounts save was not sent once')
    assert post['body'] == {'kind': 'googleOrganizations', 'baseRevision': '7', 'ops': [{'op': 'credentials', 'id': pro, 'credentials': [GOOGLE_SEEN]}]}, post['body']
    check("!document.querySelector('#google-billing-accounts form') && %s.includes('Saved 1 change. Google Cloud credits below lists them from the next view update.')" % text_of('#google-billing-accounts'))
    check("(t => t.includes('Every key seen in traffic is assigned.') && t.includes(%s))(%s)" % (json.dumps(seen), text_of('#google-billing-accounts')))

    # A key taken off its billing account, and the plugin's two refusals of
    # keys, each said under the keys it was about.
    state['answers'] = [(400, {'error': 'duplicate_credential', 'op': 0, 'field': 'credentials'}, {}),
                        (400, {'error': 'invalid_credentials', 'op': 0, 'field': 'credentials'}, {})]
    press('#google-billing-accounts', 'Edit billing accounts')
    press('#google-billing-accounts', 'Remove key %s from Ultra 20x' % short_key(GOOGLE_KEY))
    check("document.activeElement === document.querySelector('#qc-gcb-org-0-key-0-undo') && document.querySelector('#qc-gcb-org-0-label').closest('.org-edit').textContent.includes('taking off')")
    press('#google-billing-accounts', 'Save')
    post = posted(posts + 2, 'a save the plugin refused a key of was not sent once')
    assert post['body'] == {'kind': 'googleOrganizations', 'baseRevision': '8', 'ops': [{'op': 'credentials', 'id': ultra, 'credentials': []}]}, post['body']
    keys_of_ultra = "document.querySelector('#qc-gcb-org-0-label').closest('.org-edit').querySelector('.keys').textContent"
    check("%s.includes('Not saved. Fix the marked field.') && %s.includes('A key belongs to one billing account at most')" % (text_of('#google-billing-accounts .edit-foot'), keys_of_ultra))
    audit('google-refused')
    press('#google-billing-accounts', 'Try again')
    posted(posts + 3, 'trying again was not sent once')
    check("%s.includes('Quota Cache refused these keys: each must be a CPA auth index of 16 lower-case hex digits')" % keys_of_ultra)
    press('#google-billing-accounts .edit-foot', 'Cancel')
    check("!document.querySelector('#google-billing-accounts form')")

    # A key moved in one save: taken off Ultra 20x and assigned to Pro where
    # it was taken off, which sends Ultra 20x's op before Pro's.
    press('#google-billing-accounts', 'Edit billing accounts')
    press('#google-billing-accounts', 'Remove key %s from Ultra 20x' % short_key(GOOGLE_KEY))
    check("%s.includes(%s)" % (keys_of_ultra, json.dumps('A key saved on no billing account is not counted, and is listed under Seen in traffic again only after its next request through CPA.')))
    browser('select', '#qc-gcb-org-0-key-0-to', pro)
    check("document.querySelector('#qc-gcb-org-0-key-0-to').value === %s && (t => t.includes(%s) && t.includes('assigning'))(document.querySelector('#qc-gcb-org-1-label').closest('.org-edit').textContent) && %s.includes('2 changes') && !%s.includes('Seen in traffic again')"
          % (json.dumps(pro), json.dumps(short_key(GOOGLE_KEY)), text_of('#google-billing-accounts .edit-foot'), keys_of_ultra))
    audit('google-move')
    press('#google-billing-accounts', 'Save')
    post = posted(posts + 4, 'the move was not sent once')
    assert post['body'] == {'kind': 'googleOrganizations', 'baseRevision': '8', 'ops': [{'op': 'credentials', 'id': ultra, 'credentials': []}, {'op': 'credentials', 'id': pro, 'credentials': [GOOGLE_KEY, GOOGLE_SEEN]}]}, post['body']
    check("!document.querySelector('#google-billing-accounts form') && %s.includes('Saved 2 changes. Google Cloud credits below lists them from the next view update.')" % text_of('#google-billing-accounts'))

    # Pro's AI Studio reading, from its row's link, saved on the Google Cloud
    # credits card with the credit and grant date it keeps.
    press('#google-cloud-credits', 'Enter AI Studio reading for Pro')
    check("document.activeElement === document.querySelector('#qc-gcb-credit-1-amount')")
    check("(t => t.includes('Left in AI Studio') && t.includes('From AI Studio → Billing: the promotional credit it says is left.') && t.includes('Grant date, UTC') && !t.includes('Console'))(%s)" % text_of('#google-cloud-credits'))
    browser('fill', '#qc-gcb-credit-1-amount', '9.50')
    screenshot('google-credits.png')
    audit('google-credits')
    press('#google-cloud-credits', 'Save')
    post = posted(posts + 5, 'the Google Cloud credit save was not sent once')
    item = post['body']['items'][0]
    assert post['body']['kind'] == 'googleCloudCredits' and len(post['body']['items']) == 1, post['body']
    assert (item['id'], item['baseRevision'], item['monthlyUsd'], item['renews'], item['reading']['remainingUsd']) == (pro, '3', '10', '2026-08-28', '9.50'), item
    check("!document.querySelector('#google-cloud-credits form') && %s.includes('Quota Glance 0.15.0 or newer shows them from its next read of the cache.')" % text_of('#google-cloud-credits'))
    # What to enter is said under a row's field while it has no value yet.
    editor['google_credits']['api_credits']['accounts'][1]['settings'].update(monthlyUsd='', renews='')
    refreshed()
    press('#google-cloud-credits', 'Edit credits and dates')
    check("(t => t.includes('Ultra 20x $100, Ultra 5x $40, Pro $10.') && t.includes('The monthly anniversary of your first claim, shown in AI Studio Billing'))(%s + %s)" % (text_of('#qc-gcb-credit-1-monthly-caps'), text_of('#qc-gcb-credit-1-refill-caps')))
    check("!%s.includes('Ultra 20x $100')" % text_of('#qc-gcb-credit-0-monthly-caps'))
    press('#google-cloud-credits .edit-foot', 'Cancel')

    # Watching: no billing account listed and nothing published, so the credit
    # card waits, and the key seen is offered for a new billing account,
    # which opens with the key on its add row and nothing marked to fix.
    editor = editor_state()
    editor['google_credits'] = None
    editor['google_editor']['organizations'].update(items=[], revision='')
    refreshed()
    check("document.querySelector('#google-cloud-credits').hidden && (t => t.includes('No Google billing accounts yet. Add the Cloud Billing account') && t.includes('Seen in traffic') && t.includes(%s) && t.includes('Add billing account'))(%s)"
          % (json.dumps(seen), text_of('#google-billing-accounts')))
    screenshot('google-watching.png')
    audit('google-watching')
    press('#google-billing-accounts', 'Add billing account for key ' + seen)
    check("document.querySelector('#google-billing-accounts form') && document.activeElement === document.querySelector('#qc-gcb-org-add-label') && document.querySelector('#qc-gcb-org-add-label').getAttribute('aria-invalid') !== 'true' && document.querySelector('#qc-gcb-org-add-id').getAttribute('aria-invalid') !== 'true'")
    check("(t => t.includes(%s) && t.includes('assigning'))(document.querySelector('#google-billing-accounts .org-add').textContent) && %s.includes('My Billing Accounts')" % (json.dumps(seen), text_of('#qc-gcb-org-add-id-caps')))
    browser('fill', '#qc-gcb-org-add-label', 'Ultra 20x')
    browser('fill', '#qc-gcb-org-add-id', 'billingAccounts/010101-F0FFF0-10XX01')
    check("%s.includes('Enter the billing account ID as the Google Cloud console shows it') && document.querySelector('#google-billing-accounts button.save').disabled" % text_of('#qc-gcb-org-add-id-caps'))
    browser('fill', '#qc-gcb-org-add-id', '010101-f0fff0-10xx01')
    check("%s.includes('Will be saved as 010101-F0FFF0-10XX01') && %s.includes('2 changes')" % (text_of('#qc-gcb-org-add-id-caps'), text_of('#google-billing-accounts .edit-foot')))
    screenshot('google-add.png')
    audit('google-add')
    press('#google-billing-accounts', 'Save')
    post = posted(posts + 6, 'the new billing account was not sent once')
    assert post['body'] == {'kind': 'googleOrganizations', 'baseRevision': '', 'ops': [{'op': 'add', 'label': 'Ultra 20x', 'organizationId': GOOGLE_ULTRA, 'credentials': [GOOGLE_SEEN]}]}, post['body']
    check("!document.querySelector('#google-billing-accounts form') && %s.includes('Saved 2 changes. Google Cloud credits below lists them from the next view update.')" % text_of('#google-billing-accounts'))
    # Nothing seen yet: no meter file.
    del editor['google_meter']
    editor['google_editor']['organizations'].update(items=[], revision='')
    refreshed()
    check("document.querySelector('#google-meter-section').hidden && %s.includes('Nothing seen yet.')" % text_of('#google-billing-accounts'))

    # Dark and narrow.
    editor = editor_state()
    refreshed()
    browser('set', 'media', 'dark')
    screenshot('google-dark.png')
    audit('google-dark')
    browser('set', 'viewport', '390', '844')
    check('document.documentElement.scrollWidth <= innerWidth')
    browser('eval', "document.querySelector('#google-billing-accounts').scrollIntoView()")
    screenshot('google-mobile.png')
    press('#google-billing-accounts', 'Assign key ' + seen)
    check('document.documentElement.scrollWidth <= innerWidth')
    screenshot('google-mobile-edit.png')
    press('#google-billing-accounts .edit-foot', 'Cancel')
    assert browser('errors').get('errors', []) == [], 'the page threw'
    assert len(state['posts']) == posts + 6 and all(p['auth'] == 'Bearer synthetic-sidebar-key' and p['type'] == 'application/json' for p in state['posts']), state['posts']

def cost_report_checks(screenshot, audit):
    """OpenAI's cost report on the OpenAI API meter panel and the OpenAI API credits card."""
    global editor
    editor = editor_state()
    desktop_editor()
    # Unlike weekly observations, openai-costs is dated by quota.observed_at.
    cost_key = 'openai-costs:synthetic-report'
    cost_entry = {'provider': 'openai-costs', 'auth_index': 'synthetic-report', 'observed_at': '0001-01-01T00:00:00Z',
                  'used_percent': 0, 'last_error': '', 'quota': {'schema': 1}}
    fixture['entries'][cost_key] = cost_entry
    browser('select', '#provider', 'openai-costs')
    for minutes, label in ((4, 'Fresh'), (31, 'Stale')):
        cost_entry['quota']['observed_at'] = iso(datetime.now(timezone.utc) - timedelta(minutes=minutes))
        refreshed()
        check("document.querySelectorAll('#accounts tr').length === 1 && document.querySelector('#accounts tr td:last-child .pill').textContent === %s" % json.dumps(label))
    del fixture['entries'][cost_key]
    browser('select', '#provider', 'all')
    refreshed()
    # Without openai-admin-key the OpenAI credit state carries no report.
    check("document.querySelector('#openai-costs').hidden && !%s.includes('cost report')" % text_of('#openai-api-credits'))
    # A report read nine minutes ago, through the day before yesterday, for
    # the listed organization, which covers Pro's last few days.
    doc = editor['openai_credits']['api_credits']
    through = midnight - timedelta(days=1)
    doc['costReport'] = {'fetchedAtEpoch': epoch(now - timedelta(minutes=9)), 'organization': OPENAI_LISTED, 'projects': [], 'throughEpoch': epoch(through),
                         'lastError': '', 'lastAttemptEpoch': epoch(now - timedelta(minutes=9))}
    doc['accounts'][0]['costReport'] = {'fromEpoch': epoch(midnight - timedelta(days=5)), 'throughEpoch': epoch(through), 'spent': 12.34, 'spentText': '$12.34',
                                        'metered': 11.9, 'meteredText': '$11.90', 'matchedBy': 'header'}
    refreshed()
    check("!document.querySelector('#openai-costs').hidden && (t => t.includes('OpenAI’s cost report') && t.includes('Settled through (UTC)' + %s) && t.includes('Organization in the report' + %s) && t.includes('Used forPro (named by the report)') && t.includes('ProjectsThe whole organization') && t.includes('Last errorNone'))(%s)"
          % (json.dumps((through - timedelta(days=1)).strftime('%Y-%m-%d')), json.dumps(OPENAI_LISTED), text_of('#openai-costs')))
    check("%s.includes(' (UTC) from OpenAI’s cost report: $12.34, where the meter had $11.90; metered since')" % text_of('#openai-api-credits'))
    screenshot('cost-report.png')
    audit('cost-report')
    # A failing poll of a report read for two projects that names an
    # organization not listed, with no day settled: no account uses it, and
    # each is told so (costsOtherOrganization), not that the poll fails,
    # since the report is not theirs.
    doc['costReport'].update(organization=OPENAI_SEEN, projects=['proj_smoke', 'proj_other'], throughEpoch=None, lastError='quota fetch failed')
    del doc['accounts'][0]['costReport']
    doc['accounts'][0]['dataIssues'] = ['costsOtherOrganization']
    refreshed()
    check("(t => t.includes('No day settled yet') && t.includes('Organization in the report' + %s) && t.includes('Used forNone: the report names an organization not listed, or none while several are') && t.includes('proj_smoke, proj_other') && t.includes('Last errorquota fetch failed'))(%s)"
          % (json.dumps(OPENAI_SEEN), text_of('#openai-costs')))
    check("!%s.includes('from OpenAI’s cost report')" % text_of('#openai-api-credits'))
    audit('cost-report-failing')
    # The same report naming no organization, with Pro the only one listed:
    # it is Pro's (matched as the only one), and its poll's failure is
    # Pro's (costsFailing), but no day of it is settled, so Pro uses none yet.
    doc['costReport'].update(organization='')
    doc['accounts'][0]['dataIssues'] = ['costsFailing']
    refreshed()
    check("(t => t.includes('Organization in the reportNot named') && t.includes('Used forNot yet: no settled day falls in a listed organization’s window') && !t.includes('No organization'))(%s)" % text_of('#openai-costs'))
    # A key configured whose report was never read: nothing to use yet.
    doc['costReport'].update(fetchedAtEpoch=None, projects=[])
    refreshed()
    check("(t => t.includes('Used forNot yet: no report read yet') && t.includes('ProjectsKnown once a report is read') && t.includes('Last errorquota fetch failed'))(%s)" % text_of('#openai-costs'))
    # The same with no OpenAI traffic seen yet, so no meter file: the report's
    # part stays, and only the meter's own figures are hidden.
    del editor['openai_meter']
    refreshed()
    check("['#openai-meter-section', '#openai-costs'].every(id => !document.querySelector(id).hidden) && ['#openai-meter', '#openai-meter-lists'].every(id => document.querySelector(id).hidden) && %s === 'No meter file yet'" % text_of('#openai-meter-status'))
    audit('cost-report-no-meter')
    assert browser('errors').get('errors', []) == [], 'the page threw'

try:
    if args.serve_only:
        state['mode'] = args.mode
        print('Synthetic sidebar preview: '+origin+'/v0/resource/plugins/quota-cache/status',flush=True)
        print("Sign it in from the browser console: localStorage.setItem('cli-proxy-auth', JSON.stringify({version:0, state:{managementKey:'synthetic-sidebar-key', rememberPassword:true, apiBase:location.origin}}))",flush=True)
        threading.Event().wait()
    browser('--init-script',str(hook),'open',origin+'/v0/resource/plugins/quota-cache/status')
    signed_out = "document.querySelector('#error').textContent.includes('Sign in to CPA') && document.querySelector('#content').hidden"
    check(signed_out)
    ticks(3)
    assert state['reads'] == 0, 'the page asked CPA without a remembered session'
    # None of these is a session the console remembered for this address.
    # 0.1.9 presented most of them, and sent no key at all for the rest, on
    # every 30-second update; CPA counts each refusal toward its lockout.
    for seeds in (
        [stored("{state:{managementKey:'synthetic-sidebar-key'}}")],
        [remembered('synthetic-sidebar-key', extra=', isAuthenticated:false')],
        [stored("{version:0, state:{managementKey:'synthetic-sidebar-key', rememberPassword:false, apiBase:location.origin}}")],
        [remembered('synthetic-sidebar-key', base="'http://elsewhere.invalid:8317'")],
        [remembered('')],
        ["localStorage.setItem('cli-proxy-auth', 'enc::v1::' + btoa('not the console'))"],
        ["localStorage.setItem('cli-proxy-auth', 'enc::v2::' + btoa('not the console'))"],
        [stored("'synthetic-sidebar-key'", 'managementKey'), stored('location.origin', 'apiBase')],
    ):
        load(*seeds)
        check(signed_out)
        ticks(2)
        assert state['reads'] == 0, 'the page presented a key the console did not remember: %s' % seeds
    # A stale remembered key is presented once. After CPA refuses it, neither
    # the timer nor a reload presents it again; Refresh view presents it once.
    load(remembered('stale-sidebar-key'))
    refused = "document.querySelector('#error').textContent.includes('CPA refused the console session') && document.querySelector('#content').hidden"
    check(refused)
    assert state['reads'] == 1
    ticks(5)
    browser('reload')
    check(refused)
    ticks(5)
    assert state['reads'] == 1, 'a refused key was presented again without Refresh view'
    check("JSON.parse(localStorage.getItem('%s')).reason === 'refused'" % REFUSED)
    browser('click','#refresh')
    until(lambda: state['reads'] == 2, 'Refresh view did not try the refused key once')
    check(refused)
    ticks(3)
    assert state['reads'] == 2
    # After a refusal the timer stays stopped even when the console saves a
    # different key; only Refresh view or a reload uses it.
    browser('eval', remembered('synthetic-sidebar-key'))
    ticks(3)
    assert state['reads'] == 2, 'the automatic update resumed after a refusal'
    # A different key replaces the refused one. During a lockout Refresh view is
    # disabled and nothing is sent until it ends.
    state['mode'] = 'banned'
    load(OBFUSCATED)
    locked = "document.querySelector('#error').textContent.includes('until about') && document.querySelector('#refresh').disabled"
    check(locked)
    assert state['reads'] == 3
    browser('eval', "document.querySelector('#refresh').click()")
    ticks(3)
    browser('reload')
    check(locked)
    ticks(3)
    assert state['reads'] == 3, 'the page asked CPA during its lockout'
    browser('eval', "const r = JSON.parse(localStorage.getItem('%s')); r.until = Math.floor(Date.now() / 1000) - 1; localStorage.setItem('%s', JSON.stringify(r))" % (REFUSED, REFUSED))
    state['mode'] = 'populated'
    browser('reload')
    check("document.querySelector('#error').textContent.includes('should be over') && !document.querySelector('#refresh').disabled")
    ticks(3)
    assert state['reads'] == 3
    browser('click','#refresh')
    check("document.querySelectorAll('#accounts tr').length === 3 && document.querySelectorAll('#history tr').length === 3")
    check("localStorage.getItem('%s') === null" % REFUSED)
    check("!document.querySelector('#refresh-round').hidden && document.querySelector('#refresh-round').textContent === 'Refreshing after a banked reset: 2 left'")
    # The line is a live region: an update with the same count keeps its text
    # node, so a screen reader announces the count once.
    browser('eval', "document.querySelector('#refresh-round').firstChild.kept = true")
    before = state['reads']
    ticks(1)
    assert state['reads'] == before+1, 'the automatic update did not run with an accepted session'
    check("!document.querySelector('#refresh').disabled && document.querySelector('#refresh-round').firstChild.kept === true")
    browser('snapshot','-i')
    browser('set','viewport','1280','900')
    browser('screenshot',str(args.artifacts/'light.png'),'--full')
    audit = browser('a11y','--tags','wcag2a,wcag2aa')
    (args.artifacts/'light-a11y.json').write_text(json.dumps(audit,indent=2))
    assert audit.get('violations') == [], audit
    check("document.body.innerText.includes('HTTP 429') && document.body.innerText.includes('backend-api/wham/usage')")
    browser('select','#provider','codex')
    check("document.querySelectorAll('#accounts tr').length === 1 && document.querySelectorAll('#history tr').length === 1")
    browser('click','#accounts summary')
    check("document.querySelector('#accounts').innerText.includes('0.00000000000000000001 credits') && document.querySelector('#accounts').innerText.includes('allowed: false') && document.querySelector('#accounts').innerText.includes('0% used')")
    browser('select','#provider','all')
    for _ in range(3):
        before = len(state['requests'])
        refreshed()
        assert state['requests'][before:] == [('GET', '/v0/management/plugins/quota-cache/status')], state['requests'][before:]
    browser('set','media','dark')
    browser('screenshot',str(args.artifacts/'dark.png'),'--full')
    audit = browser('a11y','--tags','wcag2a,wcag2aa')
    (args.artifacts/'dark-a11y.json').write_text(json.dumps(audit,indent=2))
    assert audit.get('violations') == [], audit
    browser('set','viewport','390','844')
    check('document.documentElement.scrollWidth <= innerWidth')
    browser('screenshot',str(args.artifacts/'mobile.png'),'--full')
    state['mode']='untrusted';browser('click','#refresh')
    check("document.body.innerText.includes('<img src=x') && !window.injected && !document.querySelector('#accounts img')")
    # Claude API credits: named by label, metered rather than polled, and
    # the meter's counts are printed as counted, never priced or added up.
    state['mode']='credits';browser('click','#refresh')
    browser('select','#provider','anthropic-api')
    check("document.querySelectorAll('#accounts tr').length === 1 && document.querySelector('#accounts').innerText.includes('sierra') && document.querySelector('#accounts').innerText.includes('Metered')")
    # The credit item has no next poll, and does not pull the header's next
    # eligible poll forward to now: every polled entry is due twelve minutes
    # or more from now.
    check("[...document.querySelectorAll('#accounts tr')].find(r => r.textContent.includes('sierra')).cells[4].textContent === '—'")
    check("Date.parse(document.querySelector('#next-call time').dateTime) - Date.now() > 5 * 60000")
    check("(t => t.includes('Organization: 00000000-0000-4000-8000-00000000000a') && !t.includes('configured') && t.includes('Low-credit refusals: 1') && t.includes('claude-sonnet-5-5: 3 ok, 1 failed, in 1200, out 800, cache read 50, cache write 10 tokens') && t.includes('claude-haiku-5-5 over_100k: 1 ok, 0 failed, in 150000, out 0, cache read 0, cache write 0 tokens') && !t.includes('9000') && !t.includes('key-'))(document.querySelector('#accounts').textContent)")
    # The meter panel: counters, the gap and the organization no item names.
    check("!document.querySelector('#meter-section').hidden && (t => t.includes('Saved within 30 minutes') && t.includes('Records received') && t.includes('120') && t.includes('Counting') && t.includes('shutdown') && t.includes('00000000-0000-4000-8000-00000000000e') && t.includes('37 requests'))(document.querySelector('#meter-section').textContent)")
    audit = browser('a11y','--tags','wcag2a,wcag2aa')
    assert audit.get('violations') == [], audit
    browser('select','#provider','all')
    state['mode']='empty';browser('click','#refresh')
    check("!document.querySelector('#accounts-empty').hidden && !document.querySelector('#history-empty').hidden && document.querySelector('#meter-section').hidden")
    check("document.querySelector('#refresh-round').hidden")
    state['mode']='unavailable';browser('click','#refresh')
    check("document.querySelector('#content').hidden && document.querySelector('#error').textContent.includes('503')")
    state['mode']='unauthorized';browser('click','#refresh')
    check(refused)
    state['mode']='populated'
    before = state['reads']
    ticks(3)
    assert state['reads'] == before, 'the automatic update resumed after a refusal'
    browser('click','#refresh')
    check("!document.querySelector('#content').hidden && document.querySelector('#error').hidden")
    # A request that gets no status back may still have been refused and
    # counted by CPA, so the timer stops as it does after a refusal. Nothing is
    # remembered, since the key may be fine, and Refresh view asks once more.
    no_answer = "document.querySelector('#error').textContent.includes('stopped updating on its own') && document.querySelector('#content').hidden"
    for mode in ('drop', 'hang'):
        state['mode'] = mode
        before = state['reads']
        ticks(1)
        # The request has ended once the button is back and the view is down.
        check("document.querySelector('#content').hidden && !document.querySelector('#refresh').disabled")
        ticks(5)
        assert state['reads'] == before+1, 'the automatic update presented the key again after a request got no answer (%s)' % mode
        check(no_answer)
        check("localStorage.getItem('%s') === null && sessionStorage.getItem('%s') === null" % (REFUSED, REFUSED))
        state['mode'] = 'populated'
        browser('click','#refresh')
        check("!document.querySelector('#content').hidden && document.querySelector('#error').hidden")
        ticks(1)
        assert state['reads'] == before+3, 'the automatic update did not resume after Refresh view (%s)' % mode
    # Two CPAs behind one origin under different prefixes share this storage.
    # The page for one finds no session of its own while the console is signed
    # in to the other, and must leave that one's refusal record alone.
    page = lambda prefix: origin + prefix + '/v0/resource/plugins/quota-cache/status'
    before = state['reads']
    browser('eval', 'localStorage.removeItem("cli-proxy-auth");' + remembered('stale-prefix-key', base="location.origin + '/a'"))
    browser('open', page('/a'))
    check(refused)
    assert state['reads'] == before+1
    browser('open', page('/b'))
    check(signed_out)
    ticks(3)
    browser('open', page('/a'))
    check(refused)
    ticks(3)
    assert state['reads'] == before+1, "a page for another prefix dropped this one's refusal, and its refused key was presented again"
    check("JSON.parse(localStorage.getItem('%s')).root === location.origin + '/a'" % REFUSED)
    browser('eval', "localStorage.removeItem('%s')" % REFUSED)
    browser('open', page(''))
    # The origin's storage is shared with the console and every other plugin
    # page, so it can be full. A refusal it cannot take is kept in this tab's
    # storage, and a reload still finds it.
    FILL = "(() => { let i = 0; for (const size of [1 << 20, 1 << 10, 1]) { try { for (;;) localStorage.setItem('quota-cache-smoke.filler.' + i++, 'x'.repeat(size)); } catch {} } })()"
    EMPTY = "Object.keys(localStorage).filter(k => k.startsWith('quota-cache-smoke.filler.')).forEach(k => localStorage.removeItem(k))"
    before = state['reads']
    load(remembered('stale-full-key'), FILL)
    check(refused)
    assert state['reads'] == before+1
    browser('reload')
    check(refused)
    ticks(3)
    assert state['reads'] == before+1, 'a reload presented a refused key the page could not remember in localStorage'
    check("localStorage.getItem('%s') === null && JSON.parse(sessionStorage.getItem('%s')).reason === 'refused'" % (REFUSED, REFUSED))
    browser('eval', EMPTY + "; sessionStorage.removeItem('%s')" % REFUSED)
    # A session a console older than v1.27 saved (enc::v1::) still works.
    before = state['reads']
    load(LEGACY_OBFUSCATED)
    check("!document.querySelector('#content').hidden && document.querySelector('#error').hidden")
    assert state['reads'] == before+1, 'the page did not read the status with a pre-v1.27 console session'
    load(OBFUSCATED)
    check("!document.querySelector('#content').hidden && document.querySelector('#error').hidden")
    editor_checks()
    assert state['keyless'] == 0, 'the page sent a management request without a key'
    print('PASS: native sidebar, strict session reading, no keyless requests, refusal and lockout stop with a persistent record (kept per CPA prefix, and in the tab when the origin storage is full), no automatic retry after a request gets no answer, provider filters, Claude API credits, cooldown/history, empty/error states, safe text rendering, light/dark/mobile, cache-only view refresh; editor: organizations, API credits, renewal dates, saves only from a press with the remembered key, no retry after a refusal or a lost answer, conflicts (organizations across a newer status too), fields judged by the page and never blocked by the browser, a field Quota Cache refused marked on the field and read with it, focus on opening every card, keyboard focus never hidden under a pinned foot, caption links kept while focus moves and the window takes focus again, escaped strings; OpenAI API credit: both cards and the meter panel, Seen in traffic with Add, watching with none listed, its two saves; Google Cloud credit: both cards and the meter panel, each billing account with its keys, a key seen in traffic assigned to a listed billing account or a new one, a key taken off, a key moved to another billing account in one save, the plugin\'s two refusals of keys said under them, an AI Studio reading, the stacking credit\'s left of available; OpenAI\'s cost report on the OpenAI API meter panel and credit card, settled, for an organization not listed, and not yet used')
finally:
    if not args.serve_only:
        subprocess.run([binary,'--session',session,'close'],stdout=subprocess.DEVNULL,check=False,timeout=30)
    server.shutdown()
    api.shutdown()
    tmp.cleanup()
