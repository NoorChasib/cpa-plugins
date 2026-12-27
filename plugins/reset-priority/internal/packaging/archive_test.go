package packaging

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/internal/plugin"
)

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// writeFixtures creates a fake shared library and license in dir.
func writeFixtures(t *testing.T, dir string, libName string) (libPath, licensePath string) {
	t.Helper()
	libPath = filepath.Join(dir, libName)
	licensePath = filepath.Join(dir, "LICENSE")
	if err := os.WriteFile(libPath, []byte("fake shared library bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(licensePath, []byte("MIT License fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	return libPath, licensePath
}

func TestDeterministicZipNames(t *testing.T) {
	for _, tc := range []struct {
		files     []ArchiveFile
		wantError string
	}{
		{[]ArchiveFile{{Name: "single"}}, ""},
		{[]ArchiveFile{{Name: "z"}, {Name: "a"}, {Name: "z"}}, "duplicate entry"},
		{[]ArchiveFile{{Name: ""}, {Name: ""}}, "bare root filename"},
		{[]ArchiveFile{{Name: "nested/entry"}}, "bare root filename"},
		{[]ArchiveFile{{Name: `nested\entry`}}, "bare root filename"},
	} {
		var buf bytes.Buffer
		err := WriteDeterministicZip(&buf, tc.files)
		if (err == nil) != (tc.wantError == "") || err != nil && !strings.Contains(err.Error(), tc.wantError) {
			t.Errorf("entries %+v: got %v, want %q", tc.files, err, tc.wantError)
		}
	}
}

func buildReleaseMatrix(t *testing.T, out string) (map[string]string, string) {
	t.Helper()
	for _, platform := range ReleasePlatforms {
		ext, err := LibraryExtension(platform.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		libPath, licensePath := writeFixtures(t, t.TempDir(), "built"+ext)
		if _, err := BuildReleaseArchive(out, plugin.PluginID, plugin.PluginVersion, platform.GOOS, platform.GOARCH, libPath, licensePath); err != nil {
			t.Fatalf("BuildReleaseArchive(%s): %v", platform, err)
		}
	}
	sums, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms)
	if err != nil {
		t.Fatalf("VerifyReleaseDir: %v", err)
	}
	combined := filepath.Join(out, "checksums.txt")
	if err := WriteChecksumsFile(combined, sums); err != nil {
		t.Fatalf("WriteChecksumsFile: %v", err)
	}
	return sums, combined
}

func TestBuildReleaseArchiveLayoutAndSidecar(t *testing.T) {
	dir := t.TempDir()
	libPath, licensePath := writeFixtures(t, dir, "built.so")
	out := filepath.Join(dir, "dist")

	artifact, err := BuildReleaseArchive(out, plugin.PluginID, plugin.PluginVersion, "linux", "amd64", libPath, licensePath)
	if err != nil {
		t.Fatalf("BuildReleaseArchive: %v", err)
	}
	wantName := "reset-priority_" + plugin.PluginVersion + "_linux_amd64.zip"
	if artifact.ArchiveName != wantName {
		t.Errorf("archive name = %s, want %s", artifact.ArchiveName, wantName)
	}

	// The archive must satisfy the installer's layout rules and contain
	// exactly the library and LICENSE at the ZIP root.
	raw := readFile(t, artifact.ArchivePath)
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateArchive(reader, plugin.PluginID, "linux"); err != nil {
		t.Errorf("built archive rejected: %v", err)
	}
	names := map[string]bool{}
	for _, f := range reader.File {
		names[f.Name] = true
	}
	if !names["reset-priority.so"] || !names["LICENSE"] || len(names) != 2 {
		t.Errorf("archive entries = %v, want exactly reset-priority.so and LICENSE", names)
	}
	for name, path := range map[string]string{"reset-priority.so": libPath, "LICENSE": licensePath} {
		got, err := fs.ReadFile(reader, name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, readFile(t, path)) {
			t.Errorf("%s payload differs from %s", name, path)
		}
	}

	// Sidecar: bare filename, parseable, matching digest.
	sidecarRaw := readFile(t, artifact.ChecksumPath)
	sums, err := ParseChecksums(string(sidecarRaw))
	if err != nil {
		t.Fatalf("sidecar unparseable: %v", err)
	}
	if sums[artifact.ArchiveName] != artifact.SHA256 {
		t.Errorf("sidecar sum = %s, want %s", sums[artifact.ArchiveName], artifact.SHA256)
	}
}

func TestBuildReleaseArchiveDeterministic(t *testing.T) {
	dir := t.TempDir()
	libPath, licensePath := writeFixtures(t, dir, "built.dylib")

	first, err := BuildReleaseArchive(filepath.Join(dir, "a"), plugin.PluginID, plugin.PluginVersion, "darwin", "arm64", libPath, licensePath)
	if err != nil {
		t.Fatal(err)
	}
	second, err := BuildReleaseArchive(filepath.Join(dir, "b"), plugin.PluginID, plugin.PluginVersion, "darwin", "arm64", libPath, licensePath)
	if err != nil {
		t.Fatal(err)
	}
	rawA := readFile(t, first.ArchivePath)
	rawB := readFile(t, second.ArchivePath)
	if !bytes.Equal(rawA, rawB) {
		t.Errorf("identical inputs produced different archives")
	}
	if first.SHA256 != second.SHA256 {
		t.Errorf("digests differ: %s vs %s", first.SHA256, second.SHA256)
	}
}

func TestVerifyReleaseDirAndCombinedChecksums(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "dist")

	// Build the full five-platform release matrix from fixtures.
	sums, combined := buildReleaseMatrix(t, out)
	if len(sums) != len(ReleasePlatforms) {
		t.Fatalf("verified %d archives, want %d", len(sums), len(ReleasePlatforms))
	}

	// Combined checksums.txt: bare filenames, deterministic, parseable.
	raw := readFile(t, combined)
	parsed, err := ParseChecksums(string(raw))
	if err != nil {
		t.Fatalf("combined checksums unparseable: %v", err)
	}
	if len(parsed) != len(ReleasePlatforms) {
		t.Errorf("combined entries = %d, want %d", len(parsed), len(ReleasePlatforms))
	}
	for name, sum := range sums {
		if parsed[name] != sum {
			t.Errorf("%s: combined sum %s != %s", name, parsed[name], sum)
		}
	}
}

// buildPublishedRelease reproduces the historical five-platform layout
// with a combined ZIP-only manifest and no per-archive sidecars.
func buildPublishedRelease(t *testing.T) (out, checksumsPath string) {
	t.Helper()
	out = filepath.Join(t.TempDir(), "release")
	_, checksumsPath = buildReleaseMatrix(t, out)
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sha256") {
			if err := os.Remove(filepath.Join(out, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out, checksumsPath
}

func TestVerifyPublishedReleaseDir(t *testing.T) {
	out, checksumsPath := buildPublishedRelease(t)

	sums, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath)
	if err != nil {
		t.Fatalf("VerifyPublishedReleaseDir: %v", err)
	}
	if len(sums) != len(ReleasePlatforms) {
		t.Fatalf("verified %d archives, want %d", len(sums), len(ReleasePlatforms))
	}

	// Sidecar-mode verification must still fail on the same directory, since
	// published assets carry no per-archive sidecars.
	if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms); err == nil {
		t.Error("sidecar-mode verification accepted a published-release directory without sidecars")
	}
}

func TestVerifyPublishedReleaseDirFailures(t *testing.T) {
	archive := "reset-priority_" + plugin.PluginVersion + "_linux_amd64.zip"

	omitChecksum := func(t *testing.T) (string, string) {
		t.Helper()
		out, checksumsPath := buildPublishedRelease(t)
		raw := readFile(t, checksumsPath)
		sums, err := ParseChecksums(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		delete(sums, archive)
		if err := WriteChecksumsFile(checksumsPath, sums); err != nil {
			t.Fatal(err)
		}
		return out, checksumsPath
	}

	t.Run("missing checksums file", func(t *testing.T) {
		out, checksumsPath := buildPublishedRelease(t)
		if err := os.Remove(checksumsPath); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil {
			t.Error("missing checksums.txt accepted")
		}
	})

	t.Run("digest mismatch", func(t *testing.T) {
		out, checksumsPath := buildPublishedRelease(t)
		raw := readFile(t, checksumsPath)
		flipped := "0"
		if raw[0] == '0' {
			flipped = "1"
		}
		tampered := flipped + string(raw[1:])
		if err := os.WriteFile(checksumsPath, []byte(tampered), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Errorf("tampered checksums.txt: err = %v, want mismatch", err)
		}
	})

	t.Run("entry for absent archive", func(t *testing.T) {
		out, checksumsPath := buildPublishedRelease(t)
		if err := os.Remove(filepath.Join(out, archive)); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, nil, checksumsPath); err == nil {
			t.Error("checksums.txt entry without a matching archive accepted")
		}
	})

	t.Run("archive without entry", func(t *testing.T) {
		out, checksumsPath := omitChecksum(t)
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "no entry") {
			t.Errorf("archive missing from checksums.txt: err = %v, want no-entry error", err)
		}
	})

	t.Run("non-canonical checksums file", func(t *testing.T) {
		out, checksumsPath := buildPublishedRelease(t)
		raw := readFile(t, checksumsPath)
		upper := strings.ToUpper(string(raw[:64])) + string(raw[64:])
		if err := os.WriteFile(checksumsPath, []byte(upper), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "canonical") {
			t.Errorf("uppercase checksums.txt: err = %v, want canonical-format error", err)
		}
	})

	t.Run("missing required platform", func(t *testing.T) {
		out, checksumsPath := omitChecksum(t)
		if err := os.Remove(filepath.Join(out, archive)); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil {
			t.Error("missing required platform accepted")
		}
	})
}

