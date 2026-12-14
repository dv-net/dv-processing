package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// Signer is the connection to dv-signer: it keeps the owners' keys and signs every
// transaction. Processing has no local signing.
type Signer struct {
	// Mode is kept only to refuse configs written for the removed local mode.
	Mode              string        `yaml:"mode" usage:"deprecated: only remote is supported (the local mode with mnemonics in processing was removed)" example:"remote"`
	Addr              string        `yaml:"addr" usage:"dv-signer address (host:port), TLS 1.3 with a client certificate; set by dv-processing signer join" example:"signer.internal:9443"`
	CAFile            string        `yaml:"ca_file" usage:"deprecated, not used: dv-signer is verified by server_pin only"`
	ServerPin         string        `yaml:"server_pin" usage:"hex sha256 of the dv-signer server certificate SubjectPublicKeyInfo" example:"9f86d0...(64 hex)"`
	CertFile          string        `yaml:"cert_file" usage:"client certificate for dv-signer (PEM)" example:"/etc/dv-processing/signer/client.pem"`
	KeyFile           string        `yaml:"key_file" usage:"client private key for dv-signer (PEM), mode 0600" example:"/etc/dv-processing/signer/client.key"`
	IdentityPublicKey string        `yaml:"identity_public_key" usage:"dv-signer identity Ed25519 public key, hex (dv-signer admin status)" example:"3b6a27bc...(64 hex)"`
	Timeout           time.Duration `yaml:"timeout" default:"30s" usage:"timeout of one dv-signer call" example:"30s"`
}

// Identity returns the configured identity public key.
func (s *Signer) Identity() (ed25519.PublicKey, error) {
	key, err := hex.DecodeString(s.IdentityPublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("signer.identity_public_key must be 32 bytes in hex")
	}
	return key, nil
}

func (s *Signer) Validate() error {
	if s.Mode != "" && s.Mode != "remote" {
		return fmt.Errorf("signer.mode %q is not supported: the local mode was removed, owners are signed by dv-signer (remove signer.mode)", s.Mode)
	}

	for name, v := range map[string]string{
		"signer.addr": s.Addr, "signer.cert_file": s.CertFile, "signer.key_file": s.KeyFile,
	} {
		if v == "" {
			return fmt.Errorf("%s is required: processing signs through dv-signer (connect it: dv-processing signer join <code>)", name)
		}
	}

	if pin, err := hex.DecodeString(s.ServerPin); err != nil || len(pin) != 32 {
		return errors.New("signer.server_pin must be a hex sha256 (64 characters)")
	}

	if _, err := s.Identity(); err != nil {
		return err
	}

	if s.Timeout <= 0 {
		return errors.New("signer.timeout must be positive")
	}

	return nil
}
