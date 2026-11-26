package ton

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
)

const (
	tagBounceable    byte = 0x11
	tagNonBounceable byte = 0x51
	tagTestOnly      byte = 0x80

	friendlyAddressLen = 48 // base64 of 36 bytes
)

var ErrInvalidAddress = errors.New("invalid ton address")

// Address is a TON internal address (std address without anycast).
type Address struct {
	Workchain  int8
	Hash       [32]byte
	Bounceable bool
	TestOnly   bool
}

// Equal compares the account identity only: user-friendly flags are a presentation detail.
func (a Address) Equal(o Address) bool {
	return a.Workchain == o.Workchain && a.Hash == o.Hash
}

// String returns the user-friendly url-safe base64 form (EQ…/UQ…/kQ…/0Q…).
func (a Address) String() string {
	tag := tagNonBounceable
	if a.Bounceable {
		tag = tagBounceable
	}
	if a.TestOnly {
		tag |= tagTestOnly
	}

	b := make([]byte, 0, 36)
	b = append(b, tag, byte(a.Workchain)) //nolint:gosec // two's complement int8 by design
	b = append(b, a.Hash[:]...)
	b = binary.BigEndian.AppendUint16(b, crc16XModem(b))

	return base64.URLEncoding.EncodeToString(b)
}

// RawString returns the raw form "<workchain>:<hex hash>".
func (a Address) RawString() string {
	return strconv.Itoa(int(a.Workchain)) + ":" + hex.EncodeToString(a.Hash[:])
}

// ParseAddress parses both user-friendly (standard or url-safe base64) and raw addresses.
// For raw addresses the Bounceable and TestOnly flags are unknown and left false.
func ParseAddress(s string) (Address, error) {
	if strings.Contains(s, ":") {
		return parseRawAddress(s)
	}
	return parseFriendlyAddress(s)
}

func parseFriendlyAddress(s string) (Address, error) {
	if len(s) != friendlyAddressLen {
		return Address{}, ErrInvalidAddress
	}

	s = strings.NewReplacer("-", "+", "_", "/").Replace(s)
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != 36 {
		return Address{}, ErrInvalidAddress
	}

	if binary.BigEndian.Uint16(b[34:]) != crc16XModem(b[:34]) {
		return Address{}, ErrInvalidAddress
	}

	var addr Address
	tag := b[0]
	if tag&tagTestOnly != 0 {
		addr.TestOnly = true
		tag &^= tagTestOnly
	}
	switch tag {
	case tagBounceable:
		addr.Bounceable = true
	case tagNonBounceable:
	default:
		return Address{}, ErrInvalidAddress
	}

	addr.Workchain = int8(b[1]) //nolint:gosec // two's complement int8 by design
	copy(addr.Hash[:], b[2:34])

	return addr, nil
}

func parseRawAddress(s string) (Address, error) {
	wcPart, hashPart, ok := strings.Cut(s, ":")
	if !ok || len(hashPart) != 64 {
		return Address{}, ErrInvalidAddress
	}

	wc, err := strconv.ParseInt(wcPart, 10, 8)
	if err != nil {
		return Address{}, ErrInvalidAddress
	}

	var addr Address
	if _, err := hex.Decode(addr.Hash[:], []byte(hashPart)); err != nil {
		return Address{}, ErrInvalidAddress
	}
	addr.Workchain = int8(wc)

	return addr, nil
}

// crc16XModem: poly 0x1021, init 0x0000, no reflection.
func crc16XModem(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
