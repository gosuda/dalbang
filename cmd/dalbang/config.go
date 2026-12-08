package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"filippo.io/age"
	"github.com/pelletier/go-toml/v2"

	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

const defaultConfigPath = "dalbang.toml"

// config is the TOML config file after the environment overrides. Every key
// has a default, so a first run needs none; bots need a provider with an API
// key and its models.
type config struct {
	DataDir string `toml:"data_dir"`
	Listen  listen `toml:"listen"`
	// DefaultModel is the model clients offer first, as provider/id; empty,
	// the first model listed.
	DefaultModel string `toml:"default_model"`
	// MonthlyTokenBudget bounds each account's tokens a calendar month; 0
	// means none.
	MonthlyTokenBudget port.TokenBudget `toml:"monthly_token_budget"`
	Providers          providers        `toml:"providers"`
	Media              mediaModels      `toml:"media"`
	Computers          computers        `toml:"computers"`
	Vault              vault            `toml:"vault"`
}

// vault is the server's identity, which wraps every account's vault key: an
// age post-quantum identity, AGE-SECRET-KEY-PQ-1..., as age-keygen writes
// it, given inline or by the name of the environment variable that holds it,
// as a provider's API key is. Without it the server keeps no vault and runs
// no computers, whose checkpoints it seals.
type vault struct {
	Identity    string `toml:"identity"`
	IdentityEnv string `toml:"identity_env"`
	// identity is what resolve read from Identity.
	identity *age.HybridIdentity
}

// computers turns on the gvx computer backend: without an image the server
// runs no computers, and its computer routes say so.
type computers struct {
	// Image is the path of the desktop OCI archive.
	Image string `toml:"image"`
	// Platform is the gvx backend: kvm or systrap.
	Platform string `toml:"platform"`
}

// listen says where the API listens and how it gets TLS; internal/in/http
// documents each mode.
type listen struct {
	Mode         httpin.Mode `toml:"mode"`
	Addr         string      `toml:"addr"`
	ACMEHosts    []string    `toml:"acme_hosts"`
	ACMECacheDir string      `toml:"acme_cache_dir"`
	ACMEHTTPAddr string      `toml:"acme_http_addr"`
	PublicOrigin string      `toml:"public_origin"`
}

type providers struct {
	XAI       provider `toml:"xai"`
	OpenAI    provider `toml:"openai"`
	Anthropic provider `toml:"anthropic"`
}

type namedProvider struct {
	name string
	p    *provider
}

func (ps *providers) named() []namedProvider {
	return []namedProvider{{"xai", &ps.XAI}, {"openai", &ps.OpenAI}, {"anthropic", &ps.Anthropic}}
}

// provider is one model provider: its API key, given inline or by the name
// of the environment variable that holds it, so the file need not hold the
// secret; the endpoint, when a gateway stands in front of the provider's
// own; and the models the deployment offers from it. A provider without a
// key offers nothing.
type provider struct {
	APIKey    string        `toml:"api_key"`
	APIKeyEnv string        `toml:"api_key_env"`
	BaseURL   string        `toml:"base_url"`
	Models    []modelConfig `toml:"models"`
}

// modelConfig is one offered model and what it can do, which the operator
// states, since a provider's model list does not say.
type modelConfig struct {
	ID                 string           `toml:"id"`
	ImageInput         bool             `toml:"image_input"`
	Computer           port.ComputerUse `toml:"computer"`
	ScreenshotLongEdge int              `toml:"screenshot_long_edge"`
	ScreenshotPixels   int              `toml:"screenshot_pixels"`
	WebSearch          bool             `toml:"web_search"`
	XSearch            bool             `toml:"x_search"`
}

func (m modelConfig) capabilities() port.ModelCapabilities {
	return port.ModelCapabilities{
		ImageInput: m.ImageInput,
		Computer:   m.Computer,
		Screenshot: port.ScreenshotLimit{LongEdge: m.ScreenshotLongEdge, Pixels: m.ScreenshotPixels},
		Search:     port.SearchSources{Web: m.WebSearch, X: m.XSearch},
	}
}

