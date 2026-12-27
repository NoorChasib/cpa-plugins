// Command packager builds and checks local Auto Baseline ZIPs and sidecars.
// Use the native platform and compiled version. On Linux, run from the module:
//
//	make build
//	go run ./tools/packager -lib auto-baseline.so -out dist
//	go run ./tools/packager -verify -out dist -require "$(go env GOOS)_$(go env GOARCH)"
//
// The historical five-platform workflow used -combine and -checksums with a
// ZIP-only manifest. Those modes still validate matching-version fixtures.
// Current Linux amd64 releases also checksum catalog-entry.json and
// verification.json. See verify_bundle in the root scripts/publish_plugin.py
// for the complete bundle contract.
package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/packaging"
	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/plugin"
)

func main() {
	var (
		verify    = flag.Bool("verify", false, "verify archives in -out instead of building one")
		lib       = flag.String("lib", "", "build: path to the natively built shared library")
		license   = flag.String("license", "LICENSE", "build: path to the LICENSE file included in the archive")
		version   = flag.String("version", plugin.PluginVersion, "release version without leading v; must match the compiled-in plugin version")
		goos      = flag.String("goos", runtime.GOOS, "build: target GOOS (native only; no cross-builds)")
		goarch    = flag.String("goarch", runtime.GOARCH, "build: target GOARCH (native only; no cross-builds)")
		out       = flag.String("out", "dist", "output/verify directory")
		require   = flag.String("require", "", "verify: comma-separated goos_goarch platforms that must all be present")
		combine   = flag.String("combine", "", "verify: write the combined bare-filename checksums.txt to this path")
		checksums = flag.String("checksums", "", "verify: verify downloaded published assets (no per-ZIP .sha256 sidecars) against this combined checksums.txt")
	)
	flag.Parse()

	if err := run(*verify, *lib, *license, *version, *goos, *goarch, *out, *require, *combine, *checksums); err != nil {
		fmt.Fprintln(os.Stderr, "packager:", err)
		os.Exit(1)
	}
}

func run(verify bool, lib, license, version, goos, goarch, out, require, combine, checksums string) error {
	if version != plugin.PluginVersion {
		return fmt.Errorf("version %q does not match compiled-in plugin version %q; bump PluginVersion in internal/plugin/runtime.go before tagging", version, plugin.PluginVersion)
	}
	if verify {
		return runVerify(version, out, require, combine, checksums)
	}
	if checksums != "" {
		return fmt.Errorf("-checksums is only valid with -verify")
	}
	return runBuild(lib, license, version, goos, goarch, out)
}

func runBuild(lib, license, version, goos, goarch, out string) error {
	if lib == "" {
		return fmt.Errorf("-lib is required in build mode")
	}
	artifact, err := packaging.BuildReleaseArchive(out, plugin.PluginID, version, goos, goarch, lib, license)
	if err != nil {
		return err
	}
	fmt.Printf("packaged %s\n", artifact.ArchivePath)
	fmt.Printf("  sha256  %s\n", artifact.SHA256)
	fmt.Printf("  sidecar %s\n", artifact.ChecksumPath)
	return nil
}

func runVerify(version, out, require, combine, checksums string) error {
	if checksums != "" && combine != "" {
		return fmt.Errorf("-checksums and -combine are mutually exclusive: published assets are verified against an existing checksums.txt, not used to write one")
	}
	var required []packaging.Platform
	if require != "" {
		parsed, err := packaging.ParsePlatforms(require)
		if err != nil {
			return err
		}
		required = parsed
	}
	var sums map[string]string
	var err error
	if checksums != "" {
		sums, err = packaging.VerifyPublishedReleaseDir(out, plugin.PluginID, version, required, checksums)
	} else {
		sums, err = packaging.VerifyReleaseDir(out, plugin.PluginID, version, required)
	}
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(sums)) {
		fmt.Printf("verified %s  %s\n", sums[name], name)
	}
	if combine != "" {
		if err := packaging.WriteChecksumsFile(combine, sums); err != nil {
			return err
		}
		fmt.Printf("wrote %s (%d entries)\n", filepath.ToSlash(combine), len(sums))
	}
	fmt.Printf("release verification passed: %d archive(s)\n", len(sums))
	return nil
}
