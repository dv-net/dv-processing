// Package remote signs through dv-signer: SignerService over TLS 1.3 with a client
// certificate, the server pinned by its public key (no CA on either side). Keys never reach processing: it
// sends unsigned transactions and the derivations of the keys, dv-signer checks them
// against its policy and signs.
package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	"connectrpc.com/connect"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/dv-signer/api/signer/v1/signerv1connect"
	"github.com/google/uuid"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// KeyIDs finds the dv-signer key of an owner (owner_signer_keys).
type KeyIDs interface {
	// KeyID returns the key of the owner or signer.ErrNoKey.
	KeyID(ctx context.Context, ownerID uuid.UUID) (string, error)
}

// Signer implements signer.Signer with dv-signer.
type Signer struct {
	client   signerv1connect.SignerServiceClient
	identity ed25519.PublicKey
	keys     KeyIDs
	timeout  time.Duration
	// evmChainIDs and ton: see Networks.
	evmChainIDs map[wconstants.BlockchainType]uint64
	ton         bool
}

// Networks are the blockchains whose processing wallets are bound in dv-signer only when
// they are enabled; the others always are.
type Networks struct {
	// EVMChainIDs are the chain ids of the enabled EVM blockchains.
	EVMChainIDs map[wconstants.BlockchainType]uint64
	// TON is enabled: dv-signer must have "ton" in networks.enabled.
	TON bool
}

var _ signer.Signer = (*Signer)(nil)

// New connects nothing yet: the first call dials dv-signer.
func New(conf config.Signer, keys KeyIDs, networks Networks) (*Signer, error) {
	identity, err := conf.Identity()
	if err != nil {
		return nil, err
	}

	tlsConf, err := tlsConfig(conf)
	if err != nil {
		return nil, err
	}

	httpClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     tlsConf,
			ForceAttemptHTTP2:   true,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: 16,
		},
	}

	return &Signer{
		client:      signerv1connect.NewSignerServiceClient(httpClient, "https://"+conf.Addr),
		identity:    identity,
		keys:        keys,
		timeout:     conf.Timeout,
		evmChainIDs: networks.EVMChainIDs,
		ton:         networks.TON,
	}, nil
}

// tlsConfig presents the client certificate registered in dv-signer and verifies the
// server only by the pin of its public key: dv-signer uses a self-signed certificate,
// there is no CA.
func tlsConfig(conf config.Signer) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(conf.CertFile, conf.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("signer: load client certificate: %w", err)
	}
	pin, err := hex.DecodeString(conf.ServerPin)
	if err != nil || len(pin) != sha256.Size {
		return nil, errors.New("signer: server_pin must be a hex sha256")
	}
	return PinnedTLS(cert, pin), nil
}

// PinnedTLS is TLS 1.3 with the client certificate cert, trusting the server only if
// sha256 of its SubjectPublicKeyInfo equals pin. The standard chain and name checks are
// off (there is no CA); the pin is checked in VerifyConnection instead, which runs on
// every handshake, resumed ones included. The handshake proves that the server holds
// the key of the pinned certificate.
func PinnedTLS(cert tls.Certificate, pin []byte) *tls.Config {
	pin = bytes.Clone(pin)
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{cert},
		InsecureSkipVerify: true, //nolint:gosec // the server is verified by pin in VerifyConnection
		NextProtos:         []string{"h2", "http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("signer: no server certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			if !bytes.Equal(sum[:], pin) {
				return errors.New("signer: server certificate is not pinned (wrong signer.server_pin, or another server at signer.addr)")
			}
			return nil
		},
	}
}

func (s *Signer) call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, s.timeout)
}

func (s *Signer) keyID(ctx context.Context, ownerID uuid.UUID) (string, error) {
	keyID, err := s.keys.KeyID(ctx, ownerID)
	if err != nil {
		return "", fmt.Errorf("signer key of owner %s: %w", ownerID, err)
	}
	return keyID, nil
}

// Check compares dv-signer with the config: the identity key and the EVM networks.
func (s *Signer) Check(ctx context.Context) error {
	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.Status(ctx, connect.NewRequest(&signerv1.StatusRequest{}))
	if err != nil {
		return wrapError("status", err)
	}

	if id := resp.Msg.GetIdentityPublicKey(); len(id) > 0 && !bytes.Equal(id, s.identity) {
		return errors.New("signer: dv-signer identity key differs from signer.identity_public_key")
	}

	for blockchain, chainID := range s.evmChainIDs {
		if !slices.Contains(resp.Msg.GetEvmChainIds(), chainID) {
			return fmt.Errorf("signer: dv-signer has no EVM chain id %d (%s) in networks.evm_chain_ids", chainID, blockchain)
		}
	}

	return nil
}

// State returns the vault state of dv-signer.
func (s *Signer) State(ctx context.Context) (signerv1.VaultState, error) {
	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.Status(ctx, connect.NewRequest(&signerv1.StatusRequest{}))
	if err != nil {
		return signerv1.VaultState_VAULT_STATE_UNSPECIFIED, wrapError("status", err)
	}
	return resp.Msg.GetState(), nil
}

// Ready implements signer.Signer: the owner must have a dv-signer key (ErrNoKey), and
// dv-signer must be reachable with an unlocked vault (the vault is shared by all keys).
func (s *Signer) Ready(ctx context.Context, ownerID uuid.UUID) error {
	if _, err := s.keyID(ctx, ownerID); err != nil {
		return err
	}
	state, err := s.State(ctx)
	if err != nil {
		return err
	}
	if state != signerv1.VaultState_VAULT_STATE_UNLOCKED {
		return fmt.Errorf("%w (%s)", signer.ErrLocked, state)
	}
	return nil
}

// wrapError classifies a dv-signer error: retryable (signer.ErrUnavailable), a policy
// refusal (*signer.PolicyError) or other.
func wrapError(method string, err error) error {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return fmt.Errorf("signer %s: %w: %w", method, signer.ErrUnavailable, err)
	}

	switch ce.Code() { //nolint:exhaustive // the rest are not retryable
	case connect.CodePermissionDenied:
		for _, d := range ce.Details() {
			msg, derr := d.Value()
			if derr != nil {
				continue
			}
			if pv, ok := msg.(*signerv1.PolicyViolation); ok {
				return fmt.Errorf("signer %s: %w", method, &signer.PolicyError{Rule: pv.GetRule(), Detail: pv.GetDetail()})
			}
		}
		return fmt.Errorf("signer %s: %w", method, err)
	case connect.CodeFailedPrecondition, connect.CodeUnavailable, connect.CodeDeadlineExceeded,
		connect.CodeResourceExhausted, connect.CodeAborted, connect.CodeCanceled:
		return fmt.Errorf("signer %s: %w: %w", method, signer.ErrUnavailable, err)
	default:
		return fmt.Errorf("signer %s: %w", method, err)
	}
}
