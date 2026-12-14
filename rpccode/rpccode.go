package rpccode

import (
	"errors"
	"fmt"
)

type RPCCode uint32

// String returns the string representation of the RPC code.
func (c RPCCode) String() string { return fmt.Sprintf("%d", c) }

const (
	RPCCodeNotEnoughResources    RPCCode = 3000
	RPCCodeAddressIsTaken        RPCCode = 3001
	RPCCodeMaxFeeExceeded        RPCCode = 3002
	RPCCodeServiceUnavailable    RPCCode = 3003
	RPCCodeNotEnoughBalance      RPCCode = 3004
	RPCCodeSignerLocked          RPCCode = 3005
	RPCCodeSignerUnavailable     RPCCode = 3006
	RPCCodeColdListNotActive     RPCCode = 3007
	RPCCodeOwnerMigrating        RPCCode = 3008
	RPCCodeBlockchainIsDisabled  RPCCode = 4000
	RPCCodeAddressEmptyBalance   RPCCode = 4001
	RPCCodeColdWalletNotAttested RPCCode = 4002
	RPCCodeTwoFactorRequired     RPCCode = 5000
	RPCCodeTwoFactorInvalid      RPCCode = 5001
	RPCCodeRefundSourceInvalid   RPCCode = 5002
	RPCCodeRefundAlreadyExists   RPCCode = 5003
	RPCCodeTransferNotCancelable RPCCode = 5004
	RPCCodeRefundInsufficientFee RPCCode = 5005
	RPCCodeKeysInSigner          RPCCode = 5006
	RPCCodeTwoFactorLocked       RPCCode = 5007
	RPCCodeTwoFactorInSigner     RPCCode = 5008
)

var RPCCodes = map[RPCCode]error{
	RPCCodeNotEnoughResources:    errors.New("not enough resources"),
	RPCCodeAddressIsTaken:        errors.New("the address is occupied by another transaction"),
	RPCCodeMaxFeeExceeded:        errors.New("max fee value exceeded"),
	RPCCodeBlockchainIsDisabled:  errors.New("blockchain is disabled"),
	RPCCodeAddressEmptyBalance:   errors.New("address empty balance"),
	RPCCodeNotEnoughBalance:      errors.New("not enough balance"),
	RPCCodeServiceUnavailable:    errors.New("service unavailable"),
	RPCCodeSignerLocked:          errors.New("signer vault is locked"),
	RPCCodeSignerUnavailable:     errors.New("signer is unavailable"),
	RPCCodeColdListNotActive:     errors.New("the changed cold wallet list is not active yet"),
	RPCCodeOwnerMigrating:        errors.New("the owner is being moved to dv-signer, retry later"),
	RPCCodeColdWalletNotAttested: errors.New("the destination is not on the cold wallet list attested by dv-signer"),
	RPCCodeTwoFactorRequired:     errors.New("two-factor authentication is required"),
	RPCCodeTwoFactorInvalid:      errors.New("two-factor authentication is invalid"),
	RPCCodeRefundSourceInvalid:   errors.New("refund source is invalid"),
	RPCCodeRefundAlreadyExists:   errors.New("refund already exists"),
	RPCCodeTransferNotCancelable: errors.New("transfer is not cancelable"),
	RPCCodeRefundInsufficientFee: errors.New("not enough native coin on the address to pay the refund fee"),
	RPCCodeKeysInSigner:          errors.New("owner keys are kept in dv-signer: they are exported only on the signer host"),
	RPCCodeTwoFactorLocked:       errors.New("too many wrong two-factor codes, try again later"),
	RPCCodeTwoFactorInSigner:     errors.New("two-factor authentication of the owner is kept in dv-signer: it is reset only on the signer host"),
}

func GetErrorByCode(code RPCCode) error {
	err, ok := RPCCodes[code]
	if !ok {
		return fmt.Errorf("error not found for code %d", code)
	}
	return err
}
