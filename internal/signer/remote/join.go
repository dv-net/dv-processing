package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/api/signer/v1/signerv1connect"
	"github.com/dv-net/dv-signer/pkg/joincode"
)

// ClientCertificate loads the client certificate of processing, creating a new key and a
// self-signed certificate if neither file exists. The key never leaves this host:
// dv-signer only learns the pin of the certificate (Join). The certificate validity is
// not checked by dv-signer (pin only), so it is long-lived.
func ClientCertificate(certFile, keyFile string) (cert tls.Certificate, created bool, err error) {
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	switch {
	case certErr == nil && keyErr == nil:
		cert, err = tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return tls.Certificate{}, false, fmt.Errorf("load client certificate: %w", err)
		}
		return cert, false, nil
	case !errors.Is(certErr, fs.ErrNotExist) || !errors.Is(keyErr, fs.ErrNotExist):
		return tls.Certificate{}, false, fmt.Errorf("only one of %s and %s exists: remove it or restore the other", certFile, keyFile)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, false, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, false, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "dv-processing"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(100, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, false, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, false, err
	}

	for _, dir := range []string{filepath.Dir(certFile), filepath.Dir(keyFile)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return tls.Certificate{}, false, err
		}
	}
	// O_EXCL: never overwrite a key that appeared meanwhile.
	if err := writeNew(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return tls.Certificate{}, false, err
	}
	if err := writeNew(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, false, err
	}

	cert, err = tls.LoadX509KeyPair(certFile, keyFile)
	return cert, true, err
}

func writeNew(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Join registers cert in dv-signer with a join code and returns the signer identity.
// The server is trusted by the pin in the code, so the identity it returns is the one
// to put in the config.
func Join(ctx context.Context, code joincode.Code, cert tls.Certificate, timeout time.Duration) (*signerv1.JoinResponse, error) {
	hc := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:     PinnedTLS(cert, code.ServerPin[:]),
			ForceAttemptHTTP2:   true,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	defer hc.CloseIdleConnections()

	client := signerv1connect.NewSignerServiceClient(hc, "https://"+code.Addr)
	resp, err := client.Join(ctx, connect.NewRequest(&signerv1.JoinRequest{Secret: code.Secret}))
	if err != nil {
		return nil, joinError(err, code.Addr)
	}
	if len(resp.Msg.IdentityPublicKey) != 32 {
		return nil, errors.New("dv-signer returned no identity key: is its vault initialized?")
	}
	return resp.Msg, nil
}

func joinError(err error, addr string) error {
	switch connect.CodeOf(err) {
	case connect.CodePermissionDenied:
		return fmt.Errorf("dv-signer refused the code: it is used, expired, or the signer was restarted; "+
			"create a new one with dv-signer admin join-token (%w)", err)
	case connect.CodeAlreadyExists:
		return fmt.Errorf("dv-signer already has a client with this name: remove it (dv-signer admin remove-client) "+
			"or create the code with --replace (%w)", err)
	case connect.CodeFailedPrecondition:
		return fmt.Errorf("dv-signer vault is not initialized: run dv-signer admin init (%w)", err)
	case connect.CodeUnavailable, connect.CodeUnknown, connect.CodeDeadlineExceeded:
		return fmt.Errorf("can not reach dv-signer at %s: check the address, that it is running and the firewall; "+
			"a code that is used or expired also ends the connection (%w)", addr, err)
	default:
		return fmt.Errorf("join dv-signer at %s: %w", addr, err)
	}
}
