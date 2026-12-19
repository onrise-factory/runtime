package components

import (
	"strings"
	"testing"
)

func TestDataTable_RendersColumnsAndRows(t *testing.T) {
	columns := []string{"Issue", "State", "Factory"}
	rows := [][]string{
		{"#61", "running", "onrise"},
		{"#62", "queued", "onrise"},
	}

	got := render(t, DataTable(columns, rows))

	if !strings.Contains(got, `class="data-table"`) {
		t.Fatalf("DataTable: missing data-table class, got: %s", got)
	}

	for _, col := range columns {
		if !strings.Contains(got, "<th>"+col+"</th>") {
			t.Errorf("DataTable: missing column header %q, got: %s", col, got)
		}
	}

	if strings.Count(got, "<tr>") != len(rows)+1 {
		t.Errorf("DataTable: expected %d <tr> (1 header + %d body rows), got %d, full: %s", len(rows)+1, len(rows), strings.Count(got, "<tr>"), got)
	}

	for _, row := range rows {
		for _, cell := range row {
			wantTD := `<td tabindex="0" title="` + cell + `">`
			if !strings.Contains(got, wantTD) {
				t.Errorf("DataTable: missing cell %q with tabindex/title, got: %s", cell, got)
			}
			wantSpan := `<span class="cell-text">` + cell + `</span>`
			if !strings.Contains(got, wantSpan) {
				t.Errorf("DataTable: missing cell-text span for %q, got: %s", cell, got)
			}
		}
	}
}
