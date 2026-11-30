package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"text/template"
	"time"
)

type notificationProviderResult struct {
	Index  int    `json:"index"`
	Domain string `json:"domain,omitempty"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	IPv4   string `json:"ipv4,omitempty"`
	IPv6   string `json:"ipv6,omitempty"`
}

func (result *notificationProviderResult) setAddresses(uri, ipv4, ipv6 string) {
	// A "good" status confirms a change at the provider, but does not say which
	// address family changed. Include only validated addresses passed in the provider's URL.
	if addr, err := netip.ParseAddr(ipv4); err == nil && addr.Is4() && strings.Contains(uri, "<ipaddr>") {
		result.IPv4 = addr.String()
	}
	if addr, err := netip.ParseAddr(ipv6); err == nil && addr.Is6() && addr.Zone() == "" && strings.Contains(uri, "<ip6addr>") {
		result.IPv6 = addr.String()
	}
}

type notificationEvent struct {
	Type      string                       `json:"type"`
	Level     string                       `json:"level"`
	Title     string                       `json:"title"`
	Message   string                       `json:"message"`
	Providers []notificationProviderResult `json:"providers"`
}

type notificationWebhook struct {
	endpoint     string
	headers      http.Header
	bodyTemplate *template.Template
	level        slog.Level
	client       *http.Client
	events       chan notificationEvent
}

func loadNotificationWebhook() (*notificationWebhook, error) {
	endpoint := strings.TrimSpace(os.Getenv("NOTIFICATION_WEBHOOK_URL"))
	if endpoint == "" {
		return nil, nil
	}

	target, err := url.Parse(endpoint)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") ||
		target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil, fmt.Errorf("NOTIFICATION_WEBHOOK_URL must be an HTTP(S) URL without user info or a fragment")
	}

	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("NOTIFICATION_LEVEL"))) {
	case "", "info":
	case "debug":
		level = slog.LevelDebug
	case "error":
		level = slog.LevelError
	default:
		return nil, fmt.Errorf("NOTIFICATION_LEVEL must be debug, info, or error")
	}

	headers := http.Header{"Content-Type": {"application/json"}}
	if raw := os.Getenv("NOTIFICATION_WEBHOOK_HEADERS"); raw != "" {
		var values map[string]*string
		if err := json.Unmarshal([]byte(raw), &values); err != nil || values == nil {
			return nil, fmt.Errorf("NOTIFICATION_WEBHOOK_HEADERS must be a JSON object with string values")
		}
		for name, value := range values {
			if value == nil {
				return nil, fmt.Errorf("NOTIFICATION_WEBHOOK_HEADERS must be a JSON object with string values")
			}
			headers.Set(name, *value)
		}
	}

	var bodyTemplate *template.Template
	if body := os.Getenv("NOTIFICATION_WEBHOOK_BODY_TEMPLATE"); body != "" {
		// text/template writes raw text. Encode each inserted value as JSON to keep
		// details such as quotes and newlines valid in the webhook payload.
		bodyTemplate, err = template.New("notification").Option("missingkey=error").Funcs(template.FuncMap{
			"json": func(value any) (string, error) {
				encoded, err := json.Marshal(value)
				return string(encoded), err
			},
		}).Parse(body)
		if err != nil {
			return nil, fmt.Errorf("NOTIFICATION_WEBHOOK_BODY_TEMPLATE is not a valid Go template")
		}
	}

	return &notificationWebhook{
		endpoint:     target.String(),
		headers:      headers,
		bodyTemplate: bodyTemplate,
		level:        level,
		client: &http.Client{
			Timeout: 5 * time.Second,
			// Redirects could send custom authentication headers to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		events: make(chan notificationEvent, 32),
	}, nil
}

func (webhook *notificationWebhook) enqueueStartup() {
	if slog.LevelInfo < webhook.level {
		return
	}

	webhook.enqueue(notificationEvent{
		Type:      "dyndns.startup",
		Level:     "info",
		Title:     "DynDNS multiplexer started",
		Message:   "Ready to receive DynDNS updates.",
		Providers: []notificationProviderResult{},
	})
}

func (webhook *notificationWebhook) enqueueUpdate(results []notificationProviderResult) {
	level := slog.LevelDebug
	for _, result := range results {
		if result.Error != "" || (result.Status != "good" && result.Status != "nochg" && result.Status != "ok") {
			level = slog.LevelError
			break
		}
		if result.Status == "good" {
			level = slog.LevelInfo
		}
	}
	if level < webhook.level {
		return
	}

	title := "DynDNS update: no change reported"
	switch level {
	case slog.LevelInfo:
		title = "DynDNS update: change confirmed"
	case slog.LevelError:
		title = "DynDNS update: provider errors"
	}

	var message strings.Builder
	for i, result := range results {
		if i != 0 {
			message.WriteByte('\n')
		}
		fmt.Fprintf(&message, "Provider %d", result.Index)
		if result.Domain != "" {
			fmt.Fprintf(&message, " (%s)", result.Domain)
		}
		fmt.Fprintf(&message, ": %s", result.Status)
		if result.IPv4 != "" {
			fmt.Fprintf(&message, ", IPv4 %s", result.IPv4)
		}
		if result.IPv6 != "" {
			fmt.Fprintf(&message, ", IPv6 %s", result.IPv6)
		}
		if result.Error != "" {
			fmt.Fprintf(&message, " (%s)", result.Error)
		}
	}

	webhook.enqueue(notificationEvent{
		Type:      "dyndns.update",
		Level:     strings.ToLower(level.String()),
		Title:     title,
		Message:   message.String(),
		Providers: results,
	})
}

func (webhook *notificationWebhook) enqueue(event notificationEvent) {
	// Bound the queue so a slow receiver cannot delay startup or router requests.
	select {
	case webhook.events <- event:
	default:
		log.Print("Notification webhook queue is full; dropped one event")
	}
}

func (webhook *notificationWebhook) run() {
	for event := range webhook.events {
		if err := webhook.send(event); err != nil {
			log.Printf("Notification webhook: %v", err)
		}
	}
}

func (webhook *notificationWebhook) send(event notificationEvent) error {
	var body bytes.Buffer
	if webhook.bodyTemplate == nil {
		if err := json.NewEncoder(&body).Encode(event); err != nil {
			return fmt.Errorf("could not encode event as JSON")
		}
	} else {
		if err := webhook.bodyTemplate.Execute(&body, event); err != nil {
			return fmt.Errorf("could not execute body template")
		}
		if !json.Valid(body.Bytes()) {
			return fmt.Errorf("body template did not produce valid JSON")
		}
	}

	request, err := http.NewRequest(http.MethodPost, webhook.endpoint, &body)
	if err != nil {
		return fmt.Errorf("could not create request")
	}
	request.Header = webhook.headers.Clone()
	response, err := webhook.client.Do(request)
	if err != nil {
		// Transport errors may include the full URL, including tokens passed in its path or query.
		return fmt.Errorf("could not deliver event")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("delivery returned HTTP %d", response.StatusCode)
	}
	return nil
}
