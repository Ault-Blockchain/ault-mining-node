package client

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	tmhash "github.com/cometbft/cometbft/crypto/tmhash"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"

	agenttypes "github.com/Ault-Blockchain/ault/v2/x/agent/types"
	"github.com/Ault-Blockchain/ault/v2/x/miner/keeper"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

// agentExtension routes a tx through the chain's agent ante handler.
var agentExtension = func() *codectypes.Any {
	ext, err := codectypes.NewAnyWithValue(&agenttypes.ExtensionOptionsAgentTx{})
	if err != nil {
		panic(err)
	}
	return ext
}()

// unitCountForMsg returns the per-unit count used to compute the fee-free min
// gas for a msg (base + perUnit * n). Non-batch msgs use 1.
func unitCountForMsg(msg sdk.Msg) uint64 {
	switch m := msg.(type) {
	case *minertypes.MsgBatchSubmitWork:
		return uint64(len(m.Submissions))
	default:
		return 1
	}
}

const (
	txMaxRetries = 3
	txRetryDelay = 500 * time.Millisecond
	txTimeout    = 30 * time.Second

	// txDeliveredCheckTimeout bounds the GetTx check after a broadcast error.
	txDeliveredCheckTimeout = 5 * time.Second

	// agentTxTimeout is the unordered timeout of a mining agent tx. It matches
	// the aultd default and stays below the chain's 5 minute maximum. It is
	// set from this host's clock, so the clock must be in sync with the chain.
	agentTxTimeout = time.Minute
	// agentTxTimeoutMargin allows for the block time lagging this host's clock.
	agentTxTimeoutMargin = 5 * time.Second
)

// BatchSubmitWork creates and broadcasts a MsgBatchSubmitWork transaction
func (c *ChainClient) BatchSubmitWork(ctx context.Context, workResults []minertypes.WorkSubmission) (string, error) {
	if len(workResults) == 0 {
		return "", fmt.Errorf("no work results to submit")
	}

	fromAddr, err := c.GetOwnerAddress()
	if err != nil {
		return "", err
	}

	submissions := workResults

	msg := &minertypes.MsgBatchSubmitWork{
		Submissions: submissions,
		Submitter:   fromAddr.String(),
	}

	txHash, sequence, err := c.broadcastTransaction(ctx, fromAddr, msg)
	if err != nil {
		return "", err
	}
	// BROADCAST_MODE_SYNC only reports CheckTx acceptance; execution-time
	// failures (duplicate work, ineligibility, invalid proof, young key, ...)
	// surface in DeliverTx. Wait for the delivered result so callers can
	// classify real failures instead of counting them as successes.
	if err := c.waitForTxConfirmation(ctx, txHash, sequence); err != nil {
		return txHash, err
	}
	fmt.Printf("Batch work submitted successfully! Tx: %s\n", txHash)
	return txHash, nil
}

// SetOwnerVRFKey sets the VRF key for the owner
func (c *ChainClient) SetOwnerVRFKey(ctx context.Context, vrfPubkey []byte, nonce uint64, autoPoP bool) error {
	if c.UsesMiningAgent() {
		return fmt.Errorf("a mining agent cannot register VRF keys. %s", c.VRFKeyRegistrationHint(vrfPubkey))
	}
	if err := c.EnsureAccountOpened(ctx); err != nil {
		return err
	}
	fromAddr, err := c.GetOwnerAddress()
	if err != nil {
		return err
	}

	var pop []byte
	if autoPoP {
		// Query the current epoch from the chain
		epochRes, err := c.GetCurrentEpoch(ctx)
		if err != nil {
			return fmt.Errorf("failed to query current epoch: %w", err)
		}
		currentEpoch := epochRes.Epoch

		// Build PoP message
		msgBytes := keeper.BuildOwnerKeyPoPWithChainID(c.chainID, fromAddr, vrfPubkey, currentEpoch, nonce)

		// Sign with operator private key
		sig, err := c.privKey.Sign(msgBytes)
		if err != nil {
			return fmt.Errorf("failed to sign PoP: %w", err)
		}
		if len(sig) != 65 {
			return fmt.Errorf("unexpected signature length: got %d bytes, expected 65", len(sig))
		}
		// Normalize recovery id
		v := sig[64]
		if v >= 27 && v <= 30 {
			sig[64] = v - 27
		} else if v >= 35 {
			sig[64] = (v - 35) % 2
		} else if v > 3 {
			return fmt.Errorf("invalid recovery ID %d in signature", v)
		}
		pop = sig
	} else {
		pop = make([]byte, 0)
	}

	msg := &minertypes.MsgSetOwnerVrfKey{
		VrfPubkey:       vrfPubkey,
		PossessionProof: pop,
		Nonce:           nonce,
		Owner:           fromAddr.String(),
	}

	txHash, sequence, err := c.broadcastTransaction(ctx, fromAddr, msg)
	if err != nil {
		return err
	}
	fmt.Printf("Owner VRF key set! Tx: %s\n", txHash)
	return c.waitForTxConfirmation(ctx, txHash, sequence)
}

