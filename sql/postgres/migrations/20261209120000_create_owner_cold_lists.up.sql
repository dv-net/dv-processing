-- Cold wallet lists attested by dv-signer for owners whose keys are in it. dv-signer keeps
-- only the current version of a list; processing keeps the signed list and presents it
-- with every hot -> cold and hot -> processing signature. One list per dv-signer chain:
-- "evm" covers all EVM networks (the union of their cold wallets).
create table owner_cold_lists
(
  owner_id    uuid        not null constraint fk_owner_cold_lists_oid references owners on delete cascade,
  chain       varchar(32) not null check (chain != ''),
  version     bigint      not null check (version > 0),
  active_from timestamptz not null,
  -- normalized by dv-signer, sorted
  addresses   text[]      not null,
  -- signer.v1.ColdWalletList as returned by dv-signer
  list        bytea       not null,
  updated_at  timestamptz not null default now(),
  primary key (owner_id, chain)
);
