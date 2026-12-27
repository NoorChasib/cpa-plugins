package packaging

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/auto-baseline/internal/plugin"
)

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	return entries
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
	path := filepath.Join(out, "checksums.txt")
	if err := WriteChecksumsFile(path, sums); err != nil {
		t.Fatalf("WriteChecksumsFile: %v", err)
	}
	return sums, path
}

func TestWriteDeterministicZipRejectsSeparatedDuplicates(t *testing.T) {
	files := []ArchiveFile{{Name: "z"}, {Name: "b"}, {Name: "a"}, {Name: "b"}}
	var buf bytes.Buffer
	if err := WriteDeterministicZip(&buf, files); err == nil || !strings.Contains(err.Error(), `duplicate entry "b"`) {
		t.Fatalf("duplicate diagnostic = %v", err)
	}
	if files[0].Name != "z" {
		t.Fatal("sorted the caller's slice")
	}
}

func TestBuildReleaseArchiveLayoutAndSidecar(t *testing.T) {
	dir := t.TempDir()
	libPath, licensePath := writeFixtures(t, dir, "built.so")
	out := filepath.Join(dir, "dist")

	artifact, err := BuildReleaseArchive(out, plugin.PluginID, plugin.PluginVersion, "linux", "amd64", libPath, licensePath)
	if err != nil {
		t.Fatalf("BuildReleaseArchive: %v", err)
	}
	wantName := "auto-baseline_" + plugin.PluginVersion + "_linux_amd64.zip"
	if artifact.ArchiveName != wantName {
		t.Errorf("archive name = %s, want %s", artifact.ArchiveName, wantName)
	}

	// The archive must satisfy the installer's layout rules and contain
	// exactly the library and LICENSE at the ZIP root.
	raw := mustReadFile(t, artifact.ArchivePath)
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateArchive(reader, plugin.PluginID, "linux"); err != nil {
		t.Errorf("built archive rejected: %v", err)
	}
	want := map[string]string{"auto-baseline.so": libPath, "LICENSE": licensePath}
	if len(reader.File) != len(want) {
		t.Fatalf("archive entries = %d, want %d", len(reader.File), len(want))
	}
	for name, path := range want {
		body, err := fs.ReadFile(reader, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !bytes.Equal(body, mustReadFile(t, path)) {
			t.Errorf("wrong payload for %s", name)
		}
	}

	// Sidecar: bare filename, parseable, matching digest.
	sidecarRaw := mustReadFile(t, artifact.ChecksumPath)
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
	rawA := mustReadFile(t, first.ArchivePath)
	rawB := mustReadFile(t, second.ArchivePath)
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

	sums, combined := buildReleaseMatrix(t, out)
	if len(sums) != 5 || len(sums) != len(ReleasePlatforms) {
		t.Fatalf("verified %d archives for %d listed platforms, want exactly five", len(sums), len(ReleasePlatforms))
	}

	raw := mustReadFile(t, combined)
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

// buildPublishedRelease models the historical ZIP-only release without sidecars.
func buildPublishedRelease(t *testing.T) (out, checksumsPath string) {
	t.Helper()
	out = filepath.Join(t.TempDir(), "release")
	_, checksumsPath = buildReleaseMatrix(t, out)
	entries := mustReadDir(t, out)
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
	archive := "auto-baseline_" + plugin.PluginVersion + "_linux_amd64.zip"

	withoutChecksum := func(t *testing.T) (string, string) {
		t.Helper()
		out, checksumsPath := buildPublishedRelease(t)
		raw := mustReadFile(t, checksumsPath)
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
		raw := mustReadFile(t, checksumsPath)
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
		out, checksumsPath := withoutChecksum(t)
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "no entry") {
			t.Errorf("archive missing from checksums.txt: err = %v, want no-entry error", err)
		}
	})

	t.Run("non-canonical checksums file", func(t *testing.T) {
		out, checksumsPath := buildPublishedRelease(t)
		raw := mustReadFile(t, checksumsPath)
		upper := strings.ToUpper(string(raw[:64])) + string(raw[64:])
		if err := os.WriteFile(checksumsPath, []byte(upper), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "canonical") {
			t.Errorf("uppercase checksums.txt: err = %v, want canonical-format error", err)
		}
	})

	t.Run("missing required platform", func(t *testing.T) {
		out, checksumsPath := withoutChecksum(t)
		if err := os.Remove(filepath.Join(out, archive)); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyPublishedReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms, checksumsPath); err == nil || !strings.Contains(err.Error(), "required platform linux_amd64 has no archive") {
			t.Errorf("missing required platform: %v", err)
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
	archive := "auto-baseline_" + plugin.PluginVersion + "_linux_amd64.zip"

	t.Run("missing required platform", func(t *testing.T) {
		out := build(t)
		if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, ReleasePlatforms); err == nil {
			t.Error("missing platforms accepted")
		}
	})

	t.Run("tampered archive fails checksum", func(t *testing.T) {
		out := build(t)
		path := filepath.Join(out, archive)
		raw := mustReadFile(t, path)
		// Valid ZIP with valid layout but different bytes: rebuild with a
		// different library body, keeping the stale sidecar.
		if err := os.WriteFile(libPath, []byte("different bytes"), 0o755); err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(t.TempDir(), "dist")
		if _, err := BuildReleaseArchive(other, plugin.PluginID, plugin.PluginVersion, "linux", "amd64", libPath, licensePath); err != nil {
			t.Fatal(err)
		}
		swapped := mustReadFile(t, filepath.Join(other, archive))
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

	for label, name := range map[string]string{
		"wrong plugin":  "other-plugin_" + plugin.PluginVersion + "_linux_amd64.zip",
		"wrong version": "auto-baseline_9.9.9_linux_amd64.zip",
	} {
		t.Run(label, func(t *testing.T) {
			out := build(t)
			// Keep the only ZIP valid and give it a matching sidecar. The
			// rejected name must be the only reason verification fails.
			oldPath, newPath := filepath.Join(out, archive), filepath.Join(out, name)
			if err := os.Rename(oldPath, newPath); err != nil {
				t.Fatal(err)
			}
			sidecar := bytes.Replace(mustReadFile(t, oldPath+".sha256"), []byte(archive), []byte(name), 1)
			if err := os.Remove(oldPath + ".sha256"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(newPath+".sha256", sidecar, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), `unexpected archive "`+name+`"`) {
				t.Errorf("expected name rejection for %s, got %v", name, err)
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
		raw := mustReadFile(t, path)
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

	for _, tc := range []struct {
		name, want string
		change     func([]byte) []byte
	}{
		{"duplicate sidecar line", "canonical lowercase", func(b []byte) []byte { return append(b, b...) }},
		{"foreign sidecar name", "no entry for bare filename", func(b []byte) []byte { return bytes.Replace(b, []byte(archive), []byte("foreign.zip"), 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := build(t)
			path := filepath.Join(out, archive+".sha256")
			raw := tc.change(mustReadFile(t, path))
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyReleaseDir(out, plugin.PluginID, plugin.PluginVersion, linuxAmd64); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("wanted %q, got %v", tc.want, err)
			}
		})
	}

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
