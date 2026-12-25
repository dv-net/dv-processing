package eproxy

import (
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
	trxv2 "github.com/dv-net/dv-proto/gen/go/eproxy/transactions/v2"
)

// normalizeTransactions rewrites addresses of TON transactions into the form wallets are stored in.
//
// The TON explorer returns raw addresses ("0:<hex>"), while wallets are stored user-friendly
// and non-bounceable (UQ…/0Q…). Without it no TON deposit would match a stored wallet and every
// address comparison downstream (confirmations, refund senders) would fail.
// Asset identifiers (jetton masters) are kept as is.
func (s *Service) normalizeTransactions(blockchain wconstants.BlockchainType, txs ...*trxv2.Transaction) {
	if blockchain != wconstants.BlockchainTypeTON {
		return
	}

	for _, tx := range txs {
		if tx == nil {
			continue
		}
		s.normalizeTONAddress(tx.AddressFrom)
		s.normalizeTONAddress(tx.AddressTo)
		if data := tx.GetAdditionalData().GetTon(); data != nil {
			s.normalizeTONAddress(&data.Account)
		}
		for _, ev := range tx.Events {
			if ev == nil {
				continue
			}
			s.normalizeTONAddress(ev.AddressFrom)
			s.normalizeTONAddress(ev.AddressTo)
		}
	}
}

// normalizeTONAddress normalizes the address in place, leaving unparsable values untouched.
func (s *Service) normalizeTONAddress(addr *string) {
	if addr == nil || *addr == "" {
		return
	}
	if normalized, err := s.ton.NormalizeAddress(*addr); err == nil {
		*addr = normalized
	}
}
