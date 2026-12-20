package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmptyEventsDefaultsPollInterval(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("events:\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load empty events: %v", err)
	}
	got, err := store.PollInterval()
	if err != nil || got != 45*time.Second {
		t.Fatalf("PollInterval = %v, %v; want 45s", got, err)
	}
}

func TestPollIntervalValidation(t *testing.T) {
	for _, tc := range []struct {
		value   string
		want    time.Duration
		invalid bool
	}{
		{"", 45 * time.Second, false}, {"30s", 30 * time.Second, false}, {"60s", 60 * time.Second, false},
		{"29s", 0, true}, {"61s", 0, true}, {"nope", 0, true}, {"12", 0, true}, {"\"\"", 0, true}, {"null", 0, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			dir := t.TempDir()
			if tc.value != "" {
				if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("events:\n  poll_interval: "+tc.value+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store, err := Load(WithHome(dir))
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "events.poll_interval") {
					t.Fatalf("Load error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.PollInterval()
			if err != nil || got != tc.want {
				t.Fatalf("PollInterval = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestPollIntervalSurvivesThemeWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("events:\n  poll_interval: 40s\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTheme(Theme{ID: ThemeOnrise, Mode: ModeDark}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Load(WithHome(dir))
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.PollInterval()
	if err != nil || got != 40*time.Second {
		t.Fatalf("PollInterval after theme write = %v, %v", got, err)
	}
}
