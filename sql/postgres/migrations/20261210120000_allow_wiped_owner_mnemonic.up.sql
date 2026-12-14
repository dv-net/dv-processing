-- dv-signer keeps the keys: the secrets of owners linked to it may be wiped
-- (dv-processing signer wipe-secrets), the wiped mnemonic is ''.
ALTER TABLE owners DROP CONSTRAINT IF EXISTS owners_mnemonic_check;
