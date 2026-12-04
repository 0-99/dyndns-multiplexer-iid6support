package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"log"
	"os"
	"time"
)

func startCABundleWatch(ctx context.Context, stop context.CancelFunc) {
	value := os.Getenv("CA_BUNDLE_CHECK_INTERVAL")
	if value == "" {
		return
	}
	interval, err := time.ParseDuration(value)
	if err != nil || interval < 0 {
		log.Print("CA bundle monitoring disabled: CA_BUNDLE_CHECK_INTERVAL must be 0 or a positive Go duration")
		return
	}
	if interval == 0 {
		return
	}

	path := os.Getenv("SSL_CERT_FILE")
	if path == "" {
		path = "/etc/ssl/certs/ca-certificates.crt"
	}
	// Capture the baseline before the first outgoing HTTPS request can cache the current roots.
	initial, err := caBundleDigest(path)
	if err != nil {
		log.Printf("Initial CA bundle check failed: %v", err)
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, err := caBundleDigest(path)
				if err != nil {
					// Keep serving with the existing roots while the mounted bundle is unavailable.
					log.Printf("CA bundle check failed: %v", err)
					continue
				}
				if current != initial {
					log.Print("CA bundle changed; shutting down so the next start loads the new certificates")
					stop()
					return
				}
			}
		}
	}()
}

func caBundleDigest(path string) ([sha256.Size]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return [sha256.Size]byte{}, fmt.Errorf("%s contains no valid PEM certificates", path)
	}
	return sha256.Sum256(data), nil
}
