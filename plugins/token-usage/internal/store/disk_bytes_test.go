package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskBytesValidatesFilesBeingSized(t *testing.T) {
	for _, tc := range []string{"wal", "no-journal", "missing-main", "missing-lock", "mode", "directory", "symlink", "hardlink"} {
		t.Run(tc, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "disk-accounting.sqlite")
			store := &Store{cfg: settings(path)}
			write := func(name string) {
				t.Helper()
				if err := os.WriteFile(name, []byte("data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc != "missing-main" {
				write(path)
			}
			if tc != "missing-lock" {
				write(path + ".lock")
			}
			var err error
			switch tc {
			case "wal":
				write(path + "-wal")
				write(path + "-shm")
			case "mode":
				err = os.Chmod(path, 0644)
			case "directory":
				err = os.Mkdir(path+"-shm", 0700)
			case "symlink":
				err = os.Symlink(path, path+"-wal")
			case "hardlink":
				err = os.Link(path, path+"-wal")
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.DiskBytes()
			if tc == "wal" || tc == "no-journal" {
				want := int64(8)
				if tc == "wal" {
					want = 16
				}
				if err != nil || got != want {
					t.Fatalf("size=%d want %d: %v", got, want, err)
				}
			} else if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("unsafe file accepted: %d %v", got, err)
			}
		})
	}
}
