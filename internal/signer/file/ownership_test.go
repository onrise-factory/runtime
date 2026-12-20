//go:build unix

package file_test

import (
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

func TestFileSigner_RefusesWrongOwner_Unix(t *testing.T) {
	home := t.TempDir()
	writeSentinelKey(t, home)

	fakeUID := os.Geteuid() + 1
	check := func(string) (int, bool, error) {
		return fakeUID, true, nil
	}

	_, err := file.New(file.WithHome(home), file.WithOwnerCheck(check))
	if err == nil {
		t.Fatal("New: want error for a key file owned by a different uid, got nil")
	}

	var mismatch *file.OwnerMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("error = %v, want *file.OwnerMismatchError", err)
	}
	if mismatch.UID != fakeUID {
		t.Errorf("UID = %d, want %d", mismatch.UID, fakeUID)
	}

	wantMsg := "signer: key file " + mismatch.Path + " is owned by uid " + strconv.Itoa(fakeUID) + ", not the current user"
	if err.Error() != wantMsg {
		t.Errorf("error = %q, want %q", err.Error(), wantMsg)
	}
}
