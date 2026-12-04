package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// region Provider and Config Structs
type Provider struct {
	Uri        string `json:"uri"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"passwd,omitempty"`
	Domain     string `json:"domain,omitempty"`
	Iid6       string `json:"iid6,omitempty"`
	DelayMs    int    `json:"delay_ms,omitempty"` // optional delay in milliseconds before request
	Iid6Masked net.IP `json:"-"`                  // will be set later if Iid6 is valid
}

type Config struct {
	Username   string     // env.USER_NAME
	Password   string     // env.USER_PASSWORD
	Domain     string     // env.USER_DOMAIN_NAME
	Providers  []Provider // env.PROVIDERS (JSON-Array)
	LogVerbose bool       // env.LOG_VERBOSE (optional, default: false)
}

// Loads environment variables and deserializes them into a Config struct
func LoadConfigFromEnv() (*Config, error) {
	cfg := &Config{}
	cfg.Username = os.Getenv("USER_NAME")
	if cfg.Username == "" {
		cfg.Username = "user"
	}

	cfg.Password = os.Getenv("USER_PASSWORD")
	if cfg.Password == "" {
		return nil, fmt.Errorf("USER_PASSWORD is required and must not be empty")
	}

	cfg.Domain = os.Getenv("USER_DOMAIN_NAME")
	if cfg.Domain == "" {
		cfg.Domain = "dyndns.multiplexer.internal"
	}

	providersJson := os.Getenv("PROVIDERS")
	if providersJson != "" {
		err := json.Unmarshal([]byte(providersJson), &cfg.Providers)
		if err != nil {
			return nil, err
		}
	}

	// LOG_VERBOSE: "true" (case-insensitive) => true, else false
	logVerboseEnv := strings.ToLower(os.Getenv("LOG_VERBOSE"))
	cfg.LogVerbose = logVerboseEnv == "true"

	if len(cfg.Providers) == 0 {
		return nil, fmt.Errorf("no provider defined (PROVIDERS is empty or missing)")
	}
	for i, p := range cfg.Providers {
		if strings.TrimSpace(p.Uri) == "" {
			return nil, fmt.Errorf("provider at index %d is missing a URI", i)
		} else {
			if p.Iid6 != "" {
				//Parse and validate the interface ID.
				ifaceIP := net.ParseIP(p.Iid6)
				if ifaceIP == nil || ifaceIP.To16() == nil {
					return nil, fmt.Errorf("invalid interface ID: %s", p.Iid6)
				} else {
					p.Iid6Masked = ifaceIP
					cfg.Providers[i] = p // Update the slice with the modified provider

					if cfg.LogVerbose {
						log.Printf("Provider[%d]: Parsed IID6 %s to %s\n", i, p.Iid6, p.Iid6Masked.String())
					}
				}
			}
		}
	}
	return cfg, nil
}

// endregion

