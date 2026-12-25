package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	signerv1 "github.com/dv-net/dv-signer/api/signer/v1"
	"github.com/dv-net/mx/logger"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/dv-net/dv-processing/internal/config"
	"github.com/dv-net/dv-processing/internal/services/wallets"
	"github.com/dv-net/dv-processing/internal/signer/remote"
	"github.com/dv-net/dv-processing/internal/signer/signerpb"
	"github.com/dv-net/dv-processing/internal/store"
	"github.com/dv-net/dv-processing/pkg/postgres"
	"github.com/dv-net/dv-processing/pkg/walletsdk"
)

func signerCMD() *cli.Command {
	return &cli.Command{
		Name:  "signer",
		Usage: "dv-signer tools",
		Commands: []*cli.Command{
			joinSignerCMD(),
			linkOwnersCMD(),
			wipeSecretsCMD(),
		},
	}
}

func linkOwnersCMD() *cli.Command {
	return &cli.Command{
		Name:  "link-owners",
		Usage: "link owners imported into dv-signer (the --out file of dv-signer admin import-owners) to their keys",
		Description: "For every owner of the file: gets its signed account keys from dv-signer, checks that every\n" +
			"hot and processing wallet derives from them to its stored address, signs the stored account keys,\n" +
			"stores the attested cold lists and links the owner (owner_signer_keys). All owners are checked\n" +
			"first; any error stops before the first link.",
		ArgsUsage: "<result.jsonl>",
		Flags: []cli.Flag{
			cfgPathsFlag(),
			&cli.BoolFlag{Name: "check", Usage: "only check, link nothing"},
		},
		Action: func(ctx context.Context, cl *cli.Command) error {
			if cl.Args().Len() != 1 {
				return errors.New("usage: link-owners [--check] <result.jsonl>")
			}
			lines, err := readImportResult(cl.Args().First())
			if err != nil {
				return err
			}

			t, err := openSignerTools(ctx, cl)
			if err != nil {
				return err
			}
			defer t.close()
			st, rem, svc, identity := t.st, t.rem, t.svc, t.identity

			owners := make([]wallets.MigratedOwner, 0, len(lines))
			for _, line := range lines {
				m, err := migratedOwner(ctx, rem, identity, line)
				if err != nil {
					return err
				}
				owners = append(owners, m)
			}

			// pass 1: everything is checked and rolled back
			failed := 0
			for _, m := range owners {
				if _, err := linkOwner(ctx, st, svc, m, false); err != nil {
					failed++
					fmt.Fprintf(os.Stderr, "owner %s: %s\n", m.OwnerID, err)
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d owners failed the check; nothing was linked", failed, len(owners))
			}
			fmt.Printf("%d owners checked\n", len(owners))
			if cl.Bool("check") {
				return nil
			}

			// pass 2: one transaction per owner
			linked, already, wallets := 0, 0, 0
			for i, m := range owners {
				rep, err := linkOwner(ctx, st, svc, m, true)
				if err != nil {
					return fmt.Errorf("owner %s: %w\n%d owners were linked before it; run again: linked owners are skipped", m.OwnerID, err, i)
				}
				if rep.AlreadyLinked {
					already++
					continue
				}
				linked++
				wallets += rep.Wallets
				fmt.Printf("owner %s: linked to %s, %d wallets checked, %d keys signed, %d stored, %d cold lists\n",
					m.OwnerID, m.KeyID, rep.Wallets, rep.KeysSigned, rep.KeysCreated, rep.ColdLists)
			}
			fmt.Printf("linked: %d (%d wallets checked), linked before: %d\n", linked, wallets, already)
			return nil
		},
	}
}

// signerTools is what the dv-signer commands work with.
type signerTools struct {
	st       store.IStore
	rem      *remote.Signer
	svc      *wallets.Service
	identity ed25519.PublicKey
	close    func()
}

func openSignerTools(ctx context.Context, cl *cli.Command) (*signerTools, error) {
	conf, err := config.Load[config.Config](cl.StringSlice("configs"), envPrefix)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	l := logger.NewExtended(append(defaultLoggerOpts(), logger.WithConfig(conf.Log))...)

	identity, err := conf.Signer.Identity()
	if err != nil {
		return nil, err
	}
	psql, err := postgres.New(ctx, conf.Postgres, l)
	if err != nil {
		return nil, fmt.Errorf("failed to init postgres: %w", err)
	}
	st := store.New(psql)
	keys := wallets.NewSignerKeys(st)
	rem, err := remote.New(conf.Signer, keys, remote.Networks{TON: conf.Blockchain.TON.Enabled})
	if err != nil {
		return nil, fmt.Errorf("dv-signer client: %w", err)
	}
	sdk := walletsdk.New(walletsdk.Config{TON: walletsdk.TonConfig{Network: conf.Blockchain.TON.Network}})
	return &signerTools{
		st:       st,
		rem:      rem,
		svc:      wallets.New(l, conf, st, nil, sdk, rem, keys, identity),
		identity: identity,
		close:    func() { _ = l.Sync() },
	}, nil
}

// importResultLine is a line of the --out file of dv-signer admin import-owners.
type importResultLine struct {
	OwnerID string          `json:"owner_id"`
	Result  json.RawMessage `json:"result"`
}

func readImportResult(path string) ([]importResultLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var lines []importResultLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for n := 1; sc.Scan(); n++ {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		var line importResultLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, errors.New("the file has no owners")
	}
	return lines, nil
}

// migratedOwner gets the signed keys of the owner's key and verifies the cold lists.
func migratedOwner(ctx context.Context, rem *remote.Signer, identity ed25519.PublicKey, line importResultLine) (wallets.MigratedOwner, error) {
	var m wallets.MigratedOwner
	ownerID, err := uuid.Parse(line.OwnerID)
	if err != nil {
		return m, fmt.Errorf("owner id %q: %w", line.OwnerID, err)
	}
	resp := new(signerv1.ImportOwnerResponse)
	if err := protojson.Unmarshal(line.Result, resp); err != nil {
		return m, fmt.Errorf("owner %s: result: %w", ownerID, err)
	}
	if resp.GetKeyId() == "" {
		return m, fmt.Errorf("owner %s: no key id in the result", ownerID)
	}

	m = wallets.MigratedOwner{OwnerID: ownerID, KeyID: resp.GetKeyId()}
	if m.Keys, err = rem.AccountKeysOf(ctx, m.KeyID); err != nil {
		return m, fmt.Errorf("owner %s: account keys of %s: %w", ownerID, m.KeyID, err)
	}
	for _, cl := range resp.GetColdLists() {
		if cl.GetKeyId() != m.KeyID {
			return m, fmt.Errorf("owner %s: cold list of another key %s", ownerID, cl.GetKeyId())
		}
		chain, err := signerpb.ColdListChain(cl.GetChain())
		if err != nil {
			return m, fmt.Errorf("owner %s: %w", ownerID, err)
		}
		list, err := signerpb.ColdList(identity, chain, cl)
		if err != nil {
			return m, fmt.Errorf("owner %s: %w", ownerID, err)
		}
		m.ColdLists = append(m.ColdLists, list)
	}
	return m, nil
}

// linkOwner links one owner in its own transaction; without commit it is rolled back.
func linkOwner(ctx context.Context, st store.IStore, svc *wallets.Service, m wallets.MigratedOwner, commit bool) (wallets.LinkReport, error) {
	var rep wallets.LinkReport
	errRollback := errors.New("check only")
	err := pgx.BeginTxFunc(ctx, st.PSQLConn(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		if rep, err = svc.LinkMigrated(ctx, tx, m); err != nil {
			return err
		}
		if !commit {
			return errRollback
		}
		return nil
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	return rep, err
}
