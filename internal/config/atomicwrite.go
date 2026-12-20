package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// atomicWriteFile writes data to name under dir by creating a uniquely
// named temp file in dir, writing, syncing and chmod'ing it to perm,
// closing it, then renaming it onto name. The temp file lives in dir
// (the same directory as the destination) so the final rename is a
// single same-filesystem syscall: any concurrent reader of name observes
// either the fully-old or the fully-new content, never a partial write.
//
// If beforeRename is non-nil, it runs after the temp file is written,
// synced, chmod'd and closed, but before the rename. A non-nil return
// from it aborts the write: the temp file is removed, name is left
// untouched, and the error is returned wrapped. Production code never
// passes a non-nil beforeRename; it exists only as a test-only seam
// (set via withBeforeRenameHook from a white-box _test.go file in this
// package), mirroring internal/signer/file/keyfile.go's closeHook
// pattern.
//
// Any failure on any path (write, sync, chmod, close, the hook, or the
// rename itself) removes the temp file before returning.
func atomicWriteFile(dir, name string, data []byte, perm fs.FileMode, beforeRename func() error) error {
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return fmt.Errorf("config: create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()

	if werr := writeSyncChmodClose(tmp, tmpPath, data, perm); werr != nil {
		_ = os.Remove(tmpPath)
		return werr
	}

	if beforeRename != nil {
		if herr := beforeRename(); herr != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("config: before-rename hook for %s: %w", filepath.Join(dir, name), herr)
		}
	}

	if rerr := os.Rename(tmpPath, filepath.Join(dir, name)); rerr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("config: rename %s to %s: %w", tmpPath, name, rerr)
	}

	return nil
}

// writeSyncChmodClose writes data to f, syncs it, chmods it to perm,
// then closes it. It does no cleanup of its own; the caller removes the
// temp file on any error this returns.
func writeSyncChmodClose(f *os.File, path string, data []byte, perm fs.FileMode) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: sync %s: %w", path, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: chmod %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("config: close %s: %w", path, err)
	}
	return nil
}
