package components

import (
	"strings"
	"testing"
)

func TestPageHeader_TitleAndDescription(t *testing.T) {
	got := render(t, PageHeader("Runs", "All runs across every repository."))

	if !strings.Contains(got, "<h1") || !strings.Contains(got, ">Runs<") {
		t.Errorf("PageHeader missing title, got: %s", got)
	}
	if !strings.Contains(got, "All runs across every repository.") {
		t.Errorf("PageHeader missing description, got: %s", got)
	}
}

func TestPageHeader_NoDescription(t *testing.T) {
	got := render(t, PageHeader("Runs", ""))

	if strings.Contains(got, "<p") {
		t.Errorf("PageHeader with empty description should render no <p>, got: %s", got)
	}
}