// region main
var (
	config    *Config
	globalErr error
	webhook   *notificationWebhook
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if len(os.Args) != 3 {
			log.Fatal("usage: app healthcheck URL")
		}
		// Probe the running server so /health reads the configuration result from that process.
		if err := checkHealth(os.Args[2]); err != nil {
			log.Fatalf("healthcheck failed: %v", err)
		}
		return
	}

	config, globalErr = LoadConfigFromEnv()
	if globalErr != nil {
		log.Printf("Config error: %v", globalErr)
	} else {
		if config.LogVerbose {
			log.Println("Verbose logging enabled. WARNING: This may expose sensitive information in logs. Use it with caution.")
		} else {
			log.Println("Verbose logging disabled")
		}

		// Log provider attributes without username and password
		for i, p := range config.Providers {
			var iid6Parsed string
			if p.Iid6Masked != nil {
				iid6Parsed = p.Iid6Masked.String()
			} else {
				iid6Parsed = ""
			}

			log.Printf("Provider[%d]: uri=%s, domain=%s, iid6=%s, delay_ms=%d", i, p.Uri, p.Domain, iid6Parsed, p.DelayMs)
		}
	}

	// Optional notification configuration is independent of DynDNS availability.
	var webhookErr error
	webhook, webhookErr = loadNotificationWebhook()
	if webhookErr != nil {
		log.Printf("Notifications disabled: %v", webhookErr)
	} else if webhook != nil {
		go webhook.run()
	}

	http.HandleFunc("/health", healthEndpoint)
	http.HandleFunc("/update", dyndnsHandler)

	address := os.Getenv("DYNDNS_LISTEN_ADDR")
	if address == "" {
		address = ":8080"
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		log.Fatal(err)
	}
	shutdown, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startCABundleWatch(shutdown, stop)

	// Report the bound address so callers can discover an OS-assigned port.
	log.Printf("app started on %s\n", listener.Addr())
	// Use the same configuration check as /health and announce readiness after binding the port.
	if webhook != nil && globalErr == nil {
		webhook.enqueueStartup()
	}
	server := &http.Server{}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()
	select {
	case err := <-serveErr:
		log.Fatal(err)
	case <-shutdown.Done():
		// Drain in-flight requests within Docker's default 10-second stop timeout.
		deadline, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := server.Shutdown(deadline); err != nil {
			log.Printf("HTTP shutdown: %v", err)
		}
	}
}

// endregion

// region healthEndpoint

func checkHealth(target string) error {
	// Give the probe time to report a request timeout before Docker's 10-second limit.
	client := &http.Client{Timeout: 9 * time.Second}
	response, err := client.Get(target)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", response.Status)
	}
	return nil
}

func healthEndpoint(w http.ResponseWriter, r *http.Request) {
	if globalErr == nil {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "OK")
	} else {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintln(w, "UNHEALTHY: config error. "+globalErr.Error())
	}
}

// endregion

// region dyndnsHandler

// region QueryParams
// Pair of partially resolved URI and Provider
type QueryParams struct {
	Username      string     // mandatory
	Password      string     // mandatory
	Domain        string     // mandatory
	IpAddr        string     // optional, one of IpAddr or Ip6Addr must be set
	Ip6Addr       string     // optional, one of IpAddr or Ip6Addr must be set
	Ip6LanPrefix  string     // optional
	Ip6LanNetwork *net.IPNet // optional, derived from Ip6LanPrefix
	Dualstack     string     // optional
}

// Parse and validate QueryParams from http.Request
func ParseQueryParams(r *http.Request) (*QueryParams, error) {
	q := r.URL.Query()
	params := &QueryParams{
		Username:      q.Get("username"),
		Password:      q.Get("passwd"),
		Domain:        q.Get("domain"),
		IpAddr:        q.Get("ipaddr"),
		Ip6Addr:       q.Get("ip6addr"),
		Ip6LanPrefix:  q.Get("ip6lanprefix"),
		Ip6LanNetwork: nil, // will be set later if Ip6LanPrefix is valid
		Dualstack:     q.Get("dualstack"),
	}
	// Validate mandatory fields
	if params.Username == "" {
		return nil, fmt.Errorf("missing mandatory query param: username")
	}
	if params.Password == "" {
		return nil, fmt.Errorf("missing mandatory query param: passwd")
	}
	if params.Domain == "" {
		return nil, fmt.Errorf("missing mandatory query param: domain")
	}
	// At least one of IpAddr or Ip6Addr must be set
	if params.IpAddr == "" && params.Ip6Addr == "" {
		return nil, fmt.Errorf("either ipaddr or ip6addr must be set")
	}

	// parse ip6lanprefix if set
	if params.Ip6LanPrefix != "" {
		//e.g. "cafe:babe:dead:beef::/64" or "babe:beef::/32"
		_, network, err := net.ParseCIDR(params.Ip6LanPrefix)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR prefix: %v", err)
		} else if network.IP.To16() == nil {
			// Ensure the prefix is for IPv6.
			return nil, fmt.Errorf("the provided CIDR %s is not an IPv6 prefix", params.Ip6LanPrefix)
		} else {
			params.Ip6LanNetwork = network
		}
	}

	return params, nil
}

