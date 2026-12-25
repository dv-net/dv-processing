package ton

import (
	"crypto/sha256"
	"encoding/binary"
)

// bitBuilder accumulates cell data bits, most significant bit first.
// A TON cell holds at most 1023 bits; callers here build far smaller cells.
type bitBuilder struct {
	buf []byte
	n   int
}

func (b *bitBuilder) putUint(v uint64, width int) {
	for i := width - 1; i >= 0; i-- {
		if b.n%8 == 0 {
			b.buf = append(b.buf, 0)
		}
		if (v>>uint(i))&1 == 1 {
			b.buf[b.n/8] |= 0x80 >> (b.n % 8)
		}
		b.n++
	}
}

func (b *bitBuilder) putBytes(p []byte) {
	for _, x := range p {
		b.putUint(uint64(x), 8)
	}
}

// cellRef is what a parent cell needs to know about a child: its representation hash and depth.
type cellRef struct {
	hash  [32]byte
	depth uint16
}

// cellHash computes the representation hash of an ordinary (non-exotic, level 0) cell.
// See TON whitepaper / tvm.pdf, section 3.1.4–3.1.5.
func cellHash(data bitBuilder, refs ...cellRef) cellRef {
	repr := make([]byte, 0, 2+len(data.buf)+len(refs)*(2+32))

	// d1 = refs_count + 8*exotic + 32*level; d2 = ceil(bits/8) + floor(bits/8)
	repr = append(repr, byte(len(refs)), byte(data.n/8+(data.n+7)/8)) //nolint:gosec

	start := len(repr)
	repr = append(repr, data.buf...)
	if data.n%8 != 0 {
		// completion tag: a single 1 bit followed by zeros up to the byte boundary
		repr[start+data.n/8] |= 0x80 >> (data.n % 8)
	}

	var depth uint16
	for _, r := range refs {
		repr = binary.BigEndian.AppendUint16(repr, r.depth)
		depth = max(depth, r.depth+1)
	}
	for _, r := range refs {
		repr = append(repr, r.hash[:]...)
	}

	return cellRef{hash: sha256.Sum256(repr), depth: depth}
}
