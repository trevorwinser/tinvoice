// Package backup writes a zip of everything tinvoice keeps (PRD B2,
// design §11): a consistent copy of the database plus the uploads and
// PDFs. Unzipped into an empty data directory, it is a working install.
package backup

import (
	"archive/zip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// DBName is the database's name inside the zip, as in the data directory.
const DBName = "tinvoice.db"

// Options say what to put in the zip.
type Options struct {
	DB      *sql.DB           // runs VACUUM INTO
	TempDir string            // where the database copy is made; on the data volume, so there's room
	Dirs    map[string]string // zip folder → directory on disk, e.g. "uploads" → /data/uploads
	Now     time.Time         // file times in the zip
}

// Write streams the backup zip to w. The database copy is made with
// VACUUM INTO, which is safe while the app runs, and deleted afterwards.
// Missing directories are skipped.
func Write(ctx context.Context, w io.Writer, o Options) (err error) {
	tmp, err := os.MkdirTemp(o.TempDir, ".backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dbCopy := filepath.Join(tmp, DBName)
	if _, err := o.DB.ExecContext(ctx, "VACUUM INTO ?", dbCopy); err != nil {
		return fmt.Errorf("copying the database: %w", err)
	}

	zw := zip.NewWriter(w)
	defer func() {
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
	}()
	if err := addFile(zw, DBName, dbCopy, o.Now); err != nil {
		return err
	}
	for _, name := range sortedKeys(o.Dirs) {
		if err := addDir(ctx, zw, name, o.Dirs[name]); err != nil {
			return err
		}
	}
	return nil
}

func addFile(zw *zip.Writer, name, path string, mod time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: mod}
	dst, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, f)
	return err
}

func addDir(ctx context.Context, zw *zip.Writer, name, dir string) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil // folders are implied; links and the like are skipped
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return addFile(zw, name+"/"+filepath.ToSlash(rel), path, info.ModTime())
	})
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
