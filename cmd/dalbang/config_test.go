package main

import (
	"crypto/rand"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/out/speech"
	"gosuda.org/dalbang/internal/port"
)

// TestLoadConfig: no file and no environment boots with every key at its
// default, the environment overrides the file, an unknown key or a value the
// server cannot use is refused with a message that says what to fix, and no
// message quotes a line of the file, which may hold an API key.
func TestLoadConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	key, inlineSecret := rand.Text(), "sk"+rand.Text()

	vaultKey, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	identity := vaultKey.String()
	brokenIdentity := identity[:len(identity)-8] + "QQQQQQQQ"

	// Identity files as age-keygen writes them, comment lines included.
	keyFile, brokenKeyFile := "vault.key", "broken.key"
	for name, key := range map[string]string{keyFile: identity, brokenKeyFile: brokenIdentity} {
		text := "# created: 2026-12-09T00:00:00Z\n# public key: age1pq1example\n" + key + "\n"
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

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
			file: "[[providers.xai.models]]\nid = \"grok-5\"\n",
			env:  map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.DataDir != "data" || c.Listen.Mode != httpin.ModeLoopback || c.Providers.XAI.APIKey != key {
					t.Errorf("config %+v, want data dir data, loopback mode and the xai key", c)
				}
			},
		},
		{
			name: "nothing set",
			check: func(t *testing.T, c config) {
				for _, n := range c.Providers.named() {
					if n.p.APIKey != "" || len(n.p.Models) != 0 {
						t.Errorf("provider %s %+v, want no key and no models", n.name, *n.p)
					}
				}
				if c.DataDir != "data" || c.MonthlyTokenBudget != 0 || c.DefaultModel != "" {
					t.Errorf("config %+v, want data dir data, no budget and no default model", c)
				}
			},
		},
		{
			name: "models, default model, budget and media",
			file: "default_model = \"anthropic/claude-opus-5-5\"\nmonthly_token_budget = 1000\n" +
				"[media]\nimage = \"openai/gpt-image-2\"\n" +
				"[providers.anthropic]\nbase_url = \"https://gateway.example/anthropic\"\n" +
				"[[providers.anthropic.models]]\nid = \"claude-opus-5-5\"\nimage_input = true\ncomputer = \"functions\"\n" +
				"screenshot_long_edge = 1568\nscreenshot_pixels = 1150000\nweb_search = true\n",
			env: map[string]string{
				"DALBANG_PROVIDERS_ANTHROPIC_API_KEY":  key,
				"DALBANG_PROVIDERS_ANTHROPIC_BASE_URL": "https://other.example",
				"DALBANG_MONTHLY_TOKEN_BUDGET":         "5000000",
				"DALBANG_MEDIA_VIDEO":                  "xai/grok-imagine-video",
			},
			check: func(t *testing.T, c config) {
				p := c.Providers.Anthropic
				want := port.ModelCapabilities{
					ImageInput: true, Computer: port.ComputerFunctions,
					Screenshot: port.ScreenshotLimit{LongEdge: 1568, Pixels: 1150000}, Search: port.SearchSources{Web: true},
				}
				if p.APIKey != key || p.BaseURL != "https://other.example" || len(p.Models) != 1 || p.Models[0].capabilities() != want {
					t.Errorf("anthropic %+v, want the key, the environment's base URL and one model with %+v", p, want)
				}
				if c.DefaultModel != "anthropic/claude-opus-5-5" || c.MonthlyTokenBudget != 5000000 ||
					c.Media != (mediaModels{Image: "openai/gpt-image-2", Video: "xai/grok-imagine-video"}) {
					t.Errorf("config %+v, want the file's default model and image model, the environment's budget and video model", c)
				}
			},
		},
		{
			name:    "a key with no models",
			env:     map[string]string{"DALBANG_PROVIDERS_OPENAI_API_KEY": key},
			wantErr: []string{"providers.openai has an API key but no models", "[[providers.openai.models]]"},
			hidden:  []string{key},
		},
		{
			name: "a telemetry endpoint with headers",
			file: "[telemetry]\nendpoint = \"https://collector.example.com:4318/v1/logs\"\nheaders_env = \"OTLP_HEADERS\"\n",
			env:  map[string]string{"OTLP_HEADERS": "Authorization=Bearer%20" + key + " , X-Tenant=t1"},
			check: func(t *testing.T, c config) {
				want := map[string]string{"Authorization": "Bearer " + key, "X-Tenant": "t1"}
				if len(c.Telemetry.headers) != len(want) || c.Telemetry.headers["Authorization"] != want["Authorization"] || c.Telemetry.headers["X-Tenant"] != "t1" {
					t.Errorf("headers %v, want %v", c.Telemetry.headers, want)
				}
			},
		},
		{
			name: "a plain-HTTP collector on loopback",
			env:  map[string]string{"DALBANG_TELEMETRY_ENDPOINT": "http://127.0.0.1:4318/v1/logs"},
			check: func(t *testing.T, c config) {
				if c.Telemetry.Endpoint != "http://127.0.0.1:4318/v1/logs" {
					t.Errorf("endpoint %q, want the environment's", c.Telemetry.Endpoint)
				}
			},
		},
		{
			name:    "a plain-HTTP collector off loopback",
			env:     map[string]string{"DALBANG_TELEMETRY_ENDPOINT": "http://collector.example.com:4318/v1/logs"},
			wantErr: []string{"telemetry.endpoint (DALBANG_TELEMETRY_ENDPOINT)", "https"},
		},
		{
			name:    "malformed telemetry headers",
			env:     map[string]string{"DALBANG_TELEMETRY_ENDPOINT": "https://c.example/v1/logs", "DALBANG_TELEMETRY_HEADERS_ENV": "OTLP_HEADERS", "OTLP_HEADERS": "token" + key},
			wantErr: []string{"OTLP_HEADERS", "key=value pairs"},
			hidden:  []string{key},
		},
		{
			name:    "telemetry headers without an endpoint",
			env:     map[string]string{"DALBANG_TELEMETRY_HEADERS_ENV": "OTLP_HEADERS", "OTLP_HEADERS": "a=b"},
			wantErr: []string{"telemetry.endpoint"},
		},
		{
			name: "the built-in computer tools",
			file: "[[providers.anthropic.models]]\nid = \"claude-opus-5-5\"\ncomputer = \"toolset\"\n" +
				"[[providers.openai.models]]\nid = \"computer-use\"\ncomputer = \"actions\"\n",
			check: func(t *testing.T, c config) {
				anthropic, openai := c.Providers.Anthropic.Models, c.Providers.OpenAI.Models
				if len(anthropic) != 1 || anthropic[0].capabilities().Computer != port.ComputerToolset ||
					len(openai) != 1 || openai[0].capabilities().Computer != port.ComputerActions {
					t.Errorf("anthropic models %+v, openai models %+v; want the toolset and the actions tool", anthropic, openai)
				}
			},
		},
		{
			name:    "default model not listed",
			file:    "default_model = \"xai/grok-5\"\n",
			wantErr: []string{"default_model", "DALBANG_DEFAULT_MODEL", "xai/grok-5", "[[providers.xai.models]]"},
		},
		{
			name:    "default model without a provider",
			env:     map[string]string{"DALBANG_DEFAULT_MODEL": "grok-5"},
			wantErr: []string{"default_model", "provider/id"},
		},
		{
			name:    "negative budget",
			file:    "monthly_token_budget = -1\n",
			wantErr: []string{"monthly_token_budget", "DALBANG_MONTHLY_TOKEN_BUDGET"},
		},
		{
			name:    "budget that is not a number",
			env:     map[string]string{"DALBANG_MONTHLY_TOKEN_BUDGET": "lots"},
			wantErr: []string{"monthly_token_budget", "DALBANG_MONTHLY_TOKEN_BUDGET", "whole number"},
		},
		{
			name:    "video from a provider that makes none",
			file:    "[media]\nvideo = \"openai/sora\"\n",
			wantErr: []string{"media.video", "DALBANG_MEDIA_VIDEO", "openai makes none"},
		},
		{
			name:    "unknown keys",
			file:    "[listen]\nmod = \"proxy\"\n[providers.xai]\napi_kye = \"" + inlineSecret + "\"\n",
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
			file: "[providers.xai]\napi_key_env = \"XAI_KEY\"\n[[providers.xai.models]]\nid = \"grok-5\"\n",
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
				"[providers.anthropic]\napi_key_env = \"ANTHROPIC_KEY\"\n[[providers.anthropic.models]]\nid = \"claude-opus-5-5\"\n",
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
				"DALBANG_LISTEN_MODE":       "acme",
				"DALBANG_LISTEN_ACME_HOSTS": "a.example, b.example",
			},
			check: func(t *testing.T, c config) {
				if !slices.Equal(c.Listen.ACMEHosts, []string{"a.example", "b.example"}) || c.Listen.ACMECacheDir != filepath.Join("data", "acme") {
					t.Errorf("listen %+v, want two hosts and the cache under the data directory", c.Listen)
				}
			},
		},
		{
			name: "plain HTTP on every interface",
			env:  map[string]string{"DALBANG_LISTEN_ADDR": "0.0.0.0:8080"},
			wantErr: []string{
				"listen.addr", "DALBANG_LISTEN_ADDR", "resolves to 0.0.0.0", "127.0.0.1:8080", "localhost:8080",
				"listen.mode", "DALBANG_LISTEN_MODE", `"proxy"`, `"acme"`,
			},
			hidden: []string{"::ffff:"},
		},
		{
			name: "proxy mode on every interface",
			env: map[string]string{
				"DALBANG_LISTEN_MODE": "proxy", "DALBANG_LISTEN_ADDR": "0.0.0.0:8080",
			},
			wantErr: []string{"listen.addr", "DALBANG_LISTEN_ADDR", "127.0.0.1:8080", "localhost:8080", "Unix socket"},
			hidden:  []string{"listen.mode", `"proxy"`},
		},
		{
			name:    "plain HTTP with no host",
			env:     map[string]string{"DALBANG_LISTEN_ADDR": ":8080"},
			wantErr: []string{"listen.addr", "DALBANG_LISTEN_ADDR", "names no host", "127.0.0.1:8080"},
		},
		{
			name:    "acme without hosts",
			env:     map[string]string{"DALBANG_LISTEN_MODE": "acme"},
			wantErr: []string{"listen.acme_hosts", "DALBANG_LISTEN_ACME_HOSTS"},
		},
		{
			name: "public origin from the environment",
			env:  map[string]string{"DALBANG_LISTEN_PUBLIC_ORIGIN": "https://dalbang.example"},
			check: func(t *testing.T, c config) {
				if c.Listen.PublicOrigin != "https://dalbang.example" {
					t.Errorf("public origin %q, want the one from DALBANG_LISTEN_PUBLIC_ORIGIN", c.Listen.PublicOrigin)
				}
			},
		},
		{
			name:    "public origin with a path",
			env:     map[string]string{"DALBANG_LISTEN_PUBLIC_ORIGIN": "https://dalbang.example/app"},
			wantErr: []string{"listen.public_origin", "DALBANG_LISTEN_PUBLIC_ORIGIN", "nothing after"},
		},
		{
			name: "trusted proxies from the file",
			file: "[listen]\ntrusted_proxies = [\"127.0.0.1/32\", \"10.0.0.0/8\"]\n",
			check: func(t *testing.T, c config) {
				if want := []string{"127.0.0.1/32", "10.0.0.0/8"}; !slices.Equal(c.Listen.http().TrustedProxies, want) {
					t.Errorf("trusted proxies %v, want %v", c.Listen.http().TrustedProxies, want)
				}
			},
		},
		{
			name: "trusted proxies from the environment, separated by commas or spaces",
			env:  map[string]string{"DALBANG_LISTEN_TRUSTED_PROXIES": "127.0.0.1/32, 10.0.0.0/8 fd00::/8"},
			check: func(t *testing.T, c config) {
				if want := []string{"127.0.0.1/32", "10.0.0.0/8", "fd00::/8"}; !slices.Equal(c.Listen.TrustedProxies, want) {
					t.Errorf("trusted proxies %v, want %v", c.Listen.TrustedProxies, want)
				}
			},
		},
		{
			name:    "a trusted proxy that is no prefix",
			env:     map[string]string{"DALBANG_LISTEN_TRUSTED_PROXIES": "10.0.0.1"},
			wantErr: []string{"listen.trusted_proxies", "DALBANG_LISTEN_TRUSTED_PROXIES", "not a CIDR prefix"},
		},
		{
			name:    "unknown listen mode",
			env:     map[string]string{"DALBANG_LISTEN_MODE": "tls"},
			wantErr: []string{"listen.mode", "DALBANG_LISTEN_MODE"},
		},
		{
			name: "computers from the file, on the host default unless a platform is set",
			file: "[computers]\nimage = \"/srv/desktop.oci.tar\"\n",
			env:  map[string]string{"DALBANG_VAULT_IDENTITY_FILE": keyFile},
			check: func(t *testing.T, c config) {
				if c.Computers.Image != "/srv/desktop.oci.tar" || c.Computers.Platform != defaultComputerPlatform() || !c.Computers.lan.Empty() {
					t.Errorf("computers %+v, want the file's image on the host default and no LAN range", c.Computers)
				}
			},
		},
		{
			name: "a LAN list from the file",
			file: "[computers]\nimage = \"/srv/desktop.oci.tar\"\nlan_allowlist = [\"192.168.1.0/24\", \"fd00::/8\"]\n",
			env:  map[string]string{"DALBANG_VAULT_IDENTITY_FILE": keyFile},
			check: func(t *testing.T, c config) {
				if want := []string{"192.168.1.0/24", "fd00::/8"}; !slices.Equal(c.Computers.LANAllowlist, want) ||
					!c.Computers.lan.Contains(netip.MustParseAddr("192.168.1.10")) || c.Computers.lan.Contains(netip.MustParseAddr("192.168.2.1")) {
					t.Errorf("computers %+v, want the file's two ranges, parsed", c.Computers)
				}
			},
		},
		{
			name: "a LAN list from the environment, separated by commas or spaces",
			env: map[string]string{
				"DALBANG_COMPUTERS_IMAGE": "/srv/desktop.oci.tar", "DALBANG_VAULT_IDENTITY_FILE": keyFile,
				"DALBANG_COMPUTERS_LAN_ALLOWLIST": "192.168.1.0/24, 172.16.5.0/24 fd00::/8",
			},
			check: func(t *testing.T, c config) {
				if want := []string{"192.168.1.0/24", "172.16.5.0/24", "fd00::/8"}; !slices.Equal(c.Computers.LANAllowlist, want) {
					t.Errorf("LAN list %v, want %v", c.Computers.LANAllowlist, want)
				}
			},
		},
		{
			name:    "a LAN list that names a public range",
			file:    "[computers]\nimage = \"/srv/desktop.oci.tar\"\nlan_allowlist = [\"192.168.1.0/24\", \"8.8.8.0/24\"]\n",
			env:     map[string]string{"DALBANG_VAULT_IDENTITY_FILE": keyFile},
			wantErr: []string{"computers.lan_allowlist", "DALBANG_COMPUTERS_LAN_ALLOWLIST", "8.8.8.0/24", "not inside the private ranges"},
		},
		{
			name:    "a LAN list that names the metadata address",
			env:     map[string]string{"DALBANG_COMPUTERS_IMAGE": "/srv/desktop.oci.tar", "DALBANG_COMPUTERS_LAN_ALLOWLIST": "169.254.169.254/32"},
			wantErr: []string{"computers.lan_allowlist", "169.254.169.254/32", "not inside the private ranges"},
		},
		{
			name:    "a LAN list that names the guest's own network",
			env:     map[string]string{"DALBANG_COMPUTERS_IMAGE": "/srv/desktop.oci.tar", "DALBANG_COMPUTERS_LAN_ALLOWLIST": "10.0.0.0/8"},
			wantErr: []string{"computers.lan_allowlist", "overlaps the guest's own network 10.0.2.0/24"},
		},
		{
			name:    "a LAN list that is no prefix",
			env:     map[string]string{"DALBANG_COMPUTERS_IMAGE": "/srv/desktop.oci.tar", "DALBANG_COMPUTERS_LAN_ALLOWLIST": "nas.example.com"},
			wantErr: []string{"computers.lan_allowlist", "DALBANG_COMPUTERS_LAN_ALLOWLIST", "not a CIDR prefix"},
		},
		{
			name:    "a LAN list without computers",
			env:     map[string]string{"DALBANG_COMPUTERS_LAN_ALLOWLIST": "192.168.1.0/24"},
			wantErr: []string{"computers.lan_allowlist", "DALBANG_COMPUTERS_LAN_ALLOWLIST", "computers.image", "DALBANG_COMPUTERS_IMAGE"},
		},
		{
			name:    "computers without the vault identity, which seals their checkpoints",
			file:    "[computers]\nimage = \"/srv/desktop.oci.tar\"\n",
			wantErr: []string{"vault.identity_file", "DALBANG_VAULT_IDENTITY_FILE", "vault.identity_env", "DALBANG_VAULT_IDENTITY_ENV", "age-keygen"},
		},
		{
			name: "the vault identity from the file age-keygen wrote",
			file: "[vault]\nidentity_file = \"" + keyFile + "\"\n",
			check: func(t *testing.T, c config) {
				if c.Vault.identity == nil || c.Vault.identity.String() != identity {
					t.Errorf("the vault identity is not the one %s holds", keyFile)
				}
			},
		},
		{
			name:    "a vault identity file that is not an age post-quantum key",
			env:     map[string]string{"DALBANG_VAULT_IDENTITY_FILE": brokenKeyFile},
			wantErr: []string{"vault.identity_file", "DALBANG_VAULT_IDENTITY_FILE", brokenKeyFile, "AGE-SECRET-KEY-PQ-1"},
			hidden:  []string{brokenIdentity, brokenIdentity[20:40]},
		},
		{
			name:    "a vault identity file that is missing",
			env:     map[string]string{"DALBANG_VAULT_IDENTITY_FILE": "missing.key"},
			wantErr: []string{"vault.identity_file", "missing.key", "cannot be read"},
		},
		{
			name:    "both ways to give the vault identity",
			file:    "[vault]\nidentity_file = \"" + keyFile + "\"\nidentity_env = \"VAULT_KEY\"\n",
			env:     map[string]string{"VAULT_KEY": identity},
			wantErr: []string{"identity_file", "identity_env", "keep one"},
		},
		{
			name: "the vault identity from the variable the file names",
			file: "[vault]\nidentity_env = \"VAULT_KEY\"\n",
			env:  map[string]string{"VAULT_KEY": identity},
			check: func(t *testing.T, c config) {
				if c.Vault.identity == nil || c.Vault.identity.String() != identity {
					t.Error("the vault identity is not the one VAULT_KEY holds")
				}
			},
		},
		{
			name:    "a vault identity variable that holds no age key",
			env:     map[string]string{"DALBANG_VAULT_IDENTITY_ENV": "VAULT_KEY", "VAULT_KEY": brokenIdentity},
			wantErr: []string{"vault.identity_env", "VAULT_KEY", "AGE-SECRET-KEY-PQ-1"},
			hidden:  []string{brokenIdentity, brokenIdentity[20:40]},
		},
		{
			name:    "a vault identity variable that is not set",
			file:    "[vault]\nidentity_env = \"VAULT_KEY\"\n",
			wantErr: []string{"VAULT_KEY"},
		},
		{
			name: "Auto Review's model, listed under a provider with a key",
			file: "auto_review_model = \"xai/grok-5-mini\"\n[[providers.xai.models]]\nid = \"grok-5\"\n[[providers.xai.models]]\nid = \"grok-5-mini\"\n",
			env:  map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.AutoReviewModel != "xai/grok-5-mini" {
					t.Errorf("auto_review_model %q, want xai/grok-5-mini", c.AutoReviewModel)
				}
			},
		},
		{
			name:    "Auto Review's model not listed",
			file:    "[[providers.xai.models]]\nid = \"grok-5\"\n",
			env:     map[string]string{"DALBANG_PROVIDERS_XAI_API_KEY": key, "DALBANG_AUTO_REVIEW_MODEL": "xai/grok-5-mini"},
			wantErr: []string{"auto_review_model", "DALBANG_AUTO_REVIEW_MODEL", "xai/grok-5-mini", "[[providers.xai.models]]"},
		},
		{
			name:    "Auto Review's model under a provider without a key",
			file:    "auto_review_model = \"openai/gpt-5\"\n[[providers.openai.models]]\nid = \"gpt-5\"\n",
			wantErr: []string{"auto_review_model", "providers.openai has no API key"},
		},
		{
			name:    "Auto Review's model without a provider",
			env:     map[string]string{"DALBANG_AUTO_REVIEW_MODEL": "grok-5"},
			wantErr: []string{"auto_review_model", "provider/id"},
		},
		{
			name:    "a computer platform without an image",
			env:     map[string]string{"DALBANG_COMPUTERS_PLATFORM": "systrap"},
			wantErr: []string{"computers.image", "DALBANG_COMPUTERS_IMAGE"},
		},
		{
			name:    "a config file named on the command line must exist",
			path:    "missing.toml",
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

// TestConfig_mcpRedirectsToTheAPICallback: an OAuth sign-in returns to the
// API's /v1/mcp/oauth/callback on the public origin, the address clients
// registered with, so a sign-in registers no client again for the route it
// returns by; a server with no public origin has no address to return to.
func TestConfig_mcpRedirectsToTheAPICallback(t *testing.T) {
	c := config{Listen: listen{Mode: httpin.ModeProxy, PublicOrigin: "https://dalbang.example.com"}}

	if got, want := c.mcp().RedirectURI, "https://dalbang.example.com/v1/mcp/oauth/callback"; got != want {
		t.Errorf("the redirect URI is %q, want %q", got, want)
	}

	c.Listen.PublicOrigin = ""

	if got := c.mcp().RedirectURI; got != "" {
		t.Errorf("a proxied server with no public origin returns to %q, want no address", got)
	}
}

// TestLoadConfig_speech: every speech key is read from the file and from
// its environment variable, the dialect defaults to openai, a provider key
// that pays only for the realtime model is accepted, and each setting the
// adapters could not use is refused, naming the key and its variable and
// never quoting a secret.
func TestLoadConfig_speech(t *testing.T) {
	t.Chdir(t.TempDir())

	key, speechKey, password := rand.Text(), rand.Text(), rand.Text()

	cases := []struct {
		name    string
		file    string
		env     map[string]string
		check   func(t *testing.T, c config)
		wantErr []string
		hidden  []string
	}{
		{
			name: "every key from the environment",
			env: map[string]string{
				"DALBANG_SPEECH_BASE_URL":                     "http://127.0.0.1:8000/v1",
				"DALBANG_SPEECH_API_KEY":                      speechKey,
				"DALBANG_SPEECH_DIALECT":                      "openai",
				"DALBANG_SPEECH_TRANSCRIPTION_MODEL":          "whisper-large-v3",
				"DALBANG_SPEECH_SPEECH_MODEL":                 "kokoro",
				"DALBANG_SPEECH_VOICE":                        "af_heart",
				"DALBANG_SPEECH_REALTIME_MODEL":               "openai/gpt-realtime-2.1",
				"DALBANG_SPEECH_REALTIME_VOICE":               "marin",
				"DALBANG_SPEECH_REALTIME_TRANSCRIPTION_MODEL": "gpt-4o-transcribe",
				"DALBANG_PROVIDERS_OPENAI_API_KEY":            key,
			},
			check: func(t *testing.T, c config) {
				want := speechSettings{
					BaseURL: "http://127.0.0.1:8000/v1", APIKey: speechKey, Dialect: speech.DialectOpenAI,
					TranscriptionModel: "whisper-large-v3", SpeechModel: "kokoro", Voice: "af_heart",
					RealtimeModel: "openai/gpt-realtime-2.1", RealtimeVoice: "marin", RealtimeTranscriptionModel: "gpt-4o-transcribe",
				}
				if c.Speech != want {
					t.Errorf("speech %+v, want %+v", c.Speech, want)
				}
			},
		},
		{
			name: "the file, its key by variable, the dialect defaulted and one key overridden",
			file: "[speech]\nbase_url = \"https://api.openai.com/v1\"\napi_key_env = \"SPEECH_KEY\"\n" +
				"transcription_model = \"gpt-4o-transcribe\"\nspeech_model = \"gpt-4o-mini-tts\"\nvoice = \"alloy\"\n" +
				"realtime_model = \"xai/grok-voice-3.0\"\nrealtime_voice = \"eve\"\n" +
				"[providers.xai]\napi_key_env = \"XAI_KEY\"\n[[providers.xai.models]]\nid = \"grok-5\"\n",
			env: map[string]string{"SPEECH_KEY": speechKey, "XAI_KEY": key, "DALBANG_SPEECH_VOICE": "coral"},
			check: func(t *testing.T, c config) {
				s := c.Speech
				if s.APIKey != speechKey || s.Dialect != speech.DialectOpenAI || s.Voice != "coral" || s.RealtimeModel != "xai/grok-voice-3.0" || s.RealtimeVoice != "eve" {
					t.Errorf("speech %+v, want the key from SPEECH_KEY, the openai dialect, the environment's voice and the file's realtime model", s)
				}
			},
		},
		{
			name: "an xAI endpoint with its defaults and no key",
			env:  map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai"},
			check: func(t *testing.T, c config) {
				if c.Speech.Dialect != speech.DialectXAI || c.Speech.APIKey != "" {
					t.Errorf("speech %+v, want the xai dialect without a key", c.Speech)
				}
			},
		},
		{
			name:    "a realtime model without the speech endpoint",
			env:     map[string]string{"DALBANG_SPEECH_REALTIME_MODEL": "xai/grok-voice-3.0", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			wantErr: []string{"speech.realtime_model", "DALBANG_SPEECH_REALTIME_MODEL", "speech.base_url", "DALBANG_SPEECH_BASE_URL"},
			hidden:  []string{key},
		},
		{
			name:    "a dialect without the speech endpoint",
			env:     map[string]string{"DALBANG_SPEECH_DIALECT": "xai"},
			wantErr: []string{"speech.dialect", "speech.base_url", "DALBANG_SPEECH_BASE_URL"},
		},
		{
			name:    "an unknown dialect",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "azure"},
			wantErr: []string{"speech.dialect", "DALBANG_SPEECH_DIALECT", "openai", "xai"},
		},
		{
			name:    "the openai dialect without a voice",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.openai.com/v1", "DALBANG_SPEECH_TRANSCRIPTION_MODEL": "whisper-1", "DALBANG_SPEECH_SPEECH_MODEL": "tts-1"},
			wantErr: []string{"speech.voice", "DALBANG_SPEECH_VOICE"},
		},
		{
			name:    "a speech model on xAI's speech route, which takes none",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_SPEECH_MODEL": "tts-1"},
			wantErr: []string{"speech.speech_model", "DALBANG_SPEECH_SPEECH_MODEL"},
		},
		{
			name:    "a base URL with credentials",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://user:" + password + "@speech.example/v1", "DALBANG_SPEECH_DIALECT": "xai"},
			wantErr: []string{"speech.base_url", "DALBANG_SPEECH_BASE_URL"},
			hidden:  []string{password},
		},
		{
			name:    "both a speech key and its variable",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai"},
			file:    "[speech]\napi_key = \"" + speechKey + "\"\napi_key_env = \"SPEECH_KEY\"\n",
			wantErr: []string{"speech sets both api_key and api_key_env"},
			hidden:  []string{speechKey},
		},
		{
			name:    "a speech key variable that is not set",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_API_KEY_ENV": "SPEECH_KEY"},
			wantErr: []string{"speech.api_key_env names SPEECH_KEY, which is not set"},
		},
		{
			name:    "a realtime model of a provider without one",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_MODEL": "anthropic/claude-opus-5-5", "DALBANG_PROVIDERS_ANTHROPIC_API_KEY": key},
			wantErr: []string{"speech.realtime_model", "DALBANG_SPEECH_REALTIME_MODEL", "xai or openai"},
			hidden:  []string{key},
		},
		{
			name:    "a realtime model whose provider has no key",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_MODEL": "xai/grok-voice-3.0"},
			wantErr: []string{"providers.xai.api_key", "DALBANG_PROVIDERS_XAI_API_KEY"},
		},
		{
			name:    "an OpenAI realtime model without a transcription model",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_MODEL": "openai/gpt-realtime-2.1", "DALBANG_PROVIDERS_OPENAI_API_KEY": key},
			wantErr: []string{"speech.realtime_transcription_model", "DALBANG_SPEECH_REALTIME_TRANSCRIPTION_MODEL"},
			hidden:  []string{key},
		},
		{
			name: "an xAI realtime model with its live transcription model",
			env:  map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_MODEL": "xai/grok-voice-3.0", "DALBANG_SPEECH_REALTIME_TRANSCRIPTION_MODEL": "grok-transcribe", "DALBANG_PROVIDERS_XAI_API_KEY": key},
			check: func(t *testing.T, c config) {
				if c.Speech.RealtimeTranscriptionModel != "grok-transcribe" {
					t.Errorf("speech %+v, want the realtime transcription model kept", c.Speech)
				}
			},
		},
		{
			name:    "a realtime model that is not provider/id",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_MODEL": "grok-voice-3.0"},
			wantErr: []string{"speech.realtime_model", "provider/id"},
		},
		{
			name:    "a realtime voice without a realtime model",
			env:     map[string]string{"DALBANG_SPEECH_BASE_URL": "https://api.x.ai/v1", "DALBANG_SPEECH_DIALECT": "xai", "DALBANG_SPEECH_REALTIME_VOICE": "eve"},
			wantErr: []string{"speech.realtime_voice", "speech.realtime_model", "DALBANG_SPEECH_REALTIME_MODEL"},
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

			c, err := loadConfig("", func(name string) (string, bool) {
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
