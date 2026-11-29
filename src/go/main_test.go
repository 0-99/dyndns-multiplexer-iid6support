package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestDynDNSUpdate(t *testing.T) {
	// Mirror both provider templates from the README with a local host and fake credentials.
	for _, tt := range []struct {
		name         string
		uri          string
		path         string
		username     string
		password     string
		wantQuery    url.Values
		wantBasic    bool
		ddnssStatus  string
		responseBody string
	}{
		{
			name:     "DDNSS",
			uri:      "http://%s/upd.php?user=<username>&pwd=<passwd>&host=<domain>&ip=<ipaddr>&ip6=<ip6addr>",
			path:     "/upd.php",
			username: "test user",     // Fictional DDNSS username for the local stub.
			password: "test+password", // Fictional DDNSS password for the local stub.
			wantQuery: url.Values{
				"user": {"test user"},     // Expected fictional DDNSS username.
				"pwd":  {"test+password"}, // Expected fictional DDNSS password.
				"host": {"host.example"},
				"ip":   {"192.0.2.42"},
				"ip6":  {"2001:db8:1:2::cafe"},
			},
			ddnssStatus: "good",
			// A different body status makes the header precedence observable.
			responseBody: "nochg 192.0.2.42\n",
		},
		{
			name:     "STRATO",
			uri:      "http://<username>:<passwd>@%s/nic/update?hostname=<domain>&myip=<ipaddr>,<ip6addr>",
			path:     "/nic/update",
			username: "account.example",      // Fictional STRATO username for the local stub.
			password: "test+password@strato", // Fictional STRATO password for the local stub.
			wantQuery: url.Values{
				"hostname": {"host.example"},
				"myip":     {"192.0.2.42,2001:db8:1:2::cafe"},
			},
			wantBasic:    true,
			responseBody: "good 192.0.2.42 2001:db8:1:2::cafe\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			forwarded := make(chan *http.Request, 1)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case forwarded <- r.Clone(r.Context()):
				default:
					t.Error("received an unexpected extra provider request")
				}
				if tt.ddnssStatus != "" {
					w.Header().Set("DDNSS-Response", tt.ddnssStatus)
				}
				fmt.Fprint(w, tt.responseBody)
			}))
			t.Cleanup(provider.Close)

			providers, err := json.Marshal([]Provider{{
				Uri:      fmt.Sprintf(tt.uri, strings.TrimPrefix(provider.URL, "http://")),
				Username: tt.username,
				Password: tt.password,
				Domain:   "host.example",
				Iid6:     "::cafe",
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("USER_NAME", "router")              // Fictional router username for this test.
			t.Setenv("USER_PASSWORD", "router-password") // Fictional router password for this test.
			t.Setenv("USER_DOMAIN_NAME", "router.example")
			t.Setenv("LOG_VERBOSE", "false")
			t.Setenv("PROVIDERS", string(providers))

			// Restore the startup configuration after exercising the production handler.
			previousConfig, previousErr := config, globalErr
			t.Cleanup(func() { config, globalErr = previousConfig, previousErr })
			config, globalErr = LoadConfigFromEnv()
			if globalErr != nil {
				t.Fatal(globalErr)
			}

			query := url.Values{
				"username":     {"router"},         // Fictional router username.
				"passwd":       {"wrong-password"}, // Intentionally incorrect fictional password.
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
			case <-forwarded:
				t.Fatal("invalid password triggered a provider request")
			default:
			}

			query.Set("passwd", "router-password") // Use the configured fictional router password.
			response = httptest.NewRecorder()
			dyndnsHandler(response, httptest.NewRequest(http.MethodGet, "/update?"+query.Encode(), nil))
			const wantResult = "good 192.0.2.42 2001:db8:1:2::1"
			if response.Code != http.StatusOK || response.Body.String() != wantResult+"\n" {
				t.Fatalf("valid update returned HTTP %d with body %q", response.Code, response.Body.String())
			}
			if got := response.Header().Get("good"); got != wantResult {
				t.Errorf("router response header good = %q, want %q", got, wantResult)
			}

			select {
			case request := <-forwarded:
				if request.Method != http.MethodGet || request.URL.Path != tt.path {
					t.Errorf("provider request = %s %s, want GET %s", request.Method, request.URL.Path, tt.path)
				}
				if got := request.URL.Query(); !reflect.DeepEqual(got, tt.wantQuery) {
					t.Errorf("provider query = %v, want %v", got, tt.wantQuery)
				}
				if tt.wantBasic {
					username, password, ok := request.BasicAuth()
					if !ok || username != tt.username || password != tt.password {
						t.Error("provider request did not contain the expected Basic Auth credentials")
					}
				} else if request.Header.Get("Authorization") != "" {
					t.Error("provider request unexpectedly contained an Authorization header")
				}
			default:
				t.Fatal("no valid update reached the provider")
			}
		})
	}
}
