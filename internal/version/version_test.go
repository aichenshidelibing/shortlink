package version

import (
	"os"
	"strings"
	"testing"
)

func TestReleaseVersionMatchesManifest(t *testing.T) {
	data, err := os.ReadFile("../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != Default {
		t.Fatalf("VERSION=%q but backend default=%q", got, Default)
	}
}

func TestDisplayVersionAndLegacyMigration(t *testing.T) {
	t.Cleanup(func() { Set("") })
	for _, value := range []string{"", "BETA2.0-ALPHA", "custom-display"} {
		Set(value)
		want := value
		if value == "" || value == "BETA2.0-ALPHA" {
			want = Default
		}
		if got := Get(); got != want {
			t.Fatalf("Set(%q): got %q want %q", value, got, want)
		}
	}
}
