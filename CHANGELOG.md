# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog]https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning]https://semver.org/spec/v2.0.0.html).

## Releases

### Unreleased

### [0.10.1] - 2026-12-29
- feat!: `transfers.refund_without_totp` (`PROCESSING_TRANSFERS_REFUND_WITHOUT_TOTP`, default `false`): refunds need TOTP in all networks, a refund without it is refused at once with rpc code `5000`. With `true` refunds to the deposit sender are sent after `transfers.refund_cooldown` as before, `policy.external.refund_without_totp` of dv-signer must be `true` too. **Before updating**: finish or confirm with TOTP the scheduled refunds, a new dv-signer refuses them
- feat: `CheckRefund` returns `totp_required`: the refund is created only with TOTP
- feat: TON (`blockchain.ton`): wallets, deposits and transfers of GRAM and jettons. Needs dv-signer that signs TON, with `ton` in `networks.enabled`, and a TON node: `blockchain.ton.node.address` is the url of its TON HTTP API v2, `https://node-ton.dv.net` by default. A hot wallet without GRAM is topped up from the processing wallet with up to 0.06 GRAM for a jetton transfer, what is not spent returns to the processing wallet. Comments (memo) are not sent: do not withdraw to exchange addresses that require one. Withdrawals with TOTP: GRAM and USDT
- feat: `balance_change` webhook (TON hot wallets): what a transaction has changed in the GRAM balance besides a deposit and its fee - attached, sent and returned amounts, fees of sending. With the GRAM deposits without their fees it adds up to the balance of the wallet. Needs the TON explorer and the explorer proxy that return `account_fee` and `balance_change`, and dv-merchant that knows the webhook: update them before enabling TON
- fix: native coin transfers to never-used addresses after the Ethereum Glamsterdam hard fork (EIP-8037 raises their cost from 21000 to 204600 gas): gas top-ups of new hot wallets and withdrawals to new addresses were refused by the 150000 gas cap. The cap is 500000 now, the gas limit is always taken from the estimate of the node, the 1.5x buffer is added only for recipients with code. **Update before the hard fork**
- fix: the gas top-up of a hot wallet is sent with its own estimate instead of the estimate of the token transfer
- fix: BTC transfers hung until processing was restarted if the IP of the node it got at the start became unreachable. The address of BTC, LTC, BCH and DOGE nodes is resolved on every request now, requests to a node do not wait for each other, and every request has a timeout
- fix: a node that does not respond no longer holds the creation of transfers of all blockchains: the fee of BTC, LTC, BCH and DOGE is checked before the common lock and for 10 seconds at most
- fix: DOGE transfers from hot wallets were refused after the network fee had grown: the default of `blockchain.dogecoin.attributes.fee_per_byte` is 70000 now instead of 50000. If it is set in your config, change it there

