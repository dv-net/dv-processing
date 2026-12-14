package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dv-net/dv-signer/pkg/attest"
	"github.com/dv-net/dv-signer/pkg/joincode"
	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/urfave/cli/v3"

	"github.com/dv-net/dv-processing/internal/signer/remote"
)

func joinSignerCMD() *cli.Command {
	return &cli.Command{
		Name:  "join",
		Usage: "connect this processing to dv-signer with a join code (dv-signer admin join-token)",
		Description: "Creates the processing key and certificate if they do not exist (the key never leaves this host),\n" +
			"connects to dv-signer, verifying it by the pin in the code, registers the certificate and writes\n" +
			"the signer section of the config: addr, server_pin, cert_file, key_file, identity_public_key.\n" +
			"Restart processing afterwards.",
		ArgsUsage: "<code>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config", Aliases: []string{"c"}, Value: "config.yaml", Usage: "config file to update"},
			&cli.StringFlag{Name: "cert", Usage: "client certificate (default: signer.cert_file, or signer/client.pem next to the config)"},
			&cli.StringFlag{Name: "key", Usage: "client private key (default: signer.key_file, or signer/client.key next to the config)"},
			&cli.BoolFlag{Name: "force", Usage: "allow a different signer identity than the one in the config " +
				"(a new vault: keys of existing owners are not in it)"},
		},
		Action: func(ctx context.Context, cl *cli.Command) error {
			if cl.Args().Len() != 1 {
				return errors.New("usage: dv-processing signer join [-c config.yaml] <code>")
			}
			return joinSigner(ctx, cl)
		},
	}
}

// signerSection is the part of the config that join reads.
type signerSection struct {
	Signer struct {
		CertFile          string `yaml:"cert_file"`
		KeyFile           string `yaml:"key_file"`
		IdentityPublicKey string `yaml:"identity_public_key"`
	} `yaml:"signer"`
}

func joinSigner(ctx context.Context, cl *cli.Command) error {
	code, err := joincode.Parse(cl.Args().First())
	if err != nil {
		return err
	}

	confPath, err := filepath.Abs(cl.String("config"))
	if err != nil {
		return err
	}
	data, err := os.ReadFile(confPath)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	var cur signerSection
	if err := yaml.Unmarshal(data, &cur); err != nil {
		return fmt.Errorf("parse %s: %w", confPath, err)
	}

	certFile := firstNonEmpty(cl.String("cert"), cur.Signer.CertFile, filepath.Join(filepath.Dir(confPath), "signer", "client.pem"))
	keyFile := firstNonEmpty(cl.String("key"), cur.Signer.KeyFile, filepath.Join(filepath.Dir(confPath), "signer", "client.key"))
	if certFile, err = filepath.Abs(certFile); err != nil {
		return err
	}
	if keyFile, err = filepath.Abs(keyFile); err != nil {
		return err
	}

	cert, created, err := remote.ClientCertificate(certFile, keyFile)
	if err != nil {
		return err
	}
	if created {
		fmt.Printf("created the processing key %s and certificate %s\n", keyFile, certFile)
	} else {
		fmt.Printf("using the processing key %s\n", keyFile)
	}

	resp, err := remote.Join(ctx, code, cert, 30*time.Second)
	if err != nil {
		return err
	}
	identity := hex.EncodeToString(resp.IdentityPublicKey)
	if old := cur.Signer.IdentityPublicKey; old != "" && !strings.EqualFold(old, identity) && !cl.Bool("force") {
		return fmt.Errorf("this dv-signer has another identity than signer.identity_public_key in %s:\n"+
			"  config: %s\n  signer: %s\n"+
			"the keys of existing owners are in the old signer; join anyway with --force", confPath, old, identity)
	}

	// The client certificate is registered: write what processing needs to connect.
	serverPin := hex.EncodeToString(code.ServerPin[:])
	err = setSignerConfig(confPath, [][2]string{
		{"addr", code.Addr},
		{"server_pin", serverPin},
		{"cert_file", certFile},
		{"key_file", keyFile},
		{"identity_public_key", identity},
	})
	if err != nil {
		return fmt.Errorf("dv-signer registered this processing, but the config was not updated: %w", err)
	}

	sum := sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo)
	fmt.Printf("joined dv-signer at %s as %q (%s), client pin %s\n",
		code.Addr, resp.ClientName, strings.ToLower(strings.TrimPrefix(resp.Role.String(), "ROLE_")), hex.EncodeToString(sum[:]))
	fmt.Printf("signer identity fingerprint: %s\n", attest.Fingerprint(resp.IdentityPublicKey))
	fmt.Printf("updated the signer section of %s; restart processing to apply it\n", confPath)
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// setSignerConfig sets signer.<key> values in a YAML config, keeping the rest of the
// file and its comments. The file is replaced atomically with the same mode and owner.
func setSignerConfig(path string, values [][2]string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	file, err := parser.ParseBytes(data, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}

	if err := setSignerValues(file, values); err != nil {
		return err
	}

	out := []byte(file.String())
	if !strings.HasSuffix(string(out), "\n") {
		out = append(out, '\n')
	}

	// Check the result before replacing the file.
	var check signerSection
	if err := yaml.Unmarshal(out, &check); err != nil {
		return fmt.Errorf("updated config does not parse: %w", err)
	}
	for _, kv := range values {
		got := map[string]string{"cert_file": check.Signer.CertFile, "key_file": check.Signer.KeyFile, "identity_public_key": check.Signer.IdentityPublicKey}
		if want, ok := got[kv[0]]; ok && want != kv[1] {
			return fmt.Errorf("updated config has signer.%s = %q, want %q", kv[0], want, kv[1])
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(tmp.Name(), int(st.Uid), int(st.Gid)); err != nil && !errors.Is(err, fs.ErrPermission) {
			return err
		}
	}
	return os.Rename(tmp.Name(), path)
}

// setSignerValues edits the parsed config: replaces or adds every signer.<key>, adding
// the signer section if it is missing or empty.
func setSignerValues(file *ast.File, values [][2]string) error {
	signerPath, err := yaml.PathString("$.signer")
	if err != nil {
		return err
	}
	node, err := signerPath.FilterFile(file)
	switch {
	case err != nil || node == nil:
		root, err := yaml.PathString("$")
		if err != nil {
			return err
		}
		if err := root.MergeFromReader(file, strings.NewReader("signer:\n"+signerYAML(values, "  "))); err != nil {
			return fmt.Errorf("add signer: %w", err)
		}
		return nil
	case node.Type() == ast.NullType:
		if err := signerPath.ReplaceWithReader(file, strings.NewReader(signerYAML(values, ""))); err != nil {
			return fmt.Errorf("set signer: %w", err)
		}
		return nil
	}

	for _, kv := range values {
		if err := setSignerValue(file, signerPath, kv[0], kv[1]); err != nil {
			return fmt.Errorf("set signer.%s: %w", kv[0], err)
		}
	}
	return nil
}

func setSignerValue(file *ast.File, signerPath *yaml.Path, key, value string) error {
	p, err := yaml.PathString("$.signer." + key)
	if err != nil {
		return err
	}
	if _, err := p.FilterFile(file); err == nil {
		return p.ReplaceWithReader(file, strings.NewReader(strconv.Quote(value)))
	}
	return signerPath.MergeFromReader(file, strings.NewReader(key+": "+strconv.Quote(value)+"\n"))
}

func signerYAML(values [][2]string, indent string) string {
	var b strings.Builder
	for _, kv := range values {
		fmt.Fprintf(&b, "%s%s: %s\n", indent, kv[0], strconv.Quote(kv[1]))
	}
	return b.String()
}
