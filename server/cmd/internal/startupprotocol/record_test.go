package startupprotocol_test

import (
	"strings"
	"testing"

	"qingqiu-world-server/cmd/internal/startupprotocol"
)

func TestWriteStartupRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record startupprotocol.Record
		want   string
	}{
		{"ready", startupprotocol.Ready(), `{"code":"ready"}`},
		{"failure", startupprotocol.Failure(startupprotocol.PortConflict, "address in use"),
			`{"code":"port_conflict","diagnostic":"address in use"}`},
		{"optional param", startupprotocol.UpgradeSymbolicLink("first line\nsecond line",
			startupprotocol.UpgradeSymbolicLinkParams{Path: "/data/aos"}),
			`{"code":"upgrade_symbolic_link","diagnostic":"first line\nsecond line","params":{"path":"/data/aos"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output strings.Builder
			if err := startupprotocol.Write(&output, tc.record); err != nil {
				t.Fatal(err)
			}
			if got, want := output.String(), "QINGQIU_STARTUP "+tc.want+"\n"; got != want {
				t.Fatalf("startup line = %q, want %q", got, want)
			}
		})
	}
}