// mediaModels names the model of each media tool as provider/model. The
// provider's api_key pays for it; a provider without a key offers none.
type mediaModels struct {
	Image string `toml:"image"`
	Video string `toml:"video"`
}

// setting is a key that an environment variable may set.
type setting struct {
	key string
	set func(value string) error
}

// settings lists every key of c but the model tables, which only the file
// sets. A key's environment variable is envName of it, and acme_hosts takes
// a list separated by commas or spaces there. A variable that gives a
// provider's key replaces the way the file gives it.
func (c *config) settings() []setting {
	text := func(key string, field *string) setting {
		return setting{key, func(v string) error { *field = v; return nil }}
	}

	settings := []setting{
		text("data_dir", &c.DataDir),
		{"listen.mode", func(v string) error { c.Listen.Mode = httpin.Mode(v); return nil }},
		text("listen.addr", &c.Listen.Addr),
		{"listen.acme_hosts", func(v string) error {
			c.Listen.ACMEHosts = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })

			return nil
		}},
		text("listen.acme_cache_dir", &c.Listen.ACMECacheDir),
		text("listen.acme_http_addr", &c.Listen.ACMEHTTPAddr),
		text("listen.public_origin", &c.Listen.PublicOrigin),
		text("default_model", &c.DefaultModel),
		{"monthly_token_budget", func(v string) error {
			budget, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("monthly_token_budget (%s) must be a whole number of tokens", envName("monthly_token_budget"))
			}
			c.MonthlyTokenBudget = port.TokenBudget(budget)

			return nil
		}},
		text("media.image", &c.Media.Image),
		text("media.video", &c.Media.Video),
		text("computers.image", &c.Computers.Image),
		text("computers.platform", &c.Computers.Platform),
		{"vault.identity", func(v string) error { c.Vault.Identity, c.Vault.IdentityEnv = v, ""; return nil }},
		{"vault.identity_env", func(v string) error { c.Vault.Identity, c.Vault.IdentityEnv = "", v; return nil }},
	}

	for _, n := range c.Providers.named() {
		settings = append(settings,
			setting{"providers." + n.name + ".api_key", func(v string) error { n.p.APIKey, n.p.APIKeyEnv = v, ""; return nil }},
			setting{"providers." + n.name + ".api_key_env", func(v string) error { n.p.APIKey, n.p.APIKeyEnv = "", v; return nil }},
			text("providers."+n.name+".base_url", &n.p.BaseURL),
		)
	}

	return settings
}

// envName is the environment variable that overrides key.
func envName(key string) string {
	return "DALBANG_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// loadConfig reads the TOML file at path, or at dalbang.toml when path is
// empty, where a missing file counts as an empty one. A non-empty DALBANG_
// variable then overrides its key. A key the file does not know is refused.
func loadConfig(path string, lookupEnv func(string) (string, bool)) (config, error) {
	var c config

	name := path
	if name == "" {
		name = defaultConfigPath
	}

	doc, err := os.ReadFile(filepath.Clean(name))

	switch {
	case path == "" && errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return config{}, fmt.Errorf("read config: %w", err)
	default:
		if err := decode(name, doc, &c); err != nil {
			return config{}, err
		}
	}

	if err := c.override(lookupEnv); err != nil {
		return config{}, err
	}

	return c.resolve(lookupEnv)
}

// override sets each key whose environment variable is set and not empty.
func (c *config) override(lookupEnv func(string) (string, bool)) error {
	for _, s := range c.settings() {
		if v, ok := lookupEnv(envName(s.key)); ok && v != "" {
			if err := s.set(v); err != nil {
				return err
			}
		}
	}

	return nil
}

// decode parses doc strictly. Its errors name the file, line and key but
// never quote the line, which may hold an API key; a syntax error names at
// most the one character the parser stopped at.
func decode(name string, doc []byte, c *config) error {
	err := toml.NewDecoder(bytes.NewReader(doc)).DisallowUnknownFields().Decode(c)

	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		unknown := make([]error, len(strict.Errors))
		for i, e := range strict.Errors {
			line, _ := e.Position()
			unknown[i] = fmt.Errorf("%s:%d: unknown key %s", name, line, strings.Join(e.Key(), "."))
		}

		return errors.Join(unknown...)
	}

	if syntax, ok := errors.AsType[*toml.DecodeError](err); ok {
		line, column := syntax.Position()

		return fmt.Errorf("%s:%d:%d: %w", name, line, column, syntax)
	}

	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	return nil
}