// endregion

// region StatusTracker
// Tracks status and severity for DynDNS responses
type StatusTracker struct {
	SeverityMap  map[string]int
	Highest      int
	FinalStatus  string
	HeaderStatus string
	ResponseIp   string
}

func NewStatusTracker(ipv4, ipv6 string) *StatusTracker {
	var responseIp string
	if ipv4 == "" {
		responseIp = ipv6
	} else {
		responseIp = ipv4
		if ipv6 != "" {
			responseIp = ipv4 + " " + ipv6
		}
	}

	// Severity values according to DynDNS v2 protocol (https://help.dyn.com/remote-access-api/return-codes/)
	return &StatusTracker{
		SeverityMap: map[string]int{
			"badauth":  12,
			"notfqdn":  11,
			"nohost":   10,
			"numhost":  9,
			"abuse":    8,
			"badagent": 7,
			"!yours":   6,
			"!donator": 5,
			"911":      4,
			"dnserr":   3,
			"unknown":  2,
			"good":     1,
			"ok":       0,
			"nochg":    -1,
		},
		Highest:      -1,
		FinalStatus:  "nochg " + responseIp,
		HeaderStatus: "nochg",
		ResponseIp:   responseIp,
	}
}

// CheckStatus updates the router response and returns the matched status for this provider.
func (s *StatusTracker) CheckStatus(result string, exactReturnCodeMatch bool) string {
	status := "unknown"
	sev := s.SeverityMap[status] // fallback
	if exactReturnCodeMatch {
		for k := range s.SeverityMap {
			if result == k {
				sev = s.SeverityMap[k]
				status = k
				break
			}
		}
	} else {
		for k := range s.SeverityMap {
			if strings.HasPrefix(result, k) || strings.Contains(result, k) {
				sev = s.SeverityMap[k]
				status = k
				break
			}
		}
	}
	log.Println("Matched return code: " + status)
	if sev > s.Highest {
		s.Highest = sev
		s.HeaderStatus = status
		// Set finalStatus according to DynDNS v2 protocol
		// https://help.dyn.com/remote-access-api/return-codes/
		// Note: For confirmation purposes, good and nochg messages will be followed by the IP address that the hostname was updated to.
		// This value will be separated from the return code by a space.
		switch status {
		case "good", "nochg":
			s.FinalStatus = status + " " + s.ResponseIp
		default:
			s.FinalStatus = status
		}
	}
	return status
}

// endregion

// region IPv6 Helper
// combineIPv6 combines an IPv6 CIDR prefix with an interface ID.
func combinePrefixAndIID6(network net.IPNet, ifaceIP net.IP) (string, error) {
	//  Validate that the interface ID doesn't overlap with the prefix.
	// We do this by masking the interface IP with the network mask.
	// If the result is not '::', it means the interface ID has bits
	// set in the prefix part, which is an invalid input.
	maskedIfaceIP := ifaceIP.Mask(network.Mask)
	if maskedIfaceIP.String() != "::" {
		return "", fmt.Errorf("interface ID contains bits that overlap with the prefix")
	}

	// Get the prefix length in bits and calculate the byte start index.
	prefixLen, _ := network.Mask.Size()
	startIndex := prefixLen / 8

	// Combine the two parts at the binary level.
	finalIP := make(net.IP, net.IPv6len)

	// Copy the network prefix bytes.
	copy(finalIP, network.IP)

	// Bitwise OR the interface ID bytes with the final IP.
	// This efficiently combines the two parts.
	ifaceIP16 := ifaceIP.To16()
	for i := startIndex; i < net.IPv6len; i++ {
		finalIP[i] = finalIP[i] | ifaceIP16[i]
	}

	return finalIP.String(), nil
}

// endregion

