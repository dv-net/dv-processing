package remote

import (
	"crypto/sha256"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// The client trusts the server only by pin: a self-signed server certificate with the
// right pin is accepted, any other is refused; the client certificate reaches the server.
func TestPinnedTLS(t *testing.T) {
	dir := t.TempDir()
	cert, created, err := ClientCertificate(filepath.Join(dir, "s", "client.pem"), filepath.Join(dir, "s", "client.key"))
	if err != nil || !created {
		t.Fatal(err, created)
	}
	again, created, err := ClientCertificate(filepath.Join(dir, "s", "client.pem"), filepath.Join(dir, "s", "client.key"))
	if err != nil || created || !again.Leaf.Equal(cert.Leaf) {
		t.Fatal("existing certificate not reused", err, created)
	}

	var gotClient [32]byte
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClient = sha256.Sum256(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()

	serverPin := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	get := func(pin []byte) error {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: PinnedTLS(cert, pin)}}
		resp, err := c.Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}

	if err := get(serverPin[:]); err != nil {
		t.Fatalf("pinned server refused: %v", err)
	}
	if gotClient != sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo) {
		t.Fatal("server did not get the client certificate")
	}
	wrong := serverPin
	wrong[0] ^= 1
	if err := get(wrong[:]); err == nil {
		t.Fatal("server with another pin accepted")
	}
}