// resolve fills in the defaults, reads each api_key_env, and checks the
// budget and that the default model and the media models name what the
// config can offer.
func (c config) resolve(lookupEnv func(string) (string, bool)) (config, error) {
	if c.DataDir == "" {
		c.DataDir = "data"
	}

	if err := c.Listen.resolve(c.DataDir); err != nil {
		return config{}, err
	}

	if err := c.Providers.readKeys(lookupEnv); err != nil {
		return config{}, err
	}

	if err := c.Providers.checkModels(); err != nil {
		return config{}, err
	}

	if err := c.MonthlyTokenBudget.Validate(); err != nil {
		return config{}, fmt.Errorf("%w (%s)", err, envName("monthly_token_budget"))
	}

	if err := c.Computers.resolve(); err != nil {
		return config{}, err
	}

	if err := c.Vault.resolve(lookupEnv, c.Computers.Image != ""); err != nil {
		return config{}, err
	}

	if err := c.checkDefaultModel(); err != nil {
		return config{}, err
	}

	return c, c.Media.check()
}

// resolve defaults the platform to kvm when computers are on, and refuses a
// platform without an image, which would silently run no computers.
func (c *computers) resolve() error {
	switch {
	case c.Image != "" && c.Platform == "":
		c.Platform = "kvm"
	case c.Image == "" && c.Platform != "":
		return fmt.Errorf("computers.platform (%s) is set but computers.image (%s) is not; set the image to run computers",
			envName("computers.platform"), envName("computers.image"))
	}

	return nil
}

// resolve reads the identity, from identity_env when it names a variable.
// Its errors never quote the identity, which is a secret. Computers need one.
func (v *vault) resolve(lookupEnv func(string) (string, bool), computers bool) error {
	switch {
	case v.Identity != "" && v.IdentityEnv != "":
		return errors.New("vault sets both identity and identity_env; keep one")
	case v.IdentityEnv != "":
		identity, ok := lookupEnv(v.IdentityEnv)
		if !ok || identity == "" {
			return fmt.Errorf("vault.identity_env names %s, which is not set; set it to the vault identity", v.IdentityEnv)
		}

		v.Identity = identity
	}

	if v.Identity == "" {
		if computers {
			return fmt.Errorf("computers need the vault identity, which seals their checkpoints: set vault.identity (%s) "+
				"or vault.identity_env (%s) to a key that age-keygen makes", envName("vault.identity"), envName("vault.identity_env"))
		}

		return nil
	}

	identity, err := age.ParseHybridIdentity(strings.TrimSpace(v.Identity))
	if err != nil {
		return fmt.Errorf("vault.identity (%s) must be an AGE-SECRET-KEY-PQ-1 key as age-keygen makes it", envName("vault.identity"))
	}

	v.identity = identity

	return nil
}

// resolve fills in the listen defaults and checks the listen config as far
// as it can before the server binds: everything but where a host name
// resolves.
func (l *listen) resolve(dataDir string) error {
	if l.Mode == "" {
		l.Mode = httpin.ModeLoopback
	}

	if l.Mode == httpin.ModeACME && l.ACMECacheDir == "" {
		l.ACMECacheDir = filepath.Join(dataDir, "acme")
	}

	return l.explain(l.http().Validate())
}

func (l listen) http() httpin.Config {
	return httpin.Config{
		Mode:         l.Mode,
		Addr:         l.Addr,
		ACMEHosts:    l.ACMEHosts,
		ACMECacheDir: l.ACMECacheDir,
		ACMEHTTPAddr: l.ACMEHTTPAddr,
		PublicOrigin: l.PublicOrigin,
	}
}

