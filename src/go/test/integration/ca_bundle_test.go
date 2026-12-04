package integration

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCABundleChanges(t *testing.T) {
	binary := buildMultiplexer(t)
	initial := makeTestCABundle(t, 1)
	updated := makeTestCABundle(t, 2)

	t.Run("changed bundle triggers shutdown", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "certificates.crt")
		writeTestCABundle(t, path, initial)
		baseURL := startMultiplexer(t, binary, caBundleTestConfig(path, "20ms"))
		client := &http.Client{Timeout: time.Second}
		if status, _, _ := get(t, client, baseURL+"/health"); status != http.StatusOK {
			t.Fatalf("initial HTTP status = %d, want 200", status)
		}

		// Check that writing the same bundle or temporarily removing valid certificates keeps the service available.
		for _, data := range [][]byte{initial, []byte("not a certificate bundle\n")} {
			writeTestCABundle(t, path, data)
			time.Sleep(70 * time.Millisecond)
			if status, _, _ := get(t, client, baseURL+"/health"); status != http.StatusOK {
				t.Fatalf("HTTP status after writing an unchanged or invalid bundle = %d, want 200", status)
			}
		}

		writeTestCABundle(t, path, updated)
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
			response, err := client.Get(baseURL + "/health")
			if err != nil {
				return
			}
			response.Body.Close()
		}
		t.Fatal("server continued accepting requests after a valid CA bundle change")
	})

	t.Run("zero disables checks", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "certificates.crt")
		writeTestCABundle(t, path, initial)
		baseURL := startMultiplexer(t, binary, caBundleTestConfig(path, "0"))
		writeTestCABundle(t, path, updated)
		client := &http.Client{Timeout: time.Second}
		if status, _, _ := get(t, client, baseURL+"/health"); status != http.StatusOK {
			t.Fatalf("HTTP status with monitoring disabled = %d, want 200", status)
		}
	})
}

func caBundleTestConfig(path, interval string) []string {
	return []string{
		"USER_PASSWORD=fictional-router-password",
		`PROVIDERS=[{"uri":"http://127.0.0.1/unused"}]`,
		"NOTIFICATION_WEBHOOK_URL=",
		"SSL_CERT_FILE=" + path,
		"CA_BUNDLE_CHECK_INTERVAL=" + interval,
	}
}

func makeTestCABundle(t *testing.T, serial int64) []byte {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeTestCABundle(t *testing.T, path string, contents []byte) {
	t.Helper()
	// Update the path atomically, as host CA tooling does when replacing the bundle.
	temporary := path + ".new"
	if err := os.WriteFile(temporary, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temporary, path); err != nil {
		t.Fatal(err)
	}
}
