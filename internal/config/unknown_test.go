package config

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

func TestUnknownSettings(t *testing.T) {
	t.Setenv("SUTRA_DATABASE_URL", "dbname=sutra")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, want string }{
		{"SUTRA_STICKEY", "SUTRA_STICKEY is not a known setting and has no effect. Did you mean SUTRA_STICKY?"},
		{"SUTRA_GSC_BUCKET", "SUTRA_GSC_BUCKET is not a known setting and has no effect. Did you mean SUTRA_GCS_BUCKET?"},
		{"SUTRA_PAYLOAD_GC_INTERVALL", "SUTRA_PAYLOAD_GC_INTERVALL is not a known setting and has no effect. Did you mean SUTRA_PAYLOAD_GC_INTERVAL?"},
		{"SUTRA_SOMETHING_ELSE", "SUTRA_SOMETHING_ELSE is not a known setting and has no effect."},
		// Real settings, read through each kind of helper.
		{"SUTRA_STICKY", ""},
		{"SUTRA_GCS_BUCKET", ""},
		{"SUTRA_DB_MAX_CONNS", ""},
		{"SUTRA_PAYLOAD_MAX", ""},
		{"SUTRA_POLL_TIMEOUT", ""},
		{"SUTRA_LOOP_FATAL_EXIT", ""},
		// Kubernetes adds these for Services called "sutra" and "sutra-postgres".
		{"SUTRA_SERVICE_HOST", ""},
		{"SUTRA_SERVICE_PORT", ""},
		{"SUTRA_SERVICE_PORT_HTTP", ""},
		{"SUTRA_PORT", ""},
		{"SUTRA_PORT_7233_TCP", ""},
		{"SUTRA_PORT_7233_TCP_ADDR", ""},
		{"SUTRA_POSTGRES_SERVICE_HOST", ""},
		{"SUTRA_POSTGRES_PORT_5432_TCP_PROTO", ""},
		// Compose, clients, tests and unrelated programs.
		{"SUTRA_IMAGE", ""},
		{"SUTRA_URL", ""},
		{"SUTRA_API_KEY", ""},
		{"SUTRA_MCP_API_KEY", ""},
		{"SUTRA_TEST_FAULT", ""},
		{"PATH", ""},
		{"MY_SUTRA_STICKEY", ""},
	} {
		var want []string
		if tc.want != "" {
			want = []string{tc.want}
		}
		if got := UnknownSettings([]string{tc.name}); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, want)
		}
	}
	got := UnknownSettings([]string{"SUTRA_STICKEY", "HOME", "SUTRA_AUHT"})
	if len(got) != 2 || got[0] >= got[1] {
		t.Errorf("want one sorted warning per unknown name, got %q", got)
	}
}

// Nothing we ship may cause a warning.
func TestShippedNamesAreKnown(t *testing.T) {
	t.Setenv("SUTRA_DATABASE_URL", "dbname=sutra")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`\bSUTRA_[A-Z0-9_]*[A-Z0-9]\b`)
	for _, file := range []string{"../../.env.example", "../../compose.yaml"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		names := name.FindAllString(string(text), -1)
		if len(names) == 0 {
			t.Errorf("%s: no names found", file)
		}
		if got := UnknownSettings(names); len(got) != 0 {
			t.Errorf("%s: %q", file, got)
		}
	}
}
