-- Owners whose keys are in dv-signer: key_id of the signer key. An owner with a row here
-- is signed by dv-signer (signer.mode = remote); an owner without one is still signed
-- locally from owners.mnemonic. The link is written once and never changed.
create table owner_signer_keys
(
  owner_id   uuid         not null primary key constraint fk_owner_signer_keys_oid references owners on delete cascade,
  key_id     varchar(255) not null unique check (key_id != ''),
  created_at timestamptz  not null default now()
);
