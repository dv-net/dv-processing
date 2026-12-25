package ton

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/binary"
	"fmt"
)

const hardenedOffset uint32 = 0x80000000

// deriveEd25519 derives an ed25519 private key from a BIP39 seed according to SLIP-0010.
// ed25519 supports hardened derivation only, so every index in path is hardened;
// indexes must be passed without the hardened offset.
func deriveEd25519(seed []byte, path []uint32) (ed25519.PrivateKey, error) {
	mac := hmac.New(sha512.New, []byte("ed25519 seed"))
	mac.Write(seed)
	sum := mac.Sum(nil)
	key, chainCode := sum[:32], sum[32:]

	for _, index := range path {
		if index >= hardenedOffset {
			return nil, fmt.Errorf("derivation index %d out of range", index)
		}

		data := make([]byte, 0, 37)
		data = append(data, 0x00)
		data = append(data, key...)
		data = binary.BigEndian.AppendUint32(data, index|hardenedOffset)

		mac = hmac.New(sha512.New, chainCode)
		mac.Write(data)
		sum = mac.Sum(nil)
		key, chainCode = sum[:32], sum[32:]
	}

	return ed25519.NewKeyFromSeed(key), nil
}