### [0.10.0] - 2026-12-18
**Breaking: processing signs only through dv-signer.** The config needs a `signer` section, without it processing does not start. Before updating: make a dump of the database, install [dv-signer](https://github.com/dv-net/dv-signer), create its vault. After updating: `dv-signer admin join-token --addr <host:port>` on the signer host, `dv-processing signer join -c config.yaml <code>` on this one, restart processing.

- feat!: owner keys, transaction signing and TOTP are in dv-signer; local signing is removed
- feat: the package refuses to update an installation without dv-signer (from the admin panel, apt or yum) and tells to run the DV installer; the installed version keeps working. The installer, an installation with `signer.addr` or `PROCESSING_SIGNER_ADDR`, a new installation and `DV_PROCESSING_FORCE_UPGRADE=1` are not affected
- feat: existing owners are moved into dv-signer at start: every wallet address is checked against the keys of dv-signer before an owner is linked; until then requests that need its keys return rpc code `3008`. Nothing is wiped in processing
- feat: `dv-processing signer join <code>` connects processing to dv-signer with a one-time code from `dv-signer admin join-token`: creates the processing key on this host, verifies the signer by the pin in the code and writes the `signer` section of the config
- feat: `dv-processing signer link-owners` links owners imported into dv-signer by hand; `dv-processing signer wipe-secrets` wipes the mnemonics, passphrases and TOTP secrets of linked owners from the database (irreversible, only checks without `--confirm`)
- feat: `OwnerService.PrepareCreate` and `CreateRequest.sealed_mnemonic`: the client seals the mnemonic of a new owner for dv-signer, processing never sees it; `CreateRequest.mnemonic` is deprecated; `CreateResponse` returns `master_fingerprint`
- feat: wallet addresses are derived from public account keys signed by dv-signer, so they are issued while dv-signer is locked
- feat!: transfers from hot wallets to cold and processing wallets need the destination on the cold wallet list saved with TOTP
- feat: `AttachOwnerColdWallets` takes several blockchains in `items` with one TOTP code: they are saved in one transaction and attested by dv-signer once. Blockchains of several families (EVM and Tron, ...) may only lose cold wallets with one code (an added address fails with `invalid_argument`, add with a code per family) and need dv-signer 0.0.1-RC03 or later (`AttestColdWalletsBatch`); with an older dv-signer such a request fails with `failed_precondition`; a refused request changes nothing and does not use the code; one family works as before; the single `blockchain` + `addresses` form still works
- feat!: mnemonics and private keys are no longer returned over the API (rpc code `5006`), TOTP can not be disabled through processing (`5008`): both are done on the signer host
- feat: rpc codes `3005`-`3008`, `4002`, `5006`-`5008`, see [rpccode/README.md](rpccode/README.md)
- fix: removing the last cold wallet of a chain family (all EVM blockchains, or Tron, Bitcoin, ...) failed with `null value in column "addresses" of relation "owner_cold_lists"`: an empty list is stored as an empty array
- fix: two concurrent wallet creations could get the same sequence, i.e. the same address: sequences are allocated and registered in the database
- fix: creating an EVM hot wallet failed on every retry with `register sequence ... duplicate key value violates unique constraint "wallet_sequences_pkey"` when another wallet had the same sequence in that blockchain (two wallets created at the same time in different EVM blockchains): a new sequence is now free in all EVM blockchains. A wallet that is already stuck gets a new sequence, its address in that blockchain differs from its other EVM blockchains
- fix: `burntrx` TRON transfers take the energy of the sender into account (rented, delegated or staked): the processing wallet sends to the hot wallet only the TRX for the missing resources and sends nothing when they are enough
- fix: bump Go to 1.27.5, go-ethereum to 1.17.10 and golang.org/x/crypto to 0.60.0

### [0.9.18] - 2026-12-04
- fix: creating a client no longer calls the old admin `/merchant/register` endpoint or stores the secret it used to return

### [0.9.17] - 2026-12-02
- fix: bump go version 

### [0.9.16] - 2026-11-30
- fix: EVM deposit balance delta verification now counts gas fees paid by the address in the same block for native-coin deposits (a hot-wallet sweep in the deposit's block made the check fail by exactly the sweep fee, blocking the confirmed webhook)

### [0.9.15] - 2026-11-26
- Jump scanner to finalized tip and backfill skipped range per address

### [0.9.14] - 2026-10-20
- feat: add support calculate free bandwidth for TRON transfers from processing wallet
- feat: implement MinRelayFeePerByte function and adjust fee calculation to ensure compliance with minimum relay fees
- feat: add FSM step activate addres for transfer TRX

### [0.9.13] - 2026-10-18
- feat: refund of incoming deposits from hot wallets (`purpose: refund`, `source_tx_hash`): back to the deposit sender without TOTP after `transfers.refund_cooldown` (default 6h), to any external address with TOTP immediately; amount is capped by the deposit, one active refund per deposit
- feat: withdrawals to external addresses (`purpose: withdrawal`), require owner TOTP
- feat: new TransferService RPCs: `Cancel` (cancel a scheduled transfer before `execute_after`), `ExecuteNow` (run a scheduled transfer immediately with TOTP), `CheckRefund` (validate a refund and estimate the network fee without creating it)
- feat: transfer fields `purpose`, `source_tx_hash`, `wallet_from_type`, `wallet_to_type` (incl. `external`), `execute_after`, `two_factor_confirmed_at`; new transfer status `canceled`
- feat: refund network fee is paid by the hot wallet itself (tron self-funded fee estimation); for native coin refunds the fee is subtracted from the amount
- feat: btc-like send any amount, fee estimation for btc/ltc/bch/doge transfers
- chore: db migrations `add_transfer_purpose`, `add_transfers_broadcast_at`

### [0.9.12] - 2026-09-14
- fix: fail tron transfers whose broadcast tx never lands on-chain instead of snoozing forever in confirmation steps
- fix: size EVM native transfer gas limit from the on-chain estimate so sends to contract / EIP-7702-delegated recipients no longer revert with "out of gas"
- fix: EVM deposit balance delta verification no longer false-positives when the address also spends the asset in the same block (was blocking the confirmed webhook for legitimate deposits)

### [0.9.11] - 2026-07-07
- feat: handle historical state unavailability in deposit balance verify
- refactor: clean up SQL files and improve query consistency by
- feat: add EVM deposit balance delta verification and address balance 

### [0.9.10] - 2026-03-24
- Added rollback support [DV-1943]
- feat: redesign README.md [DV-4185]
- fix: processed block wait load cache address from db for first start

### [0.9.9] - 2026-01-23

- fix: increase default page size for transaction
- fix: enhance balance retrieval by adding fallback to node for explorer
- fix: add transaction existence check to prevent "nonce too low" error

### [0.9.8] - 2025-11-17

- fix: disable CGO support in goreleaser configuration
- fix: bug in banwidth delegation accounting
- fix: fixed evm incorrectly assigning gas fee tip
- fix: adjust total gas price calculation to remove gas tip cap addition
- fix: correct total gas price calculation to exclude gas tip cap
- fix: remove gas tip cap from total gas price calculation
- fix: fixed bug with secp256k1 curve in cgo disabled env
- fix: update gas estimation logic and add gas limit function for block
- fix: bandwidth estimate for tron transfer
- fix: evm estimate for transfer
- init e2e tests

### [0.9.7] - 2025-10-15

- Added support for disabled CGO_ENABLED flag in EVM, TRON cryptography [DV-3641]

### [0.9.6] - 2025-09-29

- Added two-factor secret encryption [DV-2526]
- Add support events status for internal transactions [DV-3436]
- fix code rpc wrapping [DV-3461]

### [0.9.5] - 2025-09-15

- Add memory buffer for processing logs [DV-3361]
- Add dockerfile [DV-3387]

### [0.9.4] - 2025-09-15

- Sign packages with GPG [DV-3298]
- Reworked hot wallet key retrieval to simplify address handling [DV-3142]
- Preserve logging on appropriate levels based on RPC code returned from service [DV-3337]
- Reduce log levels across services to debug for less verbosity [DV-3350]

### [0.6.6] - 2025-07-17

- Added retries on network error on resource manager requests [DV-2783]
- Added owner confirmation and custom mnemonic [DV-2722]

### [0.6.5] - 2025-07-14

- Dogecoin enabled by default [DV-2547]
- EVM fix transfers [DV-2008]
- Arbitrum validation fix [DV-2718]

### [0.6.4] - 2025-07-03

- Skip network request to resource manager if no operation is required [DV-2434]
- Integrated new version of resource manager with activation, reservation [DV-2241]
- Fixed burn activation estimation [DV-2558]
- Dogecoin integration [DV-2532]
- Additional filtering for hot wallet private keys retrieval [DV-2597]
- Fix creating processing wallets [DV-2617]
- Fix withdrawl USDT from processing wallets [DV-2592]
- Tron fsm compensation stage added [DV-2610]

### [0.6.3] - 2025-06-17

- Transfer transactions persist [DV-2031]
- Added arbitrum, optimism, linea [DV-2121]

### [0.6.2] - 2025-05-15

- Encrypt seed phrase in gzip by owner_id [DV-1906]
- Use resources for processing wallets [DV-1986]
- Fix external Tron lib [DV-1993]

### [0.6.1] - 2025-05-12

- Fix EVM transfer [DV-1878]
- Introduce Polygon [DV-1828]
- Improved commissions for EVM transfers [DV-1900]
- Watcher v2 [DV-1875]

### [0.6.0] - 2025-04-22

- Introduce Binance Smart Chain [DV-1390]
- Use the same evm address for the same external id [DV-1645]
- Skip zero transfers [DV-1797]
- Improve creating the same evm hot wallets [DV-1831]

### [0.5.4] - 2025-04-10

- Fix tron trx transfer to not activated address [DV-1649]
- Fix health check for resource manager [DV-1689]
- Added system contract activation (CreateAccount) [DV-701]

### [0.5.3] - 2025-04-01

- Improved processing wallet withdrawals [DV-1604]

### [0.5.2] - 2025-03-28

- Added stable repo publish [DV-955]
- Fix transfers with multiple utxo for BTC and LTC [DV-1370]
- Fix estimate tx fee for BTC, LTC and BCH [DV-1210]
- Update processing from package manager [DV-1199]
- Fix processing activating addresses via smart-contract estimation [DV-1454]
- Webhook status fix [DV-1510]

### [0.5.1] - 2025-03-07

- Fix tron cancel resources reservation

### [0.5.0] - 2025-03-04

- 🚨 BREAKING: Implement WalletSDK with BIP for BTC, LTC, ETH and TRON [DV-1168]
- 🚨 BREAKING: Make passphrase optional [DV-1268]

### [0.4.0] - 2025-02-21

- Added support for new flow of reservation and activation [DV-1052]
- Introduce Bitcoin Cash and key value explorers support [DV-1058]
- Added webhook system check for activation deposits [DV-1084]
- Moved TRON resource manager availability check into transfer request
  validation [DV-1053]
- Integrated new resource manager's version with activation, reservation [DV-1052]
- Remove transaction type from webhook to backend [DV-700]
- Backend webhooks fsm steps [DV-639]
- Added support for new version of resource manager [DV-994]
- Improve ETH Transfers [DV-756]
- Prevent unit-file replacement [DV-1120]

### [0.3.1] - 2025-01-23

- Litecoin watcher integration [DV-457]
- Download private keys with filters [DV-460]
- Total used energy and bandwidth info for tron wallet [DV-776]
- Admin auth rework [DV-1011]

### [0.3.0] - 2025-01-17

- Move to home dir [DV-697]
- Move stage server [DV-561]
- Move dev server [DV-560]
- Fix ETH Transfers [DV-656]
- Non-root executable [DV-57]

### [0.2.7] - 2024-12-17

- Added merchant external registration in admin service logic [DV-121]
- Added TRX stacked resources information retrieval [DV-53]
- Fix tron system webhook for burning trx [DV-444]
- Update handling error in fsm for LTC and BTC [DV-477]
- Processing identity added for external apis [DV-378]
- Add tiny request processing wallets [DV-304]
- ETH check transfer in mempool [DV-511]
- Watcher ping [DV-578]

### [0.2.6] - 2024-12-04

- Bitcoin watcher integration [DV-227]
- Litecoin integration [DV-216]

### [0.2.5] - 2024-11-28

- BTC multiple inputs in one transfer [DV-146]
- Added retrier for some grpc requests [DV-178]
- ETH Transfer optimization [DV-237]
- ETH - use etimated data while transfer [DV-265]
- ETH reservation logic [DV-222]
- Use traefik btc endpoint by default [DV-115]

### [0.2.4] - 2024-11-11

- Fix tron account resource insufficient error [DV-150]
- Save more transfer info to state data [DV-149]
- Take into account the bandwidth to activate the wallet during the transfer [DV-151]

### [0.2.3] - 2024-11-08

- Changes added to System API [DV-2587]
- Remove go mod tidy from build [DV-2265]
- Rsync logs as defaults [DV-2409]
- Method for get URL added [DV-2599]
- BTC fix webhook [DV-2664]
- Fix reclaim bandwidth [DV-2583]
- Fix reclaim energy [DV-2701]
- CLI tool for reclaim tron resources [DV-2721]
- Fix checking processing response code [DV-2723]
- ETH config max gas limit [DV-2564]
- Fix some failed transfers and deposits in btc and tron [DV-2751]

### [0.2.2] - 2024-10-18

- ETH Transfers [DV-2090]
- Fix TRON resources info [DV-2393]
- RPC method for system info added [DV-2375]
- Validator pkg dependency from internal resolved [DV-2457]

### [0.2.1] - 2024-10-11

- Improve transfers API and TRON delegation resources [DV-2383]

### [0.2.0] - 2024-10-03

- TRON transfers [DV-2152]
- Withdraw native coin using hot wallet [DV-2318]
- Checking address from when creating a transfer [DV-2310]
- Tron wallet activation bug [DV-2314]
- System webhooks [DV-2305]
- Priority for withdrawal of contracts and native coin [DV-2324]
- Standardize rpc error codes [DV-2332]

### [0.1.4] - 2024-09-30

- Hot wallet balances panic fixed [DV-2261]
- Go releaser fixes [DV-1755]

### [0.1.3] - 2024-09-26

- Added go-releaser [DV-2226]
- Added command to generate default configuration [DV-2217]
- Add cron cleanup for old webhooks [DV-1944]
- Add two-factor token validation API method [DV-2171]
- BTC transfers and FSM improvements [DV-2137]
- Changed use default configuration to implicit [DV-2232]

### [0.1.2] - 2024-09-09

- BTC transfers [DV-2089]
- Expanded protobuf API providing information for wallet processing [DV-2127]
- Transfer contract, API for transferring and storing transfer requests in the
  database [DV-2086]
- Added 2FA to AttachOwnerColdWallet [DV-2132]
- Update wallets whitelist API [DV-2131]

### [0.1.1] - 2024-08-26

- Add check exists owners external identifier [DV-1975]
- Check sign in API requests [DV-1806]
- Webhook duplicate constraint fix [DV-2066]
- Change webhook retry policy for blockchains [DV-2067]

### [0.1.0] - 2024-08-21

- Deposits for TRON [DV-1931]
- Deposits for BTC [DV-1932]
- Deposits for ETH [DV-1933]
- Refactor Withdrawl table [DV-1824]
- Remove blocks stream parsing [DV-1804]
- Added fixes to two-factor [DV-2005]
- JSON rest api in snake case [DV-2002]
- Processing big refactoring [DV-1985]
- Added River task manager [DV-2041]

### [0.0.2] - 2024-08-13

- Add dev ci-cd [DV-1899]
- Add ETH, TRX wallet generation [DV-1795]
- Fixed 2fa caching [DV-1808]
- Refactored 2FA [DV-1918]
- Refactored protobuf scheme [DV-1839]
- Reworked GetOwnerPrivateKeys API method [DV-1846]

### [0.0.1] - 2024-07-01

- Initial commit
