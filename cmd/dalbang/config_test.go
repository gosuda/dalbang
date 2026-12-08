package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	httpin "gosuda.org/dalbang/internal/in/http"
)

// TestLoadConfig: one model key boots with every other key at its default,
// the environment overrides the file, an unknown key or a missing model key
// is refused with a message that says what to fix, and no message quotes a
// line of the file, which may hold an API key.
func TestLoadConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	key, inlineSecret := rand.Text(), "sk"+rand.Text()

	cases := []struct {
		name    string
		file    string // "": no file at the default path
		path    string // "": the default path
		env     map[string]string
		check   func(t *testing.T, c config)
		wantErr []string
		hidden  []string
	}{
		{
			name: "one key from the environment",
			env:  map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.DataDir != "data" || c.Listen.Mode != httpin.ModeLoopback || c.Providers.XAI.APIKey != key {
					t.Errorf("config %+v, want data dir data, loopback mode and the xai key", c)
				}
			},
		},
		{
			name:    "no model key",
			wantErr: []string{"DALBANG_PROVIDERS_XAI_API_KEY", "DALBANG_PROVIDERS_OPENAI_API_KEY", "DALBANG_PROVIDERS_ANTHROPIC_API_KEY", "api_key_env", "dalbang.toml"},
		},
		{
			name:    "unknown keys",
			file:    "[listen]\nmod = \"proxy\"\n[providers.xai]\napi_kye = \"" + inlineSecret + "\"\n",
			env:     map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"dalbang.toml:2: unknown key listen.mod", "dalbang.toml:4: unknown key providers.xai.api_kye"},
			hidden:  []string{inlineSecret},
		},
		{
			name:    "unterminated string",
			file:    "[providers.xai]\napi_key = \"" + inlineSecret + "\n",
			wantErr: []string{"dalbang.toml:2:"},
			hidden:  []string{inlineSecret},
		},
		{
			name:    "unquoted value",
			file:    "[providers.xai]\napi_key = " + inlineSecret + "\n",
			wantErr: []string{"dalbang.toml:2:"},
			hidden:  []string{inlineSecret},
		},
		{
			name:    "value of the wrong type",
			file:    "[providers.xai]\napi_key = [\"" + inlineSecret + "\"]\n",
			wantErr: []string{"dalbang.toml:2:"},
			hidden:  []string{inlineSecret},
		},
		{
			name: "a key in the environment replaces api_key_env in the file",
			file: "[providers.xai]\napi_key_env = \"XAI_KEY\"\n",
			env:  map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.Providers.XAI.APIKey != key {
					t.Errorf("xai key %q, want the one from DALBANG_PROVIDERS_XAI_API_KEY", c.Providers.XAI.APIKey)
				}
			},
		},
		{
			name: "file read, environment overrides it",
			file: "data_dir = \"/srv/dalbang\"\n[listen]\nmode = \"proxy\"\naddr = \"127.0.0.1:9000\"\n" +
				"[providers.anthropic]\napi_key_env = \"ANTHROPIC_KEY\"\n",
			env: map[string]string{"ANTHROPIC_KEY": key, "DALBANG_LISTEN_ADDR": "/run/dalbang.sock"},
			check: func(t *testing.T, c config) {
				if c.DataDir != "/srv/dalbang" || c.Listen.Mode != httpin.ModeProxy || c.Listen.Addr != "/run/dalbang.sock" ||
					c.Providers.Anthropic.APIKey != key {
					t.Errorf("config %+v, want the file's data dir and mode, the environment's addr and the anthropic key", c)
				}
			},
		},
		{
			name:    "api_key_env names an unset variable",
			file:    "[providers.openai]\napi_key_env = \"OPENAI_KEY\"\n",
			wantErr: []string{"providers.openai.api_key_env names OPENAI_KEY, which is not set"},
		},
		{
			name: "acme from the environment",
			env: map[string]string{
				"DALBANG_LISTEN_MODE":           "acme",
				"DALBANG_LISTEN_ACME_HOSTS":     "a.example, b.example",
				"DALBANG_PROVIDERS_XAI_API_KEY": key,
			},
			check: func(t *testing.T, c config) {
				if !slices.Equal(c.Listen.ACMEHosts, []string{"a.example", "b.example"}) || c.Listen.ACMECacheDir != filepath.Join("data", "acme") {
					t.Errorf("listen %+v, want two hosts and the cache under the data directory", c.Listen)
				}
			},
		},
		{
			name: "plain HTTP on every interface",
			env:  map[string]string{"DALBANG_LISTEN_ADDR": "0.0.0.0:8080", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{
				"listen.addr", "DALBANG_LISTEN_ADDR", "resolves to 0.0.0.0", "127.0.0.1:8080", "localhost:8080",
				"listen.mode", "DALBANG_LISTEN_MODE", `"proxy"`, `"acme"`,
			},
			hidden: []string{"::ffff:"},
		},
		{
			name: "proxy mode on every interface",
			env: map[string]string{
				"DALBANG_LISTEN_MODE": "proxy", "DALBANG_LISTEN_ADDR": "0.0.0.0:8080", "DALBANG_PROVIDERS_XAI_API_KEY": key,
			},
			wantErr: []string{"listen.addr", "DALBANG_LISTEN_ADDR", "127.0.0.1:8080", "localhost:8080", "Unix socket"},
			hidden:  []string{"listen.mode", `"proxy"`},
		},
		{
			name:    "plain HTTP with no host",
			env:     map[string]string{"DALBANG_LISTEN_ADDR": ":8080", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"listen.addr", "DALBANG_LISTEN_ADDR", "names no host", "127.0.0.1:8080"},
		},
		{
			name:    "acme without hosts",
			env:     map[string]string{"DALBANG_LISTEN_MODE": "acme", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"listen.acme_hosts", "DALBANG_LISTEN_ACME_HOSTS"},
		},
		{
			name: "public origin from the environment",
			env:  map[string]string{"DALBANG_LISTEN_PUBLIC_ORIGIN": "https://dalbang.example", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.Listen.PublicOrigin != "https://dalbang.example" {
					t.Errorf("public origin %q, want the one from DALBANG_LISTEN_PUBLIC_ORIGIN", c.Listen.PublicOrigin)
				}
			},
		},
		{
			name:    "public origin with a path",
			env:     map[string]string{"DALBANG_LISTEN_PUBLIC_ORIGIN": "https://dalbang.example/app", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"listen.public_origin", "DALBANG_LISTEN_PUBLIC_ORIGIN", "nothing after"},
		},
		{
			name:    "unknown listen mode",
			env:     map[string]string{"DALBANG_LISTEN_MODE": "tls", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"listen.mode", "DALBANG_LISTEN_MODE"},
		},
		{
			name: "computers from the file, on kvm unless a platform is set",
			file: "[computers]\nimage = \"/srv/desktop.oci.tar\"\n",
			env:  map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.Computers != (computers{Image: "/srv/desktop.oci.tar", Platform: "kvm"}) {
					t.Errorf("computers %+v, want the file's image on kvm", c.Computers)
				}
			},
		},
		{
			name:    "a computer platform without an image",
			env:     map[string]string{"DALBANG_COMPUTERS_PLATFORM": "systrap", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"computers.image", "DALBANG_COMPUTERS_IMAGE"},
		},
		{
			name:    "a config file named on the command line must exist",
			path:    "missing.toml",
			env:     map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"missing.toml"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.file != "" {
				if err := os.WriteFile(defaultConfigPath, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(defaultConfigPath) })
			}

			c, err := loadConfig(tc.path, func(name string) (string, bool) {
				v, ok := tc.env[name]

				return v, ok
			})

			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}
				tc.check(t, c)

				return
			}

			saysAll(t, err, tc.wantErr, tc.hidden)
		})
	}
}

// saysAll fails the test unless err says every phrase of want and none of
// hidden.
func saysAll(t *testing.T, err error, want, hidden []string) {
	t.Helper()

	if err == nil {
		t.Fatalf("loadConfig succeeded, want an error saying %q", want)
	}
	for _, phrase := range want {
		if !strings.Contains(err.Error(), phrase) {
			t.Errorf("error %q does not say %q", err, phrase)
		}
	}
	for _, secret := range hidden {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error %q holds %q", err, secret)
		}
	}
}
