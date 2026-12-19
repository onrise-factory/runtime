package static

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// vendorRow holds one parsed row of VENDOR.md's table.
type vendorRow struct {
	path   string
	sha256 string
}

func readVendorRows(t *testing.T) []vendorRow {
	t.Helper()

	data, err := os.ReadFile("VENDOR.md")
	if err != nil {
		t.Fatalf("read VENDOR.md: %v", err)
	}

	var rows []vendorRow
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cols := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		if len(cols) != 5 || cols[0] == "File" || strings.HasPrefix(cols[0], "---") {
			continue
		}
		rows = append(rows, vendorRow{path: cols[0], sha256: cols[4]})
	}
	if len(rows) == 0 {
		t.Fatal("VENDOR.md: no vendored file rows parsed")
	}
	return rows
}

func TestEmbeddedFilesExist(t *testing.T) {
	for _, row := range readVendorRows(t) {
		if _, err := Files.ReadFile(row.path); err != nil {
			t.Errorf("Files.ReadFile(%q): %v", row.path, err)
		}
	}
}

func TestVendorChecksums(t *testing.T) {
	for _, row := range readVendorRows(t) {
		data, err := Files.ReadFile(row.path)
		if err != nil {
			t.Errorf("Files.ReadFile(%q): %v", row.path, err)
			continue
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if got != row.sha256 {
			t.Errorf("%s: VENDOR.md says sha256 %s, embedded file hashes to %s", row.path, row.sha256, got)
		}
	}
}
