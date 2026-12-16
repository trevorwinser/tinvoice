// Package fsutil holds small file helpers shared by the store and web layers.
package fsutil

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes b to path through a temp file in the same
// directory, synced and then renamed into place, so a reader never sees a
// partial file and a crash leaves either the old file or the new one.
func WriteFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
