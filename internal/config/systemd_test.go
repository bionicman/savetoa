package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntradayTimerSkipsOverlappingAndCatchUpActivations(t *testing.T) {
	content := readSystemdUnit(t, "savetoa-intraday@.timer")
	for _, directive := range []string{
		"OnActiveSec=5min", "OnUnitInactiveSec=5min", "RandomizedDelaySec=0",
		"Persistent=false", "Unit=savetoa-intraday@%i.service",
	} {
		if !strings.Contains(content, directive) {
			t.Fatalf("intraday timer is missing %q", directive)
		}
	}
	if strings.Contains(content, "DeferReactivation") {
		t.Fatal("systemd 255 compatible intraday timer uses DeferReactivation")
	}
	calendar := readSystemdUnit(t, "savetoa-intraday-calendar@.timer")
	for _, directive := range []string{"OnCalendar=*:0/5", "DeferReactivation=yes", "Persistent=false"} {
		if !strings.Contains(calendar, directive) {
			t.Fatalf("calendar intraday timer is missing %q", directive)
		}
	}
	service := readSystemdUnit(t, "savetoa@.service")
	if !strings.Contains(service, "OnSuccess=savetoa-prune@%i.service") {
		t.Fatal("ordinary backup service no longer starts its existing prune unit")
	}
	intradayService := readSystemdUnit(t, "savetoa-intraday@.service")
	if strings.Contains(intradayService, "OnSuccess=savetoa-prune@") {
		t.Fatal("intraday backup service starts prune after every check")
	}
}

func TestPruneHasIndependentHourlyTimer(t *testing.T) {
	content := readSystemdUnit(t, "savetoa-prune@.timer")
	for _, directive := range []string{"OnCalendar=hourly", "Unit=savetoa-prune@%i.service"} {
		if !strings.Contains(content, directive) {
			t.Fatalf("prune timer is missing %q", directive)
		}
	}
}

func readSystemdUnit(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "packaging", "systemd", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
