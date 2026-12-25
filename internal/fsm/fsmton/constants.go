package fsmton

import (
	"errors"
	"fmt"
	"time"
)

const (
	stageBeforeSending = "before_sending"
	stageSending       = "sending"
	stageAfterSending  = "after_sending"
)

// the step names are the same as of the EVM blockchains: the merchant shows them
const (
	stepValidateRequest                          = "validate_request"
	stepSendBaseAssetForBurn                     = "send_base_asset_for_burn"
	stepWaitingSendBaseAssetForBurnConfirmations = "waiting_send_base_asset_for_burn_confirmations"
	stepSending                                  = "sending"
	stepWaitingForTheFirstConfirmation           = "waiting_for_the_first_confirmation"
	stepWaitingConfirmations                     = "waiting_confirmations"
	stepSendSuccessEvent                         = "send_success_event"
)

var exitOnFailedSteps = map[string][]string{
	stageBeforeSending: {stepValidateRequest, stepSendBaseAssetForBurn},
	stageSending:       {stepSending},
}

const (
	// pollInterval of a sent message: a masterchain block is made every few seconds at most
	pollInterval = 2 * time.Second
	// maxAttempts to send a message which expires without being executed
	maxAttempts = 10
)

var errFailedTransfer = errors.New("failed transfer")

func newErrFailedTransfer(err error) error {
	return fmt.Errorf("%w: %w", errFailedTransfer, err)
}
