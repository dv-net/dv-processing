-- NOT VALID: wiped rows stay, new rows are checked again.
ALTER TABLE owners ADD CONSTRAINT owners_mnemonic_check CHECK (mnemonic != '') NOT VALID;
