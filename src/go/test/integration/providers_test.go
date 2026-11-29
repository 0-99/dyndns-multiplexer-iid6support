package integration

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDynDNSUpdate(t *testing.T) {
	const (
		routerUsername = "router"          // Fictional router username for these tests.
		routerPassword = "router-password" // Fictional router password for these tests.
		wrongPassword  = "wrong-password"  // Intentionally incorrect fictional router password.
	)
	binary := buildMultiplexer(t)
	client := &http.Client{Timeout: 5 * time.Second}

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

			providers, err := json.Marshal([]map[string]string{{
				"uri":      fmt.Sprintf(tt.uri, strings.TrimPrefix(provider.URL, "http://")),
				"username": tt.username,
				"passwd":   tt.password,
				"domain":   "host.example",
				"iid6":     "::cafe",
			}})
			if err != nil {
				t.Fatal(err)
			}
			baseURL := startMultiplexer(t, binary, []string{
				"USER_NAME=" + routerUsername,
				"USER_PASSWORD=" + routerPassword,
				"USER_DOMAIN_NAME=router.example",
				"LOG_VERBOSE=false",
				"NOTIFICATION_WEBHOOK_URL=",
				"PROVIDERS=" + string(providers),
			})
			if status, _, body := get(t, client, baseURL+"/health"); status != http.StatusOK || body != "OK\n" {
				t.Fatalf("health check returned HTTP %d with body %q", status, body)
			}

			query := url.Values{
				"username":     {routerUsername},
				"passwd":       {wrongPassword},
				"domain":       {"router.example"},
				"ipaddr":       {"192.0.2.42"},
				"ip6addr":      {"2001:db8:1:2::1"},
				"ip6lanprefix": {"2001:db8:1:2::/64"},
			}
			status, _, body := get(t, client, baseURL+"/update?"+query.Encode())
			if status != http.StatusUnauthorized || body != "badauth\n" {
				t.Fatalf("invalid password returned HTTP %d with body %q", status, body)
			}
			select {
			case <-forwarded:
				t.Fatal("invalid password triggered a provider request")
			default:
			}

			query.Set("passwd", routerPassword)
			status, headers, body := get(t, client, baseURL+"/update?"+query.Encode())
			const wantResult = "good 192.0.2.42 2001:db8:1:2::1"
			if status != http.StatusOK || body != wantResult+"\n" {
				t.Fatalf("valid update returned HTTP %d with body %q", status, body)
			}
			if got := headers.Get("good"); got != wantResult {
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

func buildMultiplexer(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "dyndns-multiplexer")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	// The test binary only needs the Go sources, even in a checkout without Git metadata.
	cmd := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", binary, ".")
	cmd.Dir = filepath.Join("..", "..")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build DynDNS multiplexer: %v\n%s", err, output)
	}
	return binary
}

func startMultiplexer(t *testing.T, binary string, config []string) string {
	t.Helper()
	// A loopback listener with an OS-assigned port lets parallel runs coexist.
	cmd := exec.CommandContext(t.Context(), binary)
	cmd.Env = append(cmd.Environ(), config...)
	cmd.Env = append(cmd.Env, "DYNDNS_LISTEN_ADDR=127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("open DynDNS multiplexer log pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start DynDNS multiplexer: %v", err)
	}

	ready := make(chan string, 1)
	logsDone := make(chan string, 1)
	go func() {
		defer close(ready)
		var logs strings.Builder
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			fmt.Fprintln(&logs, line)
			if _, address, ok := strings.Cut(line, "app started on "); ok {
				select {
				case ready <- address:
				default:
				}
			}
		}
		if err := scanner.Err(); err != nil {
			fmt.Fprintf(&logs, "read DynDNS multiplexer logs: %v\n", err)
		}
		logsDone <- logs.String()
	}()
	t.Cleanup(func() {
		// The test context stops the subprocess before cleanup. Drain stderr before Wait.
		logs := <-logsDone
		_ = cmd.Wait()
		if strings.Contains(logs, "WARNING: DATA RACE") {
			t.Error("DynDNS multiplexer reported a data race")
		}
		if t.Failed() {
			t.Logf("DynDNS multiplexer logs:\n%s", logs)
		}
	})

	select {
	case address, ok := <-ready:
		if !ok {
			t.Fatal("DynDNS multiplexer exited before opening its HTTP listener")
		}
		return "http://" + address
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the DynDNS multiplexer HTTP listener")
		return ""
	}
}

func get(t *testing.T, client *http.Client, target string) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create HTTP request: %v", err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s failed: %v", request.URL.Path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response from %s: %v", request.URL.Path, err)
	}
	return response.StatusCode, response.Header, string(body)
}
