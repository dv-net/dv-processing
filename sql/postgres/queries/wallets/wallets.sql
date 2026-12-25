-- name: NextSequence :one
-- Allocates the next free sequence of (owner, blockchain). The counter row stays locked
-- until the transaction ends, so creations for the same owner and blockchain are serialized.
insert into owner_sequences (owner_id, blockchain, next_sequence)
values (@owner_id, @blockchain, 1)
on conflict (owner_id, blockchain) do update
  set next_sequence = owner_sequences.next_sequence + 1
returning (next_sequence - 1)::int;

-- name: ReserveSequence :exec
-- Moves the counter past a sequence taken without NextSequence (EVM hot wallets reuse
-- the sequence of the same external wallet in another EVM blockchain).
insert into owner_sequences (owner_id, blockchain, next_sequence)
values (@owner_id, @blockchain, @sequence::int + 1)
on conflict (owner_id, blockchain) do update
  set next_sequence = greatest(owner_sequences.next_sequence, excluded.next_sequence);

-- name: LockEVMSequences :exec
-- Serializes hot wallet creation of the owner in all EVM blockchains until the transaction
-- ends: they share one sequence per external wallet, the counter row covers one blockchain.
select pg_advisory_xact_lock(hashtextextended('dv-processing/evm-sequences/' || @owner_id::uuid::text, 0));

-- name: MaxNextSequence :one
-- Returns the highest counter of the owner in the blockchains: this sequence and the ones
-- above it are not used in any of them.
select coalesce(max(next_sequence), 0)::int from owner_sequences
where owner_id = @owner_id and blockchain = any(@blockchains::text[]);

-- name: IsSequenceUsed :one
-- Reports whether a wallet, hot or processing, has taken the sequence in the blockchain.
select exists(select 1 from wallet_sequences
where owner_id = @owner_id and blockchain = @blockchain and sequence = @sequence);

-- name: RegisterSequence :exec
-- Records a sequence as used, in the same transaction as the wallet insert. A second wallet
-- with the same (owner, blockchain, sequence), hot or processing, fails on the primary key.
insert into wallet_sequences (owner_id, blockchain, sequence)
values (@owner_id, @blockchain, @sequence);

-- name: GetAccountKey :one
-- Returns the account key of (owner, chain, address type).
select * from owner_account_keys
where owner_id = @owner_id and chain = @chain and address_type = @address_type;

-- name: CreateAccountKey :exec
-- Stores an account key. An existing key is kept: it is never replaced, because addresses
-- already issued are derived from it.
insert into owner_account_keys (owner_id, chain, address_type, path, public_key, chain_code, key_id, signature)
values (@owner_id, @chain, @address_type, @path, @public_key, @chain_code, @key_id, @signature)
on conflict (owner_id, chain, address_type) do nothing;

-- name: GetSignerKeyID :one
-- Returns the dv-signer key of the owner.
select key_id from owner_signer_keys where owner_id = @owner_id;

-- name: CreateSignerKey :exec
-- Links the owner to a dv-signer key. An existing link is kept: the caller reads it back
-- and refuses a link to another key.
insert into owner_signer_keys (owner_id, key_id) values (@owner_id, @key_id)
on conflict (owner_id) do nothing;

-- name: GetColdList :one
-- Returns the dv-signer cold wallet list of the owner in a dv-signer chain.
select * from owner_cold_lists where owner_id = @owner_id and chain = @chain;

-- name: SaveColdList :exec
-- Stores a newly attested list; an older version never replaces a newer one.
insert into owner_cold_lists (owner_id, chain, version, active_from, addresses, list)
values (@owner_id, @chain, @version, @active_from, @addresses, @list)
on conflict (owner_id, chain) do update
set version = excluded.version, active_from = excluded.active_from, addresses = excluded.addresses,
    list = excluded.list, updated_at = now()
where owner_cold_lists.version < excluded.version;

-- name: ListSignerKeyOwners :many
-- Returns the owners linked to dv-signer keys.
select owner_id from owner_signer_keys order by owner_id;

-- name: SignAccountKey :execrows
-- Attaches the dv-signer key id and signature to an account key stored by the local
-- signer (migration). The key itself is never changed.
update owner_account_keys set key_id = @key_id, signature = @signature
where owner_id = @owner_id and chain = @chain and address_type = @address_type
  and public_key = @public_key and chain_code = @chain_code and key_id is null;

-- name: CountOwnersWithoutSignerKey :one
-- Owners that are not linked to a dv-signer key: they can not be signed for.
select count(*) from owners o where not exists (select 1 from owner_signer_keys k where k.owner_id = o.id);

-- name: ListOwnersWithoutSignerKey :many
-- Owners that are not linked to a dv-signer key, oldest first: the automatic migration.
select o.id from owners o where not exists (select 1 from owner_signer_keys k where k.owner_id = o.id) order by o.created_at, o.id;

-- name: TryLockOwnerMigration :one
-- Transaction level lock of the automatic migration of one owner: several processing
-- instances do not migrate the same owner at once.
select pg_try_advisory_xact_lock(hashtextextended('dv-processing/migrate-owner/' || @owner_id::uuid::text, 0));

-- name: ListLinkedOwnersWithSecrets :many
-- Owners linked to a dv-signer key that still keep a secret in processing, oldest first.
select o.id from owners o
where exists (select 1 from owner_signer_keys k where k.owner_id = o.id)
  and (o.mnemonic <> '' or o.pass_phrase is not null or o.otp_secret is not null or o.otp_data is not null)
order by o.created_at, o.id;

-- name: WipeOwnerSecrets :execrows
-- Wipes the mnemonic, passphrase and TOTP secret of an owner linked to a dv-signer key.
update owners set mnemonic = '', pass_phrase = null, otp_secret = null, otp_data = null, updated_at = now()
where id = @owner_id::uuid and exists (select 1 from owner_signer_keys k where k.owner_id = owners.id);
