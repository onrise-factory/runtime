package gallery

import "testing"

func TestChromeExecPath_PrefersCHROME_BIN(t *testing.T) {
	t.Setenv("CHROME_BIN", "/usr/bin/google-chrome")
	if got := chromeExecPath(); got != "/usr/bin/google-chrome" {
		t.Errorf("chromeExecPath() = %q, want %q", got, "/usr/bin/google-chrome")
	}
}

func TestChromeExecPath_EmptyWhenUnset(t *testing.T) {
	t.Setenv("CHROME_BIN", "")
	if got := chromeExecPath(); got != "" {
		t.Errorf("chromeExecPath() = %q, want empty so chromedp falls back to its own lookup", got)
	}
}
