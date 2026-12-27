#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ "$(uname -s)" != Darwin ]]; then
    echo 'Installing the app requires macOS.' >&2
    exit 1
fi
if pgrep -x QuotaGlance >/dev/null; then
    echo 'Quit Quota Glance from its menu bar menu, then run make install again.' >&2
    exit 1
fi
install_dir="${INSTALL_DIR:-$HOME/Applications}"
mkdir -p "$install_dir"
stage="$(mktemp -d "$install_dir/.quota-glance-install.XXXXXX")"
backup="$stage/previous.app"
installed=0
cleanup() {
    if [[ $installed == 0 && ( -e "$backup" || -L "$backup" ) ]]; then
        echo "Could not restore Quota Glance. The previous app is saved at $backup" >&2
    else
        rm -rf "$stage"
    fi
}
trap cleanup EXIT
destination="$install_dir/Quota Glance.app"
ditto 'dist/Quota Glance.app' "$stage/Quota Glance.app"
codesign --verify --strict "$stage/Quota Glance.app"
# Replacing the whole bundle prevents removed resources surviving an upgrade.
if [[ -e "$destination" ]]; then
    mv "$destination" "$backup"
fi
if ! mv "$stage/Quota Glance.app" "$destination"; then
    if [[ -e "$backup" && ! -e "$destination" && ! -L "$destination" ]]; then
        mv "$backup" "$destination"
    fi
    exit 1
fi
installed=1
open "$destination"
echo "Installed $install_dir/Quota Glance.app"
