package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/fbsobreira/gotron-sdk/pkg/proto/core"
	"google.golang.org/protobuf/proto"

	"github.com/dv-net/dv-processing/internal/signer"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/pkg/walletsdk/wconstants"
)

// SignEVM implements signer.Signer.
func (s *Signer) SignEVM(ctx context.Context, req signer.EVMRequest) (*types.Transaction, error) {
	keyID, err := s.keyID(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	if req.Tx.ChainId() == nil || req.Tx.ChainId().Sign() <= 0 || !req.Tx.ChainId().IsUint64() {
		return nil, fmt.Errorf("sign evm: invalid chain id %v", req.Tx.ChainId())
	}

	unsigned, err := req.Tx.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("sign evm: encode transaction: %w", err)
	}

	owned, err := signerpb.OwnedDestination(req.OwnedDestination)
	if err != nil {
		return nil, fmt.Errorf("sign evm: %w", err)
	}

	sc, err := signerpb.SignContext(keyID, req.Context)
	if err != nil {
		return nil, fmt.Errorf("sign evm: %w", err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.SignEVM(ctx, connect.NewRequest(&signerv1.SignEVMRequest{
		Ctx:              sc,
		ChainId:          req.Tx.ChainId().Uint64(),
		Sequence:         req.Sequence,
		UnsignedTx:       unsigned,
		OwnedDestination: owned,
	}))
	if err != nil {
		return nil, wrapError("sign evm", err)
	}

	signed := new(types.Transaction)
	if err := signed.UnmarshalBinary(resp.Msg.GetSignedTx()); err != nil {
		return nil, fmt.Errorf("sign evm: decode signed transaction: %w", err)
	}

	return signed, nil
}

// SignTron implements signer.Signer. raw_data is sent in the deterministic encoding:
// dv-signer refuses a non-canonical one.
func (s *Signer) SignTron(ctx context.Context, req signer.TronRequest) (*core.Transaction, error) {
	keyID, err := s.keyID(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req.Tx.GetRawData())
	if err != nil {
		return nil, fmt.Errorf("sign tron: encode raw_data: %w", err)
	}

	owned, err := signerpb.OwnedDestination(req.OwnedDestination)
	if err != nil {
		return nil, fmt.Errorf("sign tron: %w", err)
	}

	sc, err := signerpb.SignContext(keyID, req.Context)
	if err != nil {
		return nil, fmt.Errorf("sign tron: %w", err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.SignTron(ctx, connect.NewRequest(&signerv1.SignTronRequest{
		Ctx:              sc,
		Sequence:         req.Sequence,
		RawData:          raw,
		OwnedDestination: owned,
	}))
	if err != nil {
		return nil, wrapError("sign tron", err)
	}

	signed := new(core.Transaction)
	if err := proto.Unmarshal(resp.Msg.GetSignedTx(), signed); err != nil {
		return nil, fmt.Errorf("sign tron: decode signed transaction: %w", err)
	}

	return signed, nil
}

// SignTON implements signer.Signer. dv-signer rebuilds the body from what it parsed and
// refuses one that differs.
func (s *Signer) SignTON(ctx context.Context, req signer.TONRequest) ([]byte, error) {
	keyID, err := s.keyID(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	owned, err := signerpb.OwnedDestination(req.OwnedDestination)
	if err != nil {
		return nil, fmt.Errorf("sign ton: %w", err)
	}

	sc, err := signerpb.SignContext(keyID, req.Context)
	if err != nil {
		return nil, fmt.Errorf("sign ton: %w", err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.SignTON(ctx, connect.NewRequest(&signerv1.SignTONRequest{
		Ctx:              sc,
		Sequence:         req.Sequence,
		UnsignedBodyBoc:  req.UnsignedBody,
		OwnedDestination: owned,
	}))
	if err != nil {
		return nil, wrapError("sign ton", err)
	}

	return resp.Msg.GetSignedMessageBoc(), nil
}

// SignBitcoinLike implements signer.Signer. dv-signer builds the transaction itself from
// the inputs and outputs; processing compares the result with what it built.
func (s *Signer) SignBitcoinLike(ctx context.Context, req signer.BitcoinLikeRequest) ([]byte, error) {
	keyID, err := s.keyID(ctx, req.OwnerID)
	if err != nil {
		return nil, err
	}

	chain, err := signerpb.BlockchainChain(req.Blockchain)
	if err != nil {
		return nil, err
	}

	pbReq, err := bitcoinLikeRequest(ctx, chain, req)
	if err != nil {
		return nil, fmt.Errorf("sign %s: %w", req.Blockchain, err)
	}
	if pbReq.Ctx, err = signerpb.SignContext(keyID, req.Context); err != nil {
		return nil, fmt.Errorf("sign %s: %w", req.Blockchain, err)
	}

	ctx, cancel := s.call(ctx)
	defer cancel()

	resp, err := s.client.SignBitcoinLike(ctx, connect.NewRequest(pbReq))
	if err != nil {
		return nil, wrapError("sign "+req.Blockchain.String(), err)
	}

	return resp.Msg.GetSignedTx(), nil
}

// bitcoinLikeRequest converts the unsigned transaction. The wire format of BTC, LTC, BCH
// and DOGE is the same for unsigned transactions, so btcd decodes all of them.
func bitcoinLikeRequest(ctx context.Context, chain signerv1.Chain, req signer.BitcoinLikeRequest) (*signerv1.SignBitcoinLikeRequest, error) {
	var err error
	tx := new(wire.MsgTx)
	if err := tx.Deserialize(bytes.NewReader(req.UnsignedTx)); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}
	if len(req.Inputs) != len(tx.TxIn) {
		return nil, fmt.Errorf("%d inputs for %d transaction inputs", len(req.Inputs), len(tx.TxIn))
	}
	if len(req.Outputs) != len(tx.TxOut) {
		return nil, fmt.Errorf("%d outputs for %d transaction outputs", len(req.Outputs), len(tx.TxOut))
	}

	// signatures of P2PKH inputs do not commit to the amount: dv-signer takes it from the
	// previous transaction (except BCH, whose FORKID signatures commit to it)
	needPrevTx := chain != signerv1.Chain_CHAIN_BITCOIN_CASH
	prevTxs := make(map[string][]byte)

	out := &signerv1.SignBitcoinLikeRequest{
		Chain:    chain,
		Version:  tx.Version,
		LockTime: tx.LockTime,
		Inputs:   make([]*signerv1.TxInput, len(tx.TxIn)),
		Outputs:  make([]*signerv1.TxOutput, len(tx.TxOut)),
	}

	for i, in := range tx.TxIn {
		r := req.Inputs[i]
		derivation, err := signerpb.Derivation(&r.Derivation)
		if err != nil {
			return nil, fmt.Errorf("input %d: %w", i, err)
		}
		if r.Amount < 0 {
			return nil, fmt.Errorf("input %d: negative amount", i)
		}

		txid := in.PreviousOutPoint.Hash.String()
		input := &signerv1.TxInput{
			PrevTxid:   txid,
			PrevVout:   in.PreviousOutPoint.Index,
			Sequence:   in.Sequence,
			Derivation: derivation,
			Amount:     uint64(r.Amount),
		}

		if needPrevTx && txscript.IsPayToPubKeyHash(r.PkScript) {
			if input.PrevTx, err = prevTx(ctx, req.FetchPrevTx, prevTxs, txid); err != nil {
				return nil, fmt.Errorf("input %d: %w", i, err)
			}
		}

		out.Inputs[i] = input
	}

	if req.RefundSourceTx != "" {
		if out.RefundSource, err = refundSource(ctx, req.FetchPrevTx, prevTxs, req.RefundSourceTx); err != nil {
			return nil, fmt.Errorf("refund source: %w", err)
		}
	}

	for i, o := range tx.TxOut {
		if o.Value < 0 {
			return nil, fmt.Errorf("output %d: negative amount", i)
		}
		output := &signerv1.TxOutput{Amount: uint64(o.Value)}

		if owned := req.Outputs[i].Owned; owned != nil {
			derivation, err := signerpb.Derivation(owned)
			if err != nil {
				return nil, fmt.Errorf("output %d: %w", i, err)
			}
			output.To = &signerv1.TxOutput_Owned{Owned: derivation}
		} else {
			if req.Outputs[i].Address == "" {
				return nil, fmt.Errorf("output %d has no address", i)
			}
			output.To = &signerv1.TxOutput_Address{Address: req.Outputs[i].Address}
		}

		out.Outputs[i] = output
	}

	return out, nil
}

// refundSource gives dv-signer the proof of a deposit's sender: the deposit transaction
// and the transactions its inputs spend.
func refundSource(ctx context.Context, fetch func(context.Context, string) ([]byte, error), cache map[string][]byte, txid string) (*signerv1.RefundSource, error) {
	raw, err := prevTx(ctx, fetch, cache, txid)
	if err != nil {
		return nil, err
	}
	source := new(wire.MsgTx)
	if err := source.Deserialize(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("decode deposit %s: %w", txid, err)
	}

	src := &signerv1.RefundSource{SourceTx: raw}
	seen := make(map[string]bool)
	for _, in := range source.TxIn {
		prevID := in.PreviousOutPoint.Hash.String()
		if seen[prevID] {
			continue
		}
		seen[prevID] = true
		prev, err := prevTx(ctx, fetch, cache, prevID)
		if err != nil {
			return nil, fmt.Errorf("sender of deposit %s: %w", txid, err)
		}
		src.SenderPrevTxs = append(src.SenderPrevTxs, prev)
	}
	return src, nil
}

// prevTx fetches a previous transaction once per txid.
func prevTx(ctx context.Context, fetch func(context.Context, string) ([]byte, error), cache map[string][]byte, txid string) ([]byte, error) {
	if prev, ok := cache[txid]; ok {
		return prev, nil
	}
	if fetch == nil {
		return nil, errors.New("no FetchPrevTx: the previous transaction is needed")
	}
	prev, err := fetch(ctx, txid)
	if err != nil {
		return nil, err
	}
	cache[txid] = prev
	return prev, nil
}

// bindable tells whether processing wallets of the blockchain are bound in dv-signer (Networks).
func (s *Signer) bindable(blockchain wconstants.BlockchainType) bool {
	switch {
	case blockchain.IsEVM():
		_, ok := s.evmChainIDs[blockchain]
		return ok
	case blockchain == wconstants.BlockchainTypeTON:
		return s.ton
	default:
		return true
	}
}

// binding returns the processing wallet binding of a blockchain.
func (s *Signer) binding(blockchain wconstants.BlockchainType, sequence uint32) (*signerv1.ProcessingWalletBinding, error) {
	chain, err := signerpb.BlockchainChain(blockchain)
	if err != nil {
		return nil, err
	}

	if !s.bindable(blockchain) {
		return nil, fmt.Errorf("no processing wallet binding of %s: the blockchain is not enabled", blockchain)
	}

	b := &signerv1.ProcessingWalletBinding{Chain: chain, Sequence: sequence}
	if chain == signerv1.Chain_CHAIN_EVM {
		b.EvmChainId = s.evmChainIDs[blockchain]
	}

	return b, nil
}
