package signer

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// SecondFactor is the TOTP of one owner kept in dv-signer: the secret never reaches
// processing after enrollment, dv-signer checks the codes (failure limit, lockout, a
// time step accepted once by actions).
//
// A wrong, replayed or locked code is a *PolicyError with the rules TOTPInvalid,
// TOTPReplayed, TOTPLocked; a TOTP that is not enrolled or not confirmed - TOTPNotEnrolled,
// TOTPNotConfirmed. A locked vault is ErrLocked.
type SecondFactor interface {
	Status(ctx context.Context) (TOTPStatus, error)
	// Enroll returns the base32 secret waiting for confirmation, creating one if there is
	// none. It fails with TOTPAlreadyConfirmed once the TOTP is confirmed.
	Enroll(ctx context.Context, account string) (string, error)
	Confirm(ctx context.Context, code string) error
	// Verify checks a code for an action outside dv-signer (merchant settings, address
	// book). It does not consume the code.
	Verify(ctx context.Context, code string) error
	// ApproveWithdrawal approves one transfer to any address: signing the transfer with
	// the same request id is allowed only for this destination, asset and at most this
	// amount. A repeat with the same parameters returns the existing approval.
	ApproveWithdrawal(ctx context.Context, w Withdrawal) (time.Time, error)
	// AttestColdWallets replaces the cold wallet list of the dv-signer chain of the
	// blockchain (ColdListChain) after checking the code and returns it signed.
	AttestColdWallets(ctx context.Context, blockchain wconstants.BlockchainType, addresses []string, code string) (*ColdList, error)
	// AttestColdWalletsBatch is AttestColdWallets for several dv-signer chains with one
	// code: the code is checked once, all lists or none change. The lists are returned
	// in the order of the request, each dv-signer chain at most once. Several chains
	// may only remove addresses (each list carries Current): an added address fails
	// with ErrColdBatchAdds. Several chains need dv-signer 0.0.1-RC03 or later, an older
	// one fails with ErrColdBatchUnsupported.
	AttestColdWalletsBatch(ctx context.Context, lists []ColdWallets, code string) ([]*ColdList, error)
}

// ColdWallets is the full new cold wallet list of the dv-signer chain of Blockchain
// (ColdListChain): for EVM - the cold wallets of all EVM blockchains.
type ColdWallets struct {
	Blockchain wconstants.BlockchainType
	Addresses  []string
	// Current is the current list of the chain as dv-signer attested it (ColdList.Raw),
	// nil if there is none. dv-signer needs it to check that a batch of several chains
	// only removes addresses.
	Current []byte
}

var (
	// ErrColdBatchUnsupported: dv-signer attests one chain per code only.
	ErrColdBatchUnsupported = errors.New("dv-signer can not change the cold wallets of several chain families (EVM, Tron, Bitcoin, ...) with one code: update dv-signer to 0.0.1-RC03 or later")
	// ErrColdBatchAdds: one code may only remove cold wallets of several chain families.
	ErrColdBatchAdds = errors.New("one code may only remove cold wallets of several chain families (EVM, Tron, Bitcoin, ...): add cold wallets with a code per family")
)

// Rules of cold list refusals by dv-signer.
const (
	ColdListBatchAdds    = "cold_list.batch_adds"
	ColdListBatchCurrent = "cold_list.batch_current"
	ColdListStaleVersion = "cold_list.stale_version"
)

// TOTPState is the TOTP state of a dv-signer key.
type TOTPState int

const (
	TOTPNone TOTPState = iota
	TOTPPending
	TOTPConfirmed
)

// TOTPStatus is the TOTP state of a dv-signer key.
type TOTPStatus struct {
	State TOTPState
	// LockedUntil is set while wrong codes lock the TOTP.
	LockedUntil time.Time
}

// Rules of TOTP refusals by dv-signer.
const (
	TOTPInvalid          = "totp.invalid"
	TOTPReplayed         = "totp.replayed"
	TOTPLocked           = "totp.locked"
	TOTPNotEnrolled      = "totp.not_enrolled"
	TOTPNotConfirmed     = "totp.not_confirmed"
	TOTPAlreadyConfirmed = "totp.already_confirmed"
)

// Withdrawal is a transfer to an external address approved with a TOTP code.
type Withdrawal struct {
	// RequestID is the transfer id: the sign context of the transfer carries it.
	RequestID  string
	Blockchain wconstants.BlockchainType
	// From is the derivation of the sender (a hot wallet).
	From        Derivation
	Destination string
	// Token is the contract of an EVM or TRC-20 token, empty for the native coin.
	Token string
	// Amount in the smallest units: the most the transaction may send.
	Amount *big.Int
	Code   string
}