// blockTimePassed reports whether the latest block time is after t. It falls
// back to true when no RPC endpoint answers, leaving the local clock to decide.
func (c *ChainClient) blockTimePassed(ctx context.Context, t time.Time) bool {
	blockTime, err := c.LatestBlockTime(ctx)
	return err != nil || blockTime.After(t)
}

// broadcastTransaction signs and broadcasts one message, returning its hash and signed sequence.
// Gas is derived from the chain's fee-free min gas for the msg (base +
// perUnit * unitCount) with a fallback for msgs not registered in accountx.
// In mining agent mode the tx is an unordered agent tx with sequence 0.
func (c *ChainClient) broadcastTransaction(ctx context.Context, fromAddr sdk.AccAddress, msg sdk.Msg) (string, uint64, error) {
	// Serialize signing/broadcasting to avoid concurrent sequence races
	c.mu.Lock()
	defer c.mu.Unlock()

	// Ensure local account number/sequence cache is initialized. Agent txs
	// use only the operator's account number, which never changes.
	agentTx := c.UsesMiningAgent()
	if !agentTx || !c.seqInit {
		if err := c.refreshAccountSequence(ctx, fromAddr, false); err != nil {
			return "", 0, err
		}
	}

	unitCount := unitCountForMsg(msg)
	gasLimit := c.feeFreeMinGasOrDefault(ctx, msg, unitCount)

	// Retry loop with sequence refresh/backoff on mismatch
	var (
		txHash       string
		lastErr      error
		agentTimeout time.Time
	)

	for endpointAttempt := 0; endpointAttempt < len(c.grpcEndpoints); endpointAttempt++ {
		for attempt := 0; attempt <= txMaxRetries; attempt++ {
			// Build tx fresh each attempt. Miner txs are always fee-free; the fee is never derived from gRPC responses.
			builder := c.txConfig.NewTxBuilder()
			if err := builder.SetMsgs(msg); err != nil {
				return "", 0, fmt.Errorf("failed to set msg: %w", err)
			}
			builder.SetGasLimit(gasLimit)
			builder.SetFeeAmount(sdk.NewCoins())

			// Sign using private key
			sequence := c.nextSeq
			extBuilder, ok := builder.(authtx.ExtensionOptionsTxBuilder)
			if !ok {
				return "", 0, fmt.Errorf("tx builder does not support extensions")
			}
			freshTimeout := false
			if agentTx {
				sequence = 0
				extBuilder.SetExtensionOptions(agentExtension)
				extBuilder.SetUnordered(true)
				// Resend identical bytes while an earlier copy may still be
				// pending: the copies share one unordered nonce, so at most one is
				// included. Slow attempts (broadcast timeout, unconfirmed
				// duplicate) take 30s or more, so renew only once the timeout has
				// passed by more than the block time may lag this host's clock, or
				// once the chain reports it passed (agentTimeout reset below).
				if agentTimeout.IsZero() || (time.Now().After(agentTimeout.Add(agentTxTimeoutMargin)) && c.blockTimePassed(ctx, agentTimeout)) {
					agentTimeout = time.Now().Add(agentTxTimeout)
					freshTimeout = true
				}
				extBuilder.SetTimeoutTimestamp(agentTimeout)
			}
			if err := c.signTx(extBuilder, sequence); err != nil {
				return "", 0, fmt.Errorf("failed to sign tx: %w", err)
			}

			// Encode and broadcast with timeout
			txBytes, err := c.txConfig.TxEncoder()(builder.GetTx())
			if err != nil {
				return "", 0, fmt.Errorf("failed to encode tx: %w", err)
			}

			// Precompute tx hash for idempotency checks on network errors
			preHash := fmt.Sprintf("%X", tmhash.Sum(txBytes))
			mode := txtypes.BroadcastMode_BROADCAST_MODE_SYNC

			log.Printf("tx attempt=%d gas_limit=%d fee=FREE mode=%s seq=%d agent=%t", attempt, gasLimit, mode, sequence, agentTx)
			bctx, cancel := context.WithTimeout(ctx, txTimeout)
			resp, err := c.txClient.BroadcastTx(bctx, &txtypes.BroadcastTxRequest{TxBytes: txBytes, Mode: mode})
			cancel()
			if err != nil {
				lastErr = fmt.Errorf("broadcast error: %w", err)
				// bctx may have expired with the broadcast; check with a fresh deadline.
				dctx, dcancel := context.WithTimeout(ctx, txDeliveredCheckTimeout)
				ok, derr := c.detectDelivered(dctx, preHash)
				dcancel()
				if derr == nil && ok {
					return preHash, sequence, nil
				}
			} else if resp.TxResponse != nil {
				if resp.TxResponse.Code == 0 {
					if !agentTx {
						c.nextSeq++
					}
					return resp.TxResponse.TxHash, sequence, nil
				}

				raw := resp.TxResponse.RawLog
				if expected, got, ok := parseSequenceMismatch(raw); ok {
					// HA peers sharing this key keep advancing chain seq faster
					// than we retry; bail out before we burn the submission window.
					c.nextSeq = expected
					return "", 0, fmt.Errorf("sequence mismatch (expected %d, got %d)", expected, got)
				} else if isOutOfGas(raw) {
					// Raising gas would leave the fee-free gas window, so retrying can't help.
					return "", 0, fmt.Errorf("out of gas at fee-free gas limit %d: %s", gasLimit, raw)
				} else if isChainDuplicateSubmission(raw) {
					// Credit already recorded on-chain (HA peer beat us); resigning cannot undo it.
					return "", 0, fmt.Errorf("tx failed code=%d: %s", resp.TxResponse.Code, raw)
				} else if agentTx && !freshTimeout && isAgentTxExpired(raw) {
					// The block time passed a resent tx's timeout, so no copy of it
					// can be included anymore; sign a new timeout.
					agentTimeout = time.Time{}
					lastErr = fmt.Errorf("agent tx expired during retries (code=%d)", resp.TxResponse.Code)
				} else if agentTx && isPermanentAgentRejection(raw) {
					return "", 0, fmt.Errorf("agent tx rejected code=%d: %s", resp.TxResponse.Code, raw)
				} else if isDuplicateTx(raw) || (agentTx && (isTxInMempoolCache(resp.TxResponse) || isUnorderedNonceReplay(raw))) {
					// An identical copy is already in a mempool or a block.
					txHash = resp.TxResponse.TxHash
					if txHash == "" {
						txHash = preHash
					}
					if werr := c.waitForTxConfirmation(ctx, txHash, sequence); werr == nil {
						if !agentTx {
							c.nextSeq++
						}
						return txHash, sequence, nil
					} else if strings.Contains(werr.Error(), "sequence mismatch") {
						return txHash, sequence, werr
					} else if agentTx && strings.HasPrefix(werr.Error(), "transaction failed") {
						// The copy was delivered and failed; resending the same bytes cannot change that.
						return txHash, sequence, werr
					}
					lastErr = fmt.Errorf("duplicate tx reported but not confirmed yet")
				} else {
					lastErr = fmt.Errorf("tx failed code=%d: %s", resp.TxResponse.Code, raw)
				}
			} else {
				lastErr = fmt.Errorf("empty tx response")
			}

			// Decide whether to retry
			if attempt < txMaxRetries {
				if !agentTx {
					_ = c.refreshAccountSequence(ctx, fromAddr, true)
				}
				time.Sleep(txRetryDelay)
				continue
			}
		}
		if !c.switchToNextGRPCEndpoint() {
			break
		}
	}

	if lastErr != nil {
		return "", 0, lastErr
	}
	return txHash, 0, fmt.Errorf("broadcast failed without explicit error")
}
