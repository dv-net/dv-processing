-- Public account keys of owners: the change-level node m/purpose'/coin'/0'/0 of each
-- (chain, address type). Processing derives wallet addresses from them without the seed,
-- so issuing addresses does not depend on the signer being unlocked or reachable.
-- chain is the account chain (all EVM networks are one: 'evm'); address_type is empty
-- except for bitcoin and litecoin. key_id and signature come from dv-signer (Ed25519 over the
-- canonical encoding, checked against the identity key from the config, not from this table);
-- they are null for keys of the local signer.
create table owner_account_keys
(
  owner_id     uuid         not null constraint fk_owner_account_keys_oid references owners on delete cascade,
  chain        varchar(32)  not null check (chain != ''),
  address_type varchar(16)  not null,
  path         varchar(64)  not null,
  public_key   bytea        not null check (length(public_key) = 33),
  chain_code   bytea        not null check (length(chain_code) = 32),
  key_id       varchar(255),
  signature    bytea,
  created_at   timestamptz  not null default now(),
  primary key (owner_id, chain, address_type)
);
