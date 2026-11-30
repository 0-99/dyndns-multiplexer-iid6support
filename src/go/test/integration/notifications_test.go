package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

type webhookProviderResult struct {
	Index  int    `json:"index"`
	Domain string `json:"domain"`
	Status string `json:"status"`
	Error  string `json:"error"`
	IPv4   string `json:"ipv4"`
	IPv6   string `json:"ipv6"`
}

type webhookEvent struct {
	Type      string                  `json:"type"`
	Level     string                  `json:"level"`
	Title     string                  `json:"title"`
	Message   string                  `json:"message"`
	Providers []webhookProviderResult `json:"providers"`
}

func TestNotificationLevels(t *testing.T) {
	binary := buildMultiplexer(t)
	client := &http.Client{Timeout: 5 * time.Second}
	updates := []struct {
		ip          string
		statuses    [2]string
		httpFailure bool
		routerReply string
		eventLevel  string
	}{
		{"192.0.2.40", [2]string{"nochg", "ok"}, false, "ok", "debug"},
		{"192.0.2.41", [2]string{"good", "nochg"}, false, "good 192.0.2.41", "info"},
		{"192.0.2.42", [2]string{"good", "badauth"}, false, "badauth", "error"},
		{"192.0.2.43", [2]string{"nochg", "ok"}, true, "ok", "error"},
		// This final, distinct failure is sent at every level. The receiver checks the
		// whole sequence up to this event so skipped notifications need no sleep.
		{"192.0.2.44", [2]string{"nochg", "dnserr"}, false, "dnserr", "error"},
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, update := range updates {
			if r.URL.Query().Get("ip") != update.ip {
				continue
			}
			if r.URL.Path == "/first" {
				w.Header().Set("DDNSS-Response", update.statuses[0])
			} else {
				w.Header().Set("DDNSS-Response", update.statuses[1])
				if update.httpFailure {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}
			// Raw provider replies may contain credentials and must stay out of events.
			fmt.Fprintln(w, "fictional-provider-secret")
			return
		}
		t.Error("unexpected provider update")
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(provider.Close)

	for _, test := range []struct {
		name  string
		level string
		want  []int
	}{
		{name: "default info", want: []int{1, 2, 3, 4}},
		{name: "error", level: "error", want: []int{2, 3, 4}},
		{name: "debug", level: "debug", want: []int{0, 1, 2, 3, 4}},
	} {
		t.Run(test.name, func(t *testing.T) {
			events := make(chan webhookEvent, len(updates)+1)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/events" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("expected a JSON POST to /events")
				}
				var event webhookEvent
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&event); err != nil {
					t.Errorf("decode webhook event: %v", err)
				}
				select {
				case events <- event:
				default:
					t.Error("received more events than expected for startup and updates")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(receiver.Close)

			baseURL := startMultiplexer(t, binary, []string{
				"USER_NAME=router",
				"USER_PASSWORD=fictional-router-password",
				"USER_DOMAIN_NAME=router.example",
				"PROVIDERS=" + notificationProviders(t, provider.URL, false),
				"NOTIFICATION_WEBHOOK_URL=" + receiver.URL + "/events",
				"NOTIFICATION_LEVEL=" + test.level,
				"NOTIFICATION_WEBHOOK_HEADERS=",
				"NOTIFICATION_WEBHOOK_BODY_TEMPLATE=",
			})

			if test.level != "error" {
				event := receiveNotification(t, events)
				if event.Type != "dyndns.startup" || event.Level != "info" || event.Title == "" ||
					event.Message == "" || event.Providers == nil || len(event.Providers) != 0 {
					t.Fatalf("unexpected startup event: %+v", event)
				}
			}
			// Any event caused by these probes would arrive before the update events below.
			for range 2 {
				if status, _, body := get(t, client, baseURL+"/health"); status != http.StatusOK || body != "OK\n" {
					t.Fatalf("health check returned HTTP %d with body %q", status, body)
				}
			}

			query := url.Values{
				"username": {"router"},
				"passwd":   {"incorrect-fictional-password"},
				"domain":   {"router.example"},
				"ipaddr":   {updates[0].ip},
			}
			if status, _, body := get(t, client, baseURL+"/update?"+query.Encode()); status != http.StatusUnauthorized || body != "badauth\n" {
				t.Fatalf("unauthenticated update returned HTTP %d with body %q", status, body)
			}
			query.Set("passwd", "fictional-router-password")
			for _, update := range updates {
				query.Set("ipaddr", update.ip)
				if status, _, body := get(t, client, baseURL+"/update?"+query.Encode()); status != http.StatusOK || body != update.routerReply+"\n" {
					t.Fatalf("update returned HTTP %d with body %q, want %q", status, body, update.routerReply)
				}
			}

			for _, index := range test.want {
				update := updates[index]
				event := receiveNotification(t, events)
				want := []webhookProviderResult{
					{Index: 1, Domain: "first.example", Status: update.statuses[0]},
					{Index: 2, Domain: "second.example", Status: update.statuses[1]},
				}
				if update.statuses[0] == "good" {
					want[0].IPv4 = update.ip
				}
				if update.httpFailure {
					want[1].Error = "provider returned HTTP 503"
				}
				if event.Type != "dyndns.update" || event.Level != update.eventLevel || !reflect.DeepEqual(event.Providers, want) {
					t.Fatalf("received event %+v, want level %s and results %+v", event, update.eventLevel, want)
				}
				if event.Title == "" || event.Message == "" || strings.Contains(event.Message, "fictional-") {
					t.Errorf("unexpected event title or message: %+v", event)
				}
			}
		})
	}
}

func TestNotificationBodyTemplate(t *testing.T) {
	binary := buildMultiplexer(t)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "good")
	}))
	t.Cleanup(provider.Close)

	type gotifyMessage struct {
		Title    string `json:"title"`
		Message  string `json:"message"`
		Priority int    `json:"priority"`
	}
	messages := make(chan gotifyMessage, 2)
	release := make(chan struct{}, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gotify/message" ||
			r.Header.Get("X-Gotify-Key") != "fictional-app-token" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected a JSON POST to Gotify with the configured application token")
		}
		var message gotifyMessage
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&message); err != nil {
			t.Errorf("decode Gotify payload: %v", err)
		}
		messages <- message
		// Hold the response apart from the DynDNS reply to verify independent delivery.
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(receiver.Close)

	baseURL := startMultiplexer(t, binary, []string{
		"USER_NAME=user",
		"USER_PASSWORD=fictional-router-password",
		"USER_DOMAIN_NAME=dyndns.multiplexer.internal",
		"PROVIDERS=" + notificationProviders(t, provider.URL, true),
		"NOTIFICATION_WEBHOOK_URL=" + receiver.URL + "/gotify/message",
		"NOTIFICATION_WEBHOOK_HEADERS={\"X-Gotify-Key\":\"fictional-app-token\"}",
		"NOTIFICATION_WEBHOOK_BODY_TEMPLATE={\"title\":{{ json .Title }},\"message\":{{ json .Message }},\"priority\":5}",
		"NOTIFICATION_LEVEL=",
	})

	// This timeout is shorter than the webhook's HTTP timeout so synchronous delivery fails the test.
	client := &http.Client{Timeout: 3 * time.Second}
	startup := gotifyMessage{
		Title:    "DynDNS multiplexer started",
		Message:  "Ready to receive DynDNS updates.",
		Priority: 5,
	}
	if message := receiveNotification(t, messages); message != startup {
		t.Errorf("Gotify startup payload = %+v, want %+v", message, startup)
	}
	if status, _, body := get(t, client, baseURL+"/health"); status != http.StatusOK || body != "OK\n" {
		t.Fatalf("health check during startup notification returned HTTP %d with body %q", status, body)
	}
	release <- struct{}{}

	target := baseURL + "/update?username=user&passwd=fictional-router-password&domain=dyndns.multiplexer.internal&ipaddr=192.0.2.42&ip6addr=2001:db8:1:2::1&ip6lanprefix=2001:db8:1:2::%2F64"
	want := gotifyMessage{
		Title:    "DynDNS update: change confirmed",
		Message:  "Provider 1 (quoted\"name.example): good, IPv4 192.0.2.42, IPv6 2001:db8:1:2::1\nProvider 2 (second.example): good, IPv6 2001:db8:1:2::cafe",
		Priority: 5,
	}
	for range 2 {
		if status, _, body := get(t, client, target); status != http.StatusOK || body != "good 192.0.2.42 2001:db8:1:2::1\n" {
			t.Fatalf("update returned HTTP %d with body %q", status, body)
		}
		if message := receiveNotification(t, messages); message != want {
			t.Errorf("Gotify payload = %+v, want %+v", message, want)
		}
		// Let the stub fail delivery before it receives the next identical event.
		release <- struct{}{}
	}
}

func notificationProviders(t *testing.T, providerURL string, ipv6 bool) string {
	t.Helper()
	config := []map[string]string{
		{"uri": providerURL + "/first?ip=<ipaddr>", "domain": "first.example"},
		{"uri": providerURL + "/second?ip=<ipaddr>", "domain": "second.example"},
	}
	if ipv6 {
		config[0]["uri"] += "&ip6=<ip6addr>"
		config[0]["domain"] = `quoted"name.example`
		config[1]["uri"] = providerURL + "/second?ip6=<ip6addr>"
		config[1]["iid6"] = "::cafe"
	}
	providers, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return string(providers)
}

func receiveNotification[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a webhook event")
		var zero T
		return zero
	}
}
