# RPC Codes

This document describes error codes from the service for different custom cases

## Ranges

- `1000` - `2999` Success responses
- `3000` - `3999` Not successful at the moment. Need to wait.
- `4000` - `4999` Failed responses

## Full table with all rpc codes

| Code   | Name                         | Description                                    |
|--------|------------------------------|------------------------------------------------|
| `3000` | Not enough                   | Not enough balance or resources on the wallet  |
| `3001` | Address is taken             | The address is occupied by another transaction |
| `3002` | Max fee exceeded             | Max fee value exceeded                         |
| `3003` | Resource manager is disabled | Resource manager disabled                      |
| `3004` | Not enough balance           | Not enough balance on the wallet               |
| `3005` | Signer is locked             | dv-signer vault is locked: the transfer is not accepted until an admin unlocks it |
| `3006` | Signer is unavailable        | dv-signer can not be reached: the transfer is not accepted, retry later |
| `3007` | Cold list not active         | The cold wallet list was changed and dv-signer accepts it only after `cold_list_delay`: retry later |
| `3008` | Owner is migrating           | The owner was created before dv-signer and is not moved into it yet (processing does it at start): retry later |
| `4000` | Blockchain is disabled       | At the moment this blockchain is disabled      |
| `4001` | Zero balance                 | Empty balance on current address               |
| `4002` | Cold wallet not attested     | Owner with keys in dv-signer: a transfer from a hot wallet to a cold or processing wallet needs the destination on the cold wallet list saved with TOTP |
| `5000` | Two-factor required          | The request needs the owner's TOTP code         |
| `5001` | Two-factor invalid           | The TOTP code is wrong, malformed or already used |
| `5002` | Refund source invalid        | The refunded deposit is not found, not confirmed or smaller than the refund |
| `5003` | Refund already exists        | An active refund of this deposit exists        |
| `5004` | Transfer not cancelable      | The transfer is not scheduled or already picked up |
| `5005` | Refund insufficient fee      | Not enough native coin on the address to pay the refund fee |
| `5006` | Keys in signer               | The owner's keys are in dv-signer: mnemonic and private keys are exported only on the signer host (`dv-signer admin export-mnemonic`) |
| `5007` | Two-factor locked            | Too many wrong TOTP codes: dv-signer refuses codes until the lockout ends |
| `5008` | Two-factor in signer         | The owner's TOTP is in dv-signer: it can not be disabled through processing, only reset on the signer host (`dv-signer admin reset-totp`) |
