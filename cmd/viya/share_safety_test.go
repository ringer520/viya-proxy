package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Static sites must not publish a whole OS tree directly.
func TestProtectedRootRejectsSystemTrees(t *testing.T) {
	rejected := []string{
		"/", "/etc", "/etc/", "/home", "/root", "/usr", "/proc", "/sys",
		"/dev", "/boot", "/opt", "/var/lib/viya", "/var/lib/viya/", "/var/log",
	}
	for _, root := range rejected {
		if err := validateProtectedRoot(root); err == nil {
			t.Errorf("expected %q to be rejected", root)
		}
	}
	allowed := []string{"/var/lib/viya/sites/share", "/srv/data", "/mnt/nas-photos"}
	for _, root := range allowed {
		if err := validateProtectedRoot(root); err != nil {
			t.Errorf("expected %q to be allowed, got %v", root, err)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if err := validateProtectedRoot(home); err == nil {
			t.Errorf("expected home directory %q to be rejected", home)
		}
		if err := validateProtectedRoot(filepath.Join(home, "share")); err != nil {
			t.Errorf("expected a sub-directory of home to be allowed, got %v", err)
		}
	}
}

func TestTrafficWindowResolvesPresetsAndDays(t *testing.T) {
	cases := map[string]struct {
		window string
		hours  int
	}{
		"":           {"24h", 24},
		"24h":        {"24h", 24},
		"7d":         {"7d", 24 * 7},
		"30d":        {"30d", 24 * 30},
		"90d":        {"90d", 24 * 90},
		"days=14":    {"days=14", 24 * 14},
		"days=90":    {"days=90", 24 * 90},
		"days=0":     {"24h", 24},
		"days=91":    {"24h", 24},
		"days=abc":   {"24h", 24},
		"last-month": {"24h", 24},
	}
	for query, want := range cases {
		r := httptest.NewRequest("GET", "/api/v1/proxy-hosts/traffic?range="+query, nil)
		window, hours := trafficWindow(r)
		if window != want.window || hours != want.hours {
			t.Errorf("range=%q -> (%q, %d), want (%q, %d)", query, window, hours, want.window, want.hours)
		}
	}
}
