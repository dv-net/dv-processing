-- Sequence allocator for hot and processing wallets: one counter per (owner, blockchain).
-- Replaces MaxSequence()+1, which raced: two concurrent creations got the same sequence,
-- i.e. two wallets with the same address.
create table owner_sequences
(
  owner_id      uuid not null constraint fk_owner_sequences_oid references owners on delete cascade,
  blockchain    varchar(255) not null check (blockchain != ''),
  next_sequence int not null check (next_sequence >= 0),
  primary key (owner_id, blockchain)
);

insert into owner_sequences (owner_id, blockchain, next_sequence)
select owner_id, blockchain, max(sequence) + 1
from (
  select owner_id, blockchain, sequence from hot_wallets
  union all
  select owner_id, blockchain, sequence from processing_wallets
) w
group by owner_id, blockchain;

-- Registry of used sequences: hot and processing wallets share one sequence space,
-- and the same sequence in one blockchain is the same address. The application inserts
-- a row (RegisterSequence) in the same transaction as the wallet; the primary key rejects
-- a second wallet with the same sequence. A sequence is never released, even if the wallet
-- row goes away: its address may still hold funds.
create table wallet_sequences
(
  owner_id    uuid not null constraint fk_wallet_sequences_oid references owners on delete cascade,
  blockchain  varchar(255) not null check (blockchain != ''),
  sequence    int not null check (sequence >= 0),
  primary key (owner_id, blockchain, sequence)
);

-- Existing duplicates (left by the race) cannot be fixed here: the first row wins,
-- the rest stay as they are. Find them with:
--   select owner_id, blockchain, sequence, count(*) from (
--     select owner_id, blockchain, sequence from hot_wallets
--     union all
--     select owner_id, blockchain, sequence from processing_wallets
--   ) w group by 1, 2, 3 having count(*) > 1;
insert into wallet_sequences (owner_id, blockchain, sequence)
select owner_id, blockchain, sequence from hot_wallets
union all
select owner_id, blockchain, sequence from processing_wallets
on conflict do nothing;