func TestVerifyReleaseDirFailures(t *testing.T) {
	base := t.TempDir()
	libPath, licensePath := writeFixtures(t, base, "built.so")

	build := func(t *testing.T) string {
		out := filepath.Join(t.TempDir(), "dist")
		if _, err := BuildReleaseArchive(out, plugin.PluginID, plugin.PluginVersion, "linux", "amd64", libPath, licensePath); err != nil {
			t.Fatal(err)
		}
		return out
	}
	linuxAmd64 := []Platform{{GOOS: "linux", GOARCH: "amd64"}}
	archive := "reset-priority_" + plugin.PluginVersion + "_linux_amd64.zip"

	t.Run("missing required platform", func(t *testing.T) {
		out := build(t)
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms); err == nil {
			t.Error("missing platforms accepted")
		}
	})

	t.Run("tampered archive fails checksum", func(t *testing.T) {
		out := build(t)
		path := filepath.Join(out, archive)
		raw := readFile(t, path)
		// Valid ZIP with valid layout but different bytes: rebuild with a
		// different library body, keeping the stale sidecar.
		if err := os.WriteFile(libPath, []byte("different bytes"), 0o755); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(t.TempDir(), "dist")
		if _, err := BuildReleaseArchive(other, plugin.PluginID, plugin.PluginVersion, "linux", "amd64", libPath, licensePath); err != nil {
			t.Fatal(err)
		}
		swapped := readFile(t, filepath.Join(other, archive))
		if bytes.Equal(raw, swapped) {
			t.Fatal("fixture archives unexpectedly identical")
		}
		if err := os.WriteFile(path, swapped, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Errorf("tampered archive: err = %v, want checksum mismatch", err)
		}
	})

	t.Run("missing sidecar", func(t *testing.T) {
		out := build(t)
		if err := os.Remove(filepath.Join(out, archive+".sha256")); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil {
			t.Error("missing sidecar accepted")
		}
	})

	for label, foreign := range map[string]string{
		"foreign id":      "other-plugin_" + plugin.PluginVersion + "_linux_amd64.zip",
		"foreign version": plugin.PluginID + "_9.9.9_linux_amd64.zip",
	} {
		t.Run(label, func(t *testing.T) {
			out := build(t)
			sums, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64)
			if err != nil {
				t.Fatal(err)
			}
			// Keep one valid archive and its matching sidecar. Only one part
			// of the expected filename differs.
			if err := os.Rename(filepath.Join(out, archive), filepath.Join(out, foreign)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(out, archive+".sha256")); err != nil {
				t.Fatal(err)
			}
			if err := WriteChecksumsFile(filepath.Join(out, foreign+".sha256"), map[string]string{foreign: sums[archive]}); err != nil {
				t.Fatal(err)
			}
			_, err = VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64)
			if err == nil || !strings.Contains(err.Error(), `unexpected archive "`+foreign+`"`) {
				t.Errorf("expected rejection of archive name %q, got %v", foreign, err)
			}
		})
	}

	t.Run("platform outside exact matrix", func(t *testing.T) {
		out := build(t)
		darwinLib, darwinLicense := writeFixtures(t, t.TempDir(), "built.dylib")
		if _, err := BuildReleaseArchive(out, plugin.PluginID, plugin.PluginVersion, "darwin", "arm64", darwinLib, darwinLicense); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), "not in the required release matrix") {
			t.Errorf("extra platform archive: err = %v", err)
		}
	})

	t.Run("uppercase sidecar digest", func(t *testing.T) {
		out := build(t)
		path := filepath.Join(out, archive+".sha256")
		raw := readFile(t, path)
		if len(raw) < 64 {
			t.Fatalf("short sidecar: %q", raw)
		}
		copy(raw[:64], strings.ToUpper(string(raw[:64])))
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), "canonical lowercase") {
			t.Errorf("uppercase sidecar: err = %v", err)
		}
	})

	t.Run("sidecar with extra entry", func(t *testing.T) {
		out := build(t)
		path := filepath.Join(out, archive+".sha256")
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := file.WriteString(strings.Repeat("0", 64) + "  foreign.zip\n")
		closeErr := file.Close()
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Errorf("sidecar with extra entry: err = %v", err)
		}
	})

	t.Run("duplicate required platform", func(t *testing.T) {
		out := build(t)
		required := []Platform{{GOOS: "linux", GOARCH: "amd64"}, {GOOS: "linux", GOARCH: "amd64"}}
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, required); err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Errorf("duplicate required platform: err = %v", err)
		}
	})

	t.Run("empty dir", func(t *testing.T) {
		if _, err := VerifyReleaseDir(t.TempDir(), plugin.PluginID, plugin.PluginVersion, nil); err == nil {
			t.Error("empty dir accepted")
		}
	})
}

func TestParsePlatforms(t *testing.T) {
	got, err := ParsePlatforms("linux_amd64, darwin_arm64")
	if err != nil {
		t.Fatalf("ParsePlatforms: %v", err)
	}
	if len(got) != 2 || got[0].String() != "linux_amd64" || got[1].String() != "darwin_arm64" {
		t.Errorf("ParsePlatforms = %v", got)
	}
	for _, bad := range []string{"", "linuxamd64", "linux_", "_amd64"} {
		if _, err := ParsePlatforms(bad); err == nil {
			t.Errorf("ParsePlatforms(%q) accepted", bad)
		}
	}
}
