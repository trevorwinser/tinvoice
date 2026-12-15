//go:build unix

package config

import (
	"fmt"
	"os"
	"syscall"
)

// ownershipHint explains who owns dir and who the process runs as, so a
// "not writable" error says which side to fix.
func ownershipHint(dir string) string {
	fi, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("; %s is owned by %d:%d with mode %o, but tinvoice runs as %d:%d",
		dir, st.Uid, st.Gid, fi.Mode().Perm(), os.Getuid(), os.Getgid())
}
