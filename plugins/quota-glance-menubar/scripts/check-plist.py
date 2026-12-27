#!/usr/bin/env python3
"""Validate bundle metadata even on hosts without Apple's build tools."""
import base64
import pathlib
import plistlib

root = pathlib.Path(__file__).resolve().parent.parent
with (root / "Resources/Info.plist").open("rb") as source:
    info = plistlib.load(source)

expected = {
    "CFBundleExecutable": "QuotaGlance",
    "CFBundleIdentifier": "com.noorchasib.quota-glance-menubar",
    "LSUIElement": True,
    "LSMinimumSystemVersion": "13.0",
    "SUFeedURL": "https://raw.githubusercontent.com/NoorChasib/cpa-plugins/quota-glance-updates/appcast.xml",
    "SUVerifyUpdateBeforeExtraction": True,
    "SURequireSignedFeed": True,
    "SUEnableAutomaticChecks": True,
    "SUAutomaticallyUpdate": False,
}
for key, value in expected.items():
    if type(info.get(key)) is not type(value) or info[key] != value:
        raise SystemExit(f"Invalid Info.plist value for {key}")

transport = info["NSAppTransportSecurity"]
if transport.get("NSAllowsArbitraryLoadsInWebContent") is not True or "NSAllowsArbitraryLoads" in transport:
    raise SystemExit("Invalid Info.plist transport policy")
if len(base64.b64decode(info["SUPublicEDKey"], validate=True)) != 32:
    raise SystemExit("Invalid Info.plist update public key")
print("Bundle metadata is valid.")
