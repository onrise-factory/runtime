package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSRTAllowedDomains_DefaultAndValidation(t *testing.T) {
	home := t.TempDir()
	store, err := Load(WithHome(home))
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.SRTAllowedDomains()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"api.anthropic.com", "platform.claude.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default = %v, want %v", got, want)
	}
	cases := []struct {
		yaml string
		want []string
		bad  bool
	}{
		{"executor:\n  srt:\n    allowedDomains: []\n", []string{}, false},
		{"executor:\n  srt:\n    allowedDomains: [api.example.com, '*.example.com']\n", []string{"api.example.com", "*.example.com"}, false},
		{"executor:\n  srt:\n    allowedDomains: [localhost]\n", nil, true},
		{"executor:\n  srt:\n    allowedDomains: ['*.localhost']\n", nil, true},
		{"executor:\n  srt:\n    allowedDomains: [127.0.0.1]\n", nil, true},
		{"executor:\n  srt:\n    allowedDomains: ['[::1]:8080']\n", nil, true},
		{"executor:\n  srt:\n    allowedDomains: ['*']\n", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.yaml, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(tc.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := store.SRTAllowedDomains()
			if tc.bad {
				if err == nil {
					t.Fatalf("accepted unsafe domains: %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
