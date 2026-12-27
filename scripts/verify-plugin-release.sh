#!/usr/bin/env bash
set -euo pipefail
plugin=${1:?plugin required}
case "$plugin" in
  quota-cache|quota-glance|account-health-pushover|reset-priority|auto-baseline|token-usage|codex-catalog-filter|chat-archive) ;;
  *) echo 'Unknown plugin' >&2; exit 1 ;;
esac
cd "$(dirname "$0")/../plugins/$plugin"
case "$plugin" in
  quota-cache)
    make ci
    bash ../../scripts/verify-quota-sidebar.sh
    ;;
  quota-glance)
    # `ci` rebuilds the dashboard bundle and fails if the committed copy is
    # stale, so the library about to be packaged embeds the current page.
    make ci smoke
    ;;
  account-health-pushover)
    make ci c-shared package-current checksums verify-release
    CPA_SMOKE_REQUIRE_DOCKER=1 make smoke
    ;;
  reset-priority|auto-baseline)
    make fmt-check vet lint test race build
    # Exercise Reset Priority's router in the pinned CPA image before packaging.
    if [[ "$plugin" == reset-priority ]]; then
      make smoke
    fi
    make package GLIBC_ENFORCE=0
    make check-release
    bash -n scripts/smoke-test.sh
    ;;
  token-usage|chat-archive)
    go_version=$(go env GOVERSION)
    test "$go_version" = go1.27.1
    bash scripts/browser/install-node.sh "${RUNNER_TEMP:?}/$plugin-node"
    export PATH="$RUNNER_TEMP/$plugin-node/bin:$PATH"
    export AGENT_BROWSER_ARGS=--no-sandbox
    make browser-tools ci browser
    smoke_log="$RUNNER_TEMP/native-smoke.log"
    if [[ "$plugin" == chat-archive ]]; then
      smoke_log="$RUNNER_TEMP/chat-archive-smoke.log"
    fi
    make smoke | tee "$smoke_log"
    CPA_SMOKE_WORK=$(python3 - "$smoke_log" "$plugin" <<'PYTHON'
import re
import sys
from pathlib import Path
matches = re.findall(r'^Pinned CPA source/build/runtime artifacts: (.*)$', Path(sys.argv[1]).read_text(), re.M)
expected = rf'/tmp/{re.escape(sys.argv[2])}-smoke\.[A-Za-z0-9]+'
if len(matches) != 1 or not re.fullmatch(expected, matches[0]):
    raise SystemExit('expected exactly one native smoke work directory')
print(matches[0])
PYTHON
    )
    cp "$CPA_SMOKE_WORK/$plugin-production.so" "dist/$plugin.so"
    if [[ "$plugin" == chat-archive ]]; then
      python3 scripts/release.py validate-library --library dist/chat-archive.so
      make fuse-smoke
    fi
    docker pull --platform linux/amd64 python@sha256:9d2e5553305c7c7b0097999bb17187c69b921ccd6bc9d40e4bb5ebe652c00285
    make store-smoke CPA_SMOKE_WORK="$CPA_SMOKE_WORK"
    make package-tested checksums verify-release
    cmp "$CPA_SMOKE_WORK/$plugin-production.so" "dist/$plugin.so"
    (cd dist && sha256sum -c checksums.txt)
    python3 scripts/verify-cpa-package.py --cpa-source "$CPA_SMOKE_WORK/source"
    if [[ "$plugin" == chat-archive ]]; then
      python3 scripts/native/release_evidence.py --library dist/chat-archive.so --output ../../dist/chat-archive-evidence.json
    fi
    ;;
  codex-catalog-filter)
    # Serving the catalog is verified in pinned v8.0.4; the suite run that
    # follows covers coexistence in the same pinned v8.0.4.
    docker pull --platform linux/amd64 eceasy/cli-proxy-api@sha256:72205ea2dff7e3e3ef23b03de4e17b169ff7449c02b12f2924a3d4d3eee68b7d
    make ci smoke
    ;;
esac
