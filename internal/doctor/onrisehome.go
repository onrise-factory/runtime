package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// checkOnriseHome reports whether home exists, is mode 0700 or
// narrower, and (when present) config.yaml and keys/ed25519 are 0600
// or narrower and keys/ is 0700 or narrower. It uses Lstat only and
// never opens or reads any file's contents.
func checkOnriseHome(home string) Check {
	info, err := os.Lstat(home)
	if errors.Is(err, fs.ErrNotExist) {
		return Check{"onrise_home", FAIL, home + " does not exist; fix: run any onrise command once to create it"}
	}
	if err != nil {
		return Check{"onrise_home", FAIL, "cannot stat " + home + ": " + err.Error() + "; fix: run `onrise init` or fix the permissions of its parent directory"}
	}
	if !modeWithin(info.Mode(), 0o700) {
		return Check{"onrise_home", FAIL, fmt.Sprintf("%s has mode %04o, want 0700 or narrower; fix: chmod 0700 %s", home, info.Mode().Perm(), home)}
	}

	for _, p := range []struct {
		rel  string
		want fs.FileMode
	}{
		{"config.yaml", 0o600},
		{"keys", 0o700},
		{"keys/ed25519", 0o600},
	} {
		target := filepath.Join(home, p.rel)
		if info, err := os.Lstat(target); err == nil && !modeWithin(info.Mode(), p.want) {
			return Check{"onrise_home", FAIL, fmt.Sprintf("%s has mode %04o, want %04o or narrower; fix: chmod %04o %s", p.rel, info.Mode().Perm(), p.want, p.want, target)}
		}
	}

	return Check{"onrise_home", OK, home + " mode 0700; config.yaml, keys/ and keys/ed25519 at or under their required modes"}
}

// modeWithin reports whether mode's permission bits are a subset of
// want's: mode is "within" want when it grants no permission bit want
// does not.
func modeWithin(mode fs.FileMode, want fs.FileMode) bool { return mode.Perm()&^want == 0 }
