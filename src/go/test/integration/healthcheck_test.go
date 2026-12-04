package integration

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestHealthcheckUsesRunningServerConfiguration(t *testing.T) {
	binary := buildMultiplexer(t)
	for _, tt := range []struct {
		name          string
		password      string
		probePassword string
		wantFailure   bool
	}{
		{name: "valid configuration", password: "fictional-router-password"},
		{name: "invalid configuration", probePassword: "fictional-router-password", wantFailure: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const providers = `PROVIDERS=[{"uri":"http://127.0.0.1/unused"}]`
			baseURL := startMultiplexer(t, binary, []string{
				"USER_PASSWORD=" + tt.password,
				providers,
				"NOTIFICATION_WEBHOOK_URL=",
			})

			// The probe sees the opposite configuration result if it loads its own environment.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "healthcheck", baseURL+"/health")
			cmd.Env = append(cmd.Environ(), "USER_PASSWORD="+tt.probePassword, providers)
			output, err := cmd.CombinedOutput()
			if tt.wantFailure {
				var exitError *exec.ExitError
				if !errors.As(err, &exitError) || exitError.ExitCode() != 1 ||
					!strings.Contains(string(output), "HTTP 500") {
					t.Fatalf("expected the probe to fail with HTTP 500, got %v\n%s", err, output)
				}
			} else if err != nil {
				t.Fatalf("expected a successful probe, got %v\n%s", err, output)
			}
		})
	}
}
