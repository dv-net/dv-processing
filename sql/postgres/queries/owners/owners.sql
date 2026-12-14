-- name: ConfirmTwoFactorAuth :exec
update owners set otp_confirmed = true where id = $1;

-- name: DisableTwoFactorAuth :exec
update owners set otp_secret=$1, otp_confirmed=false where id=$2;

-- name: SetOTPSecret :exec
update owners set otp_secret=$2 where id=$1;

-- name: UpdateMnemonic :exec
update owners set mnemonic = $2 where id = $1;

-- name: SetOTPData :exec
update owners set otp_data = $2 where id = $1;

-- name: CreateReservation :exec
-- Hands out an owner id for PrepareCreate.
insert into owner_reservations (id, client_id, external_id, expires_at) values (@id, @client_id, @external_id, @expires_at);

-- name: DeleteExpiredReservations :exec
delete from owner_reservations where expires_at <= now();

-- name: TakeReservation :one
-- Takes a reservation of the client for the external id that has not expired; in the
-- transaction that creates the owner, so a failed create keeps it.
delete from owner_reservations
where id = @id and client_id = @client_id and external_id = @external_id and expires_at > now()
returning id;

-- name: CreateWithID :one
-- Creates an owner with the reserved id. The mnemonic is kept by dv-signer only.
insert into owners (id, external_id, client_id, mnemonic, created_at)
values (@id, @external_id, @client_id, '', now())
returning *;
