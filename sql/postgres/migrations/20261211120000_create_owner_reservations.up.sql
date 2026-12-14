-- Owner ids handed out by OwnerService.PrepareCreate: the client seals the mnemonic of the
-- new owner for dv-signer with this id (it is in the AAD), Create takes the reservation.
CREATE TABLE IF NOT EXISTS owner_reservations (
    id          uuid PRIMARY KEY,
    client_id   uuid NOT NULL REFERENCES clients (id) ON DELETE CASCADE,
    external_id varchar(255) NOT NULL,
    expires_at  timestamp with time zone NOT NULL,
    created_at  timestamp with time zone NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_reservations_expires_at_idx ON owner_reservations (expires_at);
