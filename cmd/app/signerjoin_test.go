package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/dv-net/dv-processing/internal/config"
)

func TestSetSignerConfig(t *testing.T) {
	values := [][2]string{
		{"addr", "127.0.0.1:9443"},
		{"server_pin", strings.Repeat("ab", 32)},
		{"cert_file", "/home/dv/processing/signer/client.pem"},
		{"key_file", "/home/dv/processing/signer/client.key"},
		{"identity_public_key", strings.Repeat("cd", 32)},
	}
	cases := map[string]string{
		"no signer section": "postgres:\n  addr: \"localhost:5432\" # db\n  user: \"dv\"\n",
		"existing section":  "postgres:\n  addr: localhost:5432\n# the signer\nsigner:\n  addr: \"old:1\"\n  ca_file: /etc/ca.pem\n  timeout: 10s\nlog:\n  level: info\n",
		"empty section":     "postgres:\n  addr: localhost:5432\nsigner:\nlog:\n  level: info\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(in), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := setSignerConfig(path, values); err != nil {
				t.Fatal(err)
			}
			out, _ := os.ReadFile(path)
			var got struct {
				Postgres struct {
					Addr string `yaml:"addr"`
				} `yaml:"postgres"`
				Signer config.Signer `yaml:"signer"`
				Log    struct {
					Level string `yaml:"level"`
				} `yaml:"log"`
			}
			if err := yaml.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			s := got.Signer
			if s.Addr != values[0][1] || s.ServerPin != values[1][1] || s.CertFile != values[2][1] ||
				s.KeyFile != values[3][1] || s.IdentityPublicKey != values[4][1] {
				t.Fatalf("signer %+v\n%s", s, out)
			}
			if got.Postgres.Addr != "localhost:5432" {
				t.Fatalf("postgres lost:\n%s", out)
			}
			if strings.Contains(in, "log:") && got.Log.Level != "info" {
				t.Fatalf("log lost:\n%s", out)
			}
			if strings.Contains(in, "# the signer") && !strings.Contains(string(out), "# the signer") {
				t.Fatalf("comment lost:\n%s", out)
			}
			if strings.Contains(in, "timeout: 10s") && !strings.Contains(string(out), "timeout: 10s") {
				t.Fatalf("other signer keys lost:\n%s", out)
			}
			if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
				t.Fatalf("mode %o", info.Mode().Perm())
			}
			t.Logf("\n%s", out)
		})
	}
}