// explain names the setting and the environment variable behind a listen
// failure. For a plain HTTP address off loopback it also says what to use
// instead, since plain HTTP is only safe on this host.
func (l listen) explain(err error) error {
	field, ok := errors.AsType[*httpin.FieldError](err)
	if !ok {
		return err
	}

	key := "listen." + field.Field
	named := fmt.Errorf("%s (%s): %w", key, envName(key), field.Err)

	if !errors.Is(err, httpin.ErrNotLoopback) {
		return named
	}

	_, port, _ := net.SplitHostPort(l.Addr)
	ip, name := net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("localhost", port)

	if l.Mode == httpin.ModeProxy {
		return fmt.Errorf("%w; the reverse proxy runs on this host, so use %s, %s or the absolute path of a Unix socket",
			named, ip, name)
	}

	return fmt.Errorf("%w; use %s or %s, and to serve other hosts set listen.mode (%s) to %q behind a TLS reverse proxy "+
		"on this host, or to %q for HTTPS with certificates from Let's Encrypt", named,
		ip, name, envName("listen.mode"), httpin.ModeProxy, httpin.ModeACME)
}

// readKeys reads each provider's api_key_env.
func (ps *providers) readKeys(lookupEnv func(string) (string, bool)) error {
	for _, n := range ps.named() {
		if err := n.p.readKey(n.name, lookupEnv); err != nil {
			return err
		}
	}

	return nil
}

func (p *provider) readKey(name string, lookupEnv func(string) (string, bool)) error {
	switch {
	case p.APIKeyEnv == "":
		return nil
	case p.APIKey != "":
		return fmt.Errorf("providers.%s sets both api_key and api_key_env; keep one", name)
	}

	key, ok := lookupEnv(p.APIKeyEnv)
	if !ok || key == "" {
		return fmt.Errorf("providers.%s.api_key_env names %s, which is not set; set it to the %s API key", name, p.APIKeyEnv, name)
	}
	p.APIKey = key

	return nil
}

// checkDefaultModel checks that default_model names a model listed under its
// provider.
func (c config) checkDefaultModel() error {
	if c.DefaultModel == "" {
		return nil
	}

	ref, err := parseModel(c.DefaultModel)
	if err == nil && !slices.ContainsFunc(c.Providers.of(ref.Provider).Models, func(m modelConfig) bool { return m.ID == ref.ID }) {
		err = fmt.Errorf("%s is not listed under [[providers.%s.models]]", c.DefaultModel, ref.Provider)
	}

	if err != nil {
		return fmt.Errorf("default_model (%s): %w", envName("default_model"), err)
	}

	return nil
}

// check checks that each media model names a provider that makes its kind:
// xai or openai for images, xai for videos.
func (m mediaModels) check() error {
	kinds := []struct {
		key, model string
		makers     []port.Provider
	}{
		{"media.image", m.Image, []port.Provider{port.ProviderXAI, port.ProviderOpenAI}},
		{"media.video", m.Video, []port.Provider{port.ProviderXAI}},
	}

	for _, k := range kinds {
		if k.model == "" {
			continue
		}

		ref, err := parseModel(k.model)
		if err == nil && !slices.Contains(k.makers, ref.Provider) {
			err = fmt.Errorf("%s makes none; name a model of %s", ref.Provider, k.makers)
		}

		if err != nil {
			return fmt.Errorf("%s (%s): %w", k.key, envName(k.key), err)
		}
	}

	return nil
}

// parseModel reads a model named as provider/id.
func parseModel(s string) (port.ModelRef, error) {
	provider, id, _ := strings.Cut(s, "/")
	ref := port.ModelRef{Provider: port.Provider(provider), ID: id}

	if err := ref.Validate(); err != nil {
		return port.ModelRef{}, fmt.Errorf("%q must be provider/id, such as xai/grok-5: %w", s, err)
	}

	return ref, nil
}

func (ps *providers) of(p port.Provider) *provider {
	for _, n := range ps.named() {
		if port.Provider(n.name) == p {
			return n.p
		}
	}

	return &provider{}
}

// checkModels refuses a provider with a key and no models, which would
// offer nothing the key pays for. Which computer use each provider offers is
// its model adapter's to check.
func (ps *providers) checkModels() error {
	for _, n := range ps.named() {
		if n.p.APIKey != "" && len(n.p.Models) == 0 {
			return fmt.Errorf("providers.%s has an API key but no models: list them under [[providers.%s.models]]", n.name, n.name)
		}
	}

	return nil
}
