//go:build unix

package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestPrepareDataDirNotWritableNamesOwner(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	err := Config{DataDir: dir}.PrepareDataDir()
	if err == nil {
		t.Fatal("expected a not-writable error")
	}
	want := fmt.Sprintf("tinvoice runs as %d:%d", os.Getuid(), os.Getgid())
	for _, s := range []string{"not writable", "owned by", "mode 500", want} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not mention %q", err, s)
		}
	}
}