func dyndnsHandler(w http.ResponseWriter, r *http.Request) {
	log.Println("[REQUESTOR] " + r.RemoteAddr)
	if globalErr != nil {
		responseWithError(w, http.StatusInternalServerError, "911", "UNHEALTHY: config error. "+globalErr.Error())
		return
	}
	if config.LogVerbose {
		log.Printf("[REQUESTOR] Full URL: %s\n", r.URL.String())
	}

	query, err := ParseQueryParams(r)
	if err != nil {
		responseWithError(w, http.StatusBadRequest, "badauth", "[ERROR] "+err.Error())
		return
	} else if config.LogVerbose {
		if query.Ip6LanNetwork != nil {
			log.Printf("[REQUEST] Parsed Ip6LanNetwork: %s\n", query.Ip6LanNetwork.String())
		}
	}

	// Check if query params match config
	if (query.Username != config.Username) || (query.Password != config.Password) {
		if config.LogVerbose {
			if query.Username != config.Username {
				log.Printf("query.Username=%s, expected=%s", query.Username, config.Username)
			}
			if query.Password != config.Password {
				log.Printf("query.Password=%s, expected=%s", query.Password, config.Password)
			}
		}
		responseWithError(w, http.StatusUnauthorized, "badauth", "[ERROR] Query parameters do not match configuration")
		return
	}
	if query.Domain != config.Domain {
		if config.LogVerbose {
			if query.Domain != config.Domain {
				log.Printf("query.Domain=%s, expected=%s", query.Domain, config.Domain)
			}
		}
		responseWithError(w, http.StatusUnauthorized, "nohost", "[ERROR] Domain does not match configuration")
		return
	}

	tracker := NewStatusTracker(query.IpAddr, query.Ip6Addr)

	var results []notificationProviderResult
	recordResult := func(result notificationProviderResult) {
		if webhook != nil {
			results = append(results, result)
		}
	}

	for i, p := range config.Providers {
		providerResult := notificationProviderResult{Index: i + 1, Domain: p.Domain}
		uri := p.Uri
		uri = strings.ReplaceAll(uri, "<domain>", url.QueryEscape(p.Domain))
		uri = strings.ReplaceAll(uri, "<ipaddr>", url.QueryEscape(query.IpAddr))
		var ip6addr string
		lazyWarning := ""
		var lazyError error
		lazyError = nil
		if p.Iid6Masked != nil {
			if query.Ip6LanNetwork == nil {
				lazyWarning = "Provider requires IID6, but no ip6lanprefix was provided in the request. Using empty ip6addr for request."
				ip6addr = ""
			} else {
				ip6addr, lazyError = combinePrefixAndIID6(*query.Ip6LanNetwork, p.Iid6Masked)
				if config.LogVerbose && (ip6addr != "") && (lazyError != nil) {
					log.Printf("[REQUEST] Parsed Ip6LanNetwork: %s\n", query.Ip6LanNetwork.String())
				}
			}
		} else {
			ip6addr = query.Ip6Addr
		}
		uri = strings.ReplaceAll(uri, "<ip6addr>", url.QueryEscape(ip6addr))
		uri = strings.ReplaceAll(uri, "<ip6lanprefix>", url.QueryEscape(query.Ip6LanPrefix))
		uri = strings.ReplaceAll(uri, "<dualstack>", url.QueryEscape(query.Dualstack))

		loggingUri := uri
		loggingUri = strings.ReplaceAll(loggingUri, "<username>", "*****")
		loggingUri = strings.ReplaceAll(loggingUri, "<passwd>", "*****")
		if lazyWarning != "" {
			log.Printf("[WARNING] Index=%d URL=%s Warning=%s\n", i, loggingUri, lazyWarning)
		}
		log.Printf("[REQUEST] Index=%d URL=%s\n", i, loggingUri)
		if lazyError != nil {
			log.Printf("[ERROR] Index=%d URL=%s Error=%v\n", i, loggingUri, lazyError)
			providerResult.Status = tracker.CheckStatus("911", true)
			providerResult.Error = "IPv6 prefix and interface ID overlap"
			recordResult(providerResult)
			continue
		}

		// Optional delay before request
		if p.DelayMs > 0 {
			if config.LogVerbose {
				log.Printf("[DELAY] Index=%d URL=%s, Waiting %d ms before request\n", i, loggingUri, p.DelayMs)
			}
			time.Sleep(time.Duration(p.DelayMs) * time.Millisecond)
		}

		uri = strings.ReplaceAll(uri, "<username>", url.QueryEscape(p.Username))
		uri = strings.ReplaceAll(uri, "<passwd>", url.QueryEscape(p.Password))

		// Make HTTP GET request with 60s timeout
		httpClient := &http.Client{Timeout: 60 * time.Second}
		resp, err := httpClient.Get(uri)
		if err != nil {
			log.Printf("[ERROR] Index=%d URL=%s Error=%v\n", i, loggingUri, err)
			providerResult.Status = tracker.CheckStatus("911", true)
			providerResult.Error = "provider request failed"
			recordResult(providerResult)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()

		if config.LogVerbose {
			//log response headers
			log.Printf("[RESPONSE-HEADERS] Index=%d URL=%s Status=%d Headers:", i, loggingUri, resp.StatusCode)
			for k, v := range resp.Header {
				log.Printf("    %s: %s", k, strings.Join(v, ", "))
			}
		}

		var result string
		exactReturnCodeMatch := false
		// 1. check for exact return code match in header DDNSS-Response
		// Extended evaluation: Header "DDNSS-Response" and "DDNSS-Message"
		if result = resp.Header.Get("DDNSS-Response"); result != "" {
			exactReturnCodeMatch = true
			log.Printf("[RESPONSE] Index=%d URL=%s Status=%d DDNSS-Response=%s\n", i, loggingUri, resp.StatusCode, result)
			ddnssMessage := resp.Header.Get("DDNSS-Message")
			if ddnssMessage != "" {
				log.Printf("[DDNSS-Message] Index=%d Message=%s\n", i, ddnssMessage)
			}
		} else {
			// 2. Check if a severity attribute exists as a header
			severityFound := ""
			for sev := range tracker.SeverityMap {
				if val := resp.Header.Get(sev); val != "" {
					exactReturnCodeMatch = true
					severityFound = sev
					result = sev
					log.Printf("[RESPONSE] Index=%d URL=%s Status=%d SeverityHeader=%s\n", i, loggingUri, resp.StatusCode, sev)
					break
				}
			}
			if severityFound == "" {
				//3. Fallback to body content
				result = string(body)
				log.Printf("[RESPONSE] Index=%d URL=%s Status=%d Body=%s\n", i, loggingUri, resp.StatusCode, result)
			}
		}

		providerResult.Status = tracker.CheckStatus(result, exactReturnCodeMatch)
		// Report HTTP failures even if the provider returned a recognizable DynDNS code.
		// The router response still uses the existing DynDNS status aggregation.
		switch {
		case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
			providerResult.Error = fmt.Sprintf("provider returned HTTP %d", resp.StatusCode)
		case readErr != nil:
			providerResult.Error = "could not read provider response"
		case webhook != nil && providerResult.Status == "good":
			providerResult.setAddresses(p.Uri, query.IpAddr, ip6addr)
		}
		recordResult(providerResult)
	}

	w.Header().Set(tracker.HeaderStatus, tracker.FinalStatus)
	fmt.Fprintln(w, tracker.FinalStatus)
	if webhook != nil {
		webhook.enqueueUpdate(results)
	}
}

func responseWithError(w http.ResponseWriter, statusCode int, statusText string, infoMessage string) {
	if infoMessage != "" {
		log.Println(infoMessage)
		w.Header().Set("Error-Message", infoMessage)
	}
	w.Header().Set(statusText, statusText)
	http.Error(w, statusText, statusCode)
}

// endregion
