"""Shared helpers for the disposable CPA smoke tests."""
import gzip
from http.client import HTTPException
import json
import os
import subprocess
import time
import urllib.error
import urllib.request


# A starting or reloading host can refuse connections or return partial data.
# Authentication failures must escape polling immediately, even during startup.
TRANSIENT_ERRORS = (OSError, HTTPException, ValueError, KeyError, TypeError)


def require_assertions():
    """Refuse to emit smoke evidence if Python removed acceptance checks."""
    if not __debug__:
        raise SystemExit('CPA smoke checks require assertions. Run Python without -O or PYTHONOPTIMIZE.')


def check_management_status(status):
    if status in (401, 403):
        raise RuntimeError(f'CPA refused the management key (HTTP {status})')


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def stamp(epoch):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(epoch))


def commit(path, document):
    """Write the way quota-cache does: temporary file, then atomic rename."""
    temporary = path.with_suffix('.tmp')
    temporary.write_text(json.dumps(document))
    os.replace(temporary, path)


def header(headers, name):
    """One response header, by name in any case. Go canonicalises what CPA
    sends (X-CPA-VERSION arrives as X-Cpa-Version), and the response headers
    here are a plain dict."""
    return next((value for key, value in headers.items() if key.lower() == name.lower()), None)


def answer_of(body, headers):
    """A JSON answer, or None when the body is not one."""
    if (header(headers, 'Content-Encoding') or '').lower() == 'gzip':
        body = gzip.decompress(body)
    try:
        return json.loads(body)
    except ValueError:
        return None


def request_for(base, management_key):
    """Bind requests to this container port. Rebind after a restart."""
    def request(path, token=None, management=False, headers=None, timeout=5, method=None, body=None):
        req = urllib.request.Request(base + path, data=body, method=method)
        if management:
            req.add_header('Authorization', 'Bearer ' + management_key)
        elif token:
            req.add_header('Authorization', 'Bearer ' + token)
        for name, value in (headers or {}).items():
            req.add_header(name, value)
        try:
            response = urllib.request.urlopen(req, timeout=timeout)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            if management:
                check_management_status(response.status)
            return response.status, response.read(), dict(response.headers)

    return request
