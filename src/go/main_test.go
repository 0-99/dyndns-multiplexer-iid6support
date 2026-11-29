package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestDynDNSUpdate(t *testing.T) {
	// Capture requests on a local server so the test needs no provider credentials.
	forwarded := make(chan url.Values, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case forwarded <- r.URL.Query():
		default:
			t.Error("received an unexpected extra provider request")
		}
		w.Header().Set("DDNSS-Response", "good")
		fmt.Fprintln(w, "good")
	}))
	t.Cleanup(provider.Close)

	t.Setenv("USER_NAME", "router")
	t.Setenv("USER_PASSWORD", "router-password")
	t.Setenv("USER_DOMAIN_NAME", "router.example")
	t.Setenv("LOG_VERBOSE", "false")
	t.Setenv("PROVIDERS", fmt.Sprintf(`[{"uri":"%s/update?domain=<domain>&ip=<ipaddr>&ip6=<ip6addr>&user=<username>&password=<passwd>","domain":"host.example","username":"test user","passwd":"test+password","iid6":"::cafe"}]`, provider.URL))

	// The production handlers share the configuration initialized at startup.
	previousConfig, previousErr := config, globalErr
	t.Cleanup(func() { config, globalErr = previousConfig, previousErr })
	config, globalErr = LoadConfigFromEnv()
	if globalErr != nil {
		t.Fatal(globalErr)
	}

	query := url.Values{
		"username":     {"router"},
		"passwd":       {"wrong-password"},
		"domain":       {"router.example"},
		"ipaddr":       {"192.0.2.42"},
		"ip6addr":      {"2001:db8:1:2::1"},
		"ip6lanprefix": {"2001:db8:1:2::/64"},
	}
	response := httptest.NewRecorder()
	dyndnsHandler(response, httptest.NewRequest(http.MethodGet, "/update?"+query.Encode(), nil))
	if response.Code != http.StatusUnauthorized || response.Body.String() != "badauth\n" {
		t.Fatalf("invalid password returned HTTP %d with body %q", response.Code, response.Body.String())
	}
	select {
	case values := <-forwarded:
		t.Fatalf("invalid password triggered a provider request for %q", values.Get("domain"))
	default:
	}

	query.Set("passwd", "router-password")
	response = httptest.NewRecorder()
	dyndnsHandler(response, httptest.NewRequest(http.MethodGet, "/update?"+query.Encode(), nil))
	if response.Code != http.StatusOK || response.Body.String() != "good 192.0.2.42 2001:db8:1:2::1\n" {
		t.Fatalf("valid update returned HTTP %d with body %q", response.Code, response.Body.String())
	}

	select {
	case values := <-forwarded:
		for key, want := range map[string]string{
			"domain":   "host.example",
			"ip":       "192.0.2.42",
			"ip6":      "2001:db8:1:2::cafe",
			"user":     "test user",
			"password": "test+password",
		} {
			if got := values.Get(key); got != want {
				t.Errorf("provider query parameter %q = %q, want %q", key, got, want)
			}
		}
	default:
		t.Fatal("no valid update reached the provider")
	}
}
