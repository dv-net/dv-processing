package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"
	"github.com/urfave/cli/v3"
)

func wipeSecretsCMD() *cli.Command {
	return &cli.Command{
		Name:  "wipe-secrets",
		Usage: "wipe the mnemonics, passphrases and TOTP secrets of owners linked to dv-signer",
		Description: "For every owner linked to a dv-signer key that still keeps a secret in processing, checks against\n" +
			"dv-signer that the key stands for the owner: its signed account keys derive every hot and\n" +
			"processing wallet to its stored address and equal the stored keys, a TOTP confirmed in processing\n" +
			"is confirmed in dv-signer. Without --confirm only checks. With --confirm wipes the owners that\n" +
			"pass (each checked again in its transaction); owners that fail are left as they are.\n\n" +
			"Irreversible: afterwards the mnemonics exist only in dv-signer (and its backups) and in old\n" +
			"dumps of this database. Make a dv-signer backup (dv-signer admin backup) first.",
		Flags: []cli.Flag{
			cfgPathsFlag(),
			&cli.BoolFlag{Name: "confirm", Usage: "wipe; without it only check"},
			&cli.BoolFlag{Name: "vacuum", Usage: "run VACUUM FULL owners after wiping (locks the table while it runs)"},
		},
		Action: func(ctx context.Context, cl *cli.Command) error {
			t, err := openSignerTools(ctx, cl)
			if err != nil {
				return err
			}
			defer t.close()

			owners, err := t.svc.WipeCandidates(ctx)
			if err != nil {
				return err
			}
			if len(owners) == 0 {
				fmt.Println("no linked owner keeps secrets in processing")
				return vacuumOwners(ctx, t, cl.Bool("vacuum"))
			}

			// pass 1: check all, change nothing
			var passed []uuid.UUID
			for _, id := range owners {
				c, err := t.svc.WipeOwnerSecrets(ctx, t.rem, id, false)
				if err != nil {
					fmt.Fprintf(os.Stderr, "owner %s: %s\n", id, err)
					continue
				}
				passed = append(passed, id)
				fmt.Printf("owner %s: ok, key %s, %d wallets derived, TOTP moved: %t\n", id, c.KeyID, c.Wallets, c.TOTP)
			}
			failed := len(owners) - len(passed)
			fmt.Printf("checked: %d, ok: %d, failed: %d\n", len(owners), len(passed), failed)

			if !cl.Bool("confirm") {
				if len(passed) > 0 {
					fmt.Println("nothing wiped; run with --confirm to wipe the owners that are ok")
				}
				if failed > 0 {
					return fmt.Errorf("%d owners failed the check", failed)
				}
				return nil
			}

			// pass 2: one transaction per owner, checked again
			wiped := 0
			for _, id := range passed {
				if _, err := t.svc.WipeOwnerSecrets(ctx, t.rem, id, true); err != nil {
					failed++
					fmt.Fprintf(os.Stderr, "owner %s: not wiped: %s\n", id, err)
					continue
				}
				wiped++
			}
			fmt.Printf("wiped: %d, left as they are: %d\n", wiped, failed)
			if err := vacuumOwners(ctx, t, cl.Bool("vacuum")); err != nil {
				return err
			}
			if wiped > 0 && !cl.Bool("vacuum") {
				fmt.Println("the old rows stay in the table files until VACUUM FULL owners (or --vacuum)")
			}
			if wiped > 0 {
				fmt.Println("the old values also stay in dumps and backups of this database, its WAL archive and replicas:\n" +
					"remove the ones made before the wipe")
			}
			if failed > 0 {
				return fmt.Errorf("%d owners were not wiped", failed)
			}
			return nil
		},
	}
}

func vacuumOwners(ctx context.Context, t *signerTools, run bool) error {
	if !run {
		return nil
	}
	if _, err := t.st.PSQLConn().Exec(ctx, "VACUUM FULL owners"); err != nil {
		return errors.Join(errors.New("VACUUM FULL owners"), err)
	}
	fmt.Println("VACUUM FULL owners: done")
	return nil
}
