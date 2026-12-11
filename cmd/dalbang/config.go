package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"filippo.io/age"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/net/http/httpguts"

	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/out/noticemail"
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
	// AutoReviewModel is the model Auto Review asks, as provider/id; empty,
	// each bot's own model.
	AutoReviewModel string `toml:"auto_review_model"`
	// MonthlyTokenBudget bounds each account's tokens a calendar month; 0
	// means none.
	MonthlyTokenBudget port.TokenBudget `toml:"monthly_token_budget"`
	Providers          providers        `toml:"providers"`
	Media              mediaModels      `toml:"media"`
	Speech             speechSettings   `toml:"speech"`
	Computers          computers        `toml:"computers"`
	Vault              vault            `toml:"vault"`
	X                  xAccount         `toml:"x"`
	Telemetry          telemetry        `toml:"telemetry"`
	Mail               mailRelay        `toml:"mail"`
}

// mailRelay is the SMTP submission relay that sends notification email,
// the last rung of an escalation; without a host the server sends none. The
// config never holds the password: password_env names the variable that
// does.
type mailRelay struct {
	Host string `toml:"host"`
	// Port is the relay's port; 0 takes the TLS mode's default, 465 or 587.
	Port int `toml:"port"`
	// TLS is implicit, the default (RFC 8314), or starttls.
	TLS         noticemail.TLSMode `toml:"tls"`
	Username    string             `toml:"username"`
	PasswordEnv string             `toml:"password_env"`
	From        string             `toml:"from"`
	// mailer is what resolve built, nil without a host.
	mailer *noticemail.Mailer
}

// telemetry turns on the export of the audit log and Action Recording to
// the operator's OpenTelemetry collector. The headers, which often carry
// the collector's credential, come only from the environment variable
// headers_env names, in the form of OTEL_EXPORTER_OTLP_HEADERS:
// key=value pairs separated by commas, each part percent-encoded.
type telemetry struct {
	// Endpoint is the collector's OTLP/HTTP logs URL, such as
	// https://collector.example.com:4318/v1/logs; empty, nothing is
	// exported.
	Endpoint   string `toml:"endpoint"`
	HeadersEnv string `toml:"headers_env"`
	// headers is what resolve read from HeadersEnv.
	headers map[string]string
}

// vault is the server's identity, which wraps every account's vault key: an
// age post-quantum identity, AGE-SECRET-KEY-PQ-1..., as age-keygen
// writes it. The config never holds it: it names the file that holds it, or
// the environment variable. Without it the server keeps no vault and runs no
// computers, whose checkpoints it seals.
type vault struct {
	IdentityFile string `toml:"identity_file"`
	IdentityEnv  string `toml:"identity_env"`
	// identity is what resolve read from IdentityFile or IdentityEnv.
	identity *age.HybridIdentity
}

// computers turns on the gvx computer backend: without an image the server
// runs no computers, and its computer routes say so.
type computers struct {
	// Image is the path of the desktop OCI archive.
	Image string `toml:"image"`
	// Platform is the gvx backend: kvm or systrap.
	Platform string `toml:"platform"`
	// LANAllowlist is the private ranges, as CIDR prefixes, that every
	// computer may reach where its team's network mode admits them: a NAS
	// or an intranet. Empty by default, which isolates the computers from
	// every private address.
	LANAllowlist []string `toml:"lan_allowlist"`

	// lan is LANAllowlist, parsed and checked by resolve.
	lan port.LANAllowlist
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
	// TrustedProxies are the reverse proxies whose X-Forwarded-For counts, as
	// CIDR prefixes; empty, the API counts the address of the connection.
	TrustedProxies []string `toml:"trusted_proxies"`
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

// textSetting is the setting of key, a string the variable gives as it is.
func textSetting(key string, field *string) setting {
	return setting{key, func(v string) error { *field = v; return nil }}
}

// listSetting is the setting of key, a list the variable gives separated by
// commas or spaces.
func listSetting(key string, field *[]string) setting {
	return setting{key, func(v string) error {
		*field = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })

		return nil
	}}
}

// settings lists every key of c but the model tables, which only the file
// sets. A key's environment variable is envName of it, and acme_hosts takes
// a list separated by commas or spaces there. A variable that gives a
// provider's key replaces the way the file gives it.
func (c *config) settings() []setting {
	settings := []setting{
		textSetting("data_dir", &c.DataDir),
		{"listen.mode", func(v string) error { c.Listen.Mode = httpin.Mode(v); return nil }},
		textSetting("listen.addr", &c.Listen.Addr),
		listSetting("listen.acme_hosts", &c.Listen.ACMEHosts),
		textSetting("listen.acme_cache_dir", &c.Listen.ACMECacheDir),
		textSetting("listen.acme_http_addr", &c.Listen.ACMEHTTPAddr),
		textSetting("listen.public_origin", &c.Listen.PublicOrigin),
		listSetting("listen.trusted_proxies", &c.Listen.TrustedProxies),
		textSetting("default_model", &c.DefaultModel),
		textSetting("auto_review_model", &c.AutoReviewModel),
		{"monthly_token_budget", func(v string) error {
			budget, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("monthly_token_budget (%s) must be a whole number of tokens", envName("monthly_token_budget"))
			}
			c.MonthlyTokenBudget = port.TokenBudget(budget)

			return nil
		}},
		textSetting("media.image", &c.Media.Image),
		textSetting("media.video", &c.Media.Video),
		textSetting("computers.image", &c.Computers.Image),
		textSetting("computers.platform", &c.Computers.Platform),
		listSetting("computers.lan_allowlist", &c.Computers.LANAllowlist),
		{"vault.identity_file", func(v string) error { c.Vault.IdentityFile, c.Vault.IdentityEnv = v, ""; return nil }},
		{"vault.identity_env", func(v string) error { c.Vault.IdentityFile, c.Vault.IdentityEnv = "", v; return nil }},
		textSetting("telemetry.endpoint", &c.Telemetry.Endpoint),
		textSetting("telemetry.headers_env", &c.Telemetry.HeadersEnv),
	}
	settings = append(settings, c.Speech.settings()...)
	settings = append(settings, c.X.settings()...)
	settings = append(settings, c.mailSettings()...)

	for _, n := range c.Providers.named() {
		settings = append(settings,
			setting{"providers." + n.name + ".api_key", func(v string) error { n.p.APIKey, n.p.APIKeyEnv = v, ""; return nil }},
			setting{"providers." + n.name + ".api_key_env", func(v string) error { n.p.APIKey, n.p.APIKeyEnv = "", v; return nil }},
			textSetting("providers."+n.name+".base_url", &n.p.BaseURL),
		)
	}

	return settings
}

// mailSettings lists the keys of the mail relay.
func (c *config) mailSettings() []setting {
	return []setting{
		textSetting("mail.host", &c.Mail.Host),
		{"mail.port", func(v string) error {
			port, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("mail.port (%s) must be a port number", envName("mail.port"))
			}
			c.Mail.Port = port

			return nil
		}},
		{"mail.tls", func(v string) error { c.Mail.TLS = noticemail.TLSMode(v); return nil }},
		textSetting("mail.username", &c.Mail.Username),
		textSetting("mail.password_env", &c.Mail.PasswordEnv),
		textSetting("mail.from", &c.Mail.From),
	}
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

	if err := c.resolveKeys(lookupEnv); err != nil {
		return config{}, err
	}

	if err := c.MonthlyTokenBudget.Validate(); err != nil {
		return config{}, fmt.Errorf("%w (%s)", err, envName("monthly_token_budget"))
	}

	if err := c.Computers.resolve(); err != nil {
		return config{}, err
	}

	if err := errors.Join(c.Vault.resolve(lookupEnv, c.Computers.Image != ""), c.Mail.resolve(lookupEnv)); err != nil {
		return config{}, err
	}

	if err := errors.Join(c.Telemetry.resolve(lookupEnv), c.checkListed("default_model", c.DefaultModel, false), c.checkListed("auto_review_model", c.AutoReviewModel, true)); err != nil {
		return config{}, err
	}

	err := errors.Join(c.Media.check(), c.resolveX(lookupEnv))

	return c, err
}

// resolve defaults the platform to kvm when computers are on, refuses a
// platform or a LAN list without an image, which would silently run no
// computers, and checks the LAN list before the server starts.
func (c *computers) resolve() error {
	switch {
	case c.Image != "" && c.Platform == "":
		c.Platform = "kvm"
	case c.Image == "" && c.Platform != "":
		return fmt.Errorf("computers.platform (%s) is set but computers.image (%s) is not; set the image to run computers",
			envName("computers.platform"), envName("computers.image"))
	case c.Image == "" && len(c.LANAllowlist) > 0:
		return fmt.Errorf("computers.lan_allowlist (%s) is set but computers.image (%s) is not; set the image to run computers",
			envName("computers.lan_allowlist"), envName("computers.image"))
	}

	lan, err := port.ParseLANAllowlist(c.LANAllowlist)
	if invalid, ok := errors.AsType[*port.InvalidError](err); ok {
		return fmt.Errorf("computers.lan_allowlist (%s): %s", envName("computers.lan_allowlist"), invalid.Reason)
	}

	c.lan = lan

	return nil
}

// resolve reads the identity from identity_file or from the variable
// identity_env names. Its errors name where it looked but never quote what
// it read, which is a secret. Computers need one.
func (v *vault) resolve(lookupEnv func(string) (string, bool), computers bool) error {
	source, text, err := v.read(lookupEnv)

	switch {
	case err != nil:
		return err
	case source == "" && computers:
		return fmt.Errorf("computers need the vault identity, which seals their checkpoints: set vault.identity_file (%s) "+
			"to a file that age-keygen wrote, or vault.identity_env (%s) to the variable that holds one",
			envName("vault.identity_file"), envName("vault.identity_env"))
	case source == "":
		return nil
	}

	if v.identity, err = parseVaultIdentity(text); err != nil {
		return fmt.Errorf("%s %w", source, err)
	}

	return nil
}

// resolve builds the relay's mailer, reading the password from the
// variable password_env names. Its errors never quote the password.
func (m *mailRelay) resolve(lookupEnv func(string) (string, bool)) error {
	if m.Host == "" {
		if *m != (mailRelay{}) {
			return fmt.Errorf("mail sets a relay without its host: set mail.host (%s)", envName("mail.host"))
		}

		return nil
	}

	var password string

	if m.PasswordEnv != "" {
		value, ok := lookupEnv(m.PasswordEnv)
		if !ok || value == "" {
			return fmt.Errorf("mail.password_env names %s, which is not set; set it to the relay's password", m.PasswordEnv)
		}

		password = value
	}

	if m.TLS == "" {
		m.TLS = noticemail.ImplicitTLS
	}

	mailer, err := noticemail.New(noticemail.Config{Host: m.Host, Port: m.Port, TLS: m.TLS, Username: m.Username, Password: password, From: m.From})
	if err != nil {
		return err
	}

	m.mailer = mailer

	return nil
}

// read returns the text of the identity and where it came from, in words
// for an error, or no source when the config gives none.
func (v *vault) read(lookupEnv func(string) (string, bool)) (source string, text []byte, err error) {
	switch {
	case v.IdentityFile != "" && v.IdentityEnv != "":
		return "", nil, errors.New("vault sets both identity_file and identity_env; keep one")
	case v.IdentityFile != "":
		source = fmt.Sprintf("vault.identity_file (%s) names %s, which", envName("vault.identity_file"), v.IdentityFile)

		text, err = os.ReadFile(filepath.Clean(v.IdentityFile))
		if err != nil {
			return "", nil, fmt.Errorf("%s cannot be read: %w", source, err)
		}

		return source, text, nil
	case v.IdentityEnv != "":
		source = fmt.Sprintf("vault.identity_env names %s, which", v.IdentityEnv)

		value, ok := lookupEnv(v.IdentityEnv)
		if !ok || value == "" {
			return "", nil, fmt.Errorf("%s is not set; set it to the vault identity", source)
		}

		return source, []byte(value), nil
	default:
		return "", nil, nil
	}
}

// parseVaultIdentity reads text as age-keygen writes an identity: one
// AGE-SECRET-KEY-PQ-1 key, with comment lines. Its errors never quote text.
func parseVaultIdentity(text []byte) (*age.HybridIdentity, error) {
	errNotOne := errors.New("must hold one AGE-SECRET-KEY-PQ-1 key, as age-keygen writes it")

	ids, err := age.ParseIdentities(bytes.NewReader(text))
	if err != nil || len(ids) != 1 {
		return nil, errNotOne
	}

	identity, ok := ids[0].(*age.HybridIdentity)
	if !ok {
		return nil, errNotOne
	}

	return identity, nil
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

		TrustedProxies: l.TrustedProxies,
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

// checkListed checks that the model setting key, when set, names a model
// listed under its provider, and one whose provider has an API key when
// keyed, as auto_review_model must: a model the server cannot reach would
// fail every Auto Review closed.
func (c config) checkListed(key, model string, keyed bool) error {
	if model == "" {
		return nil
	}

	ref, err := parseModel(model)
	p := c.Providers.of(ref.Provider)

	switch {
	case err != nil:
	case !slices.ContainsFunc(p.Models, func(m modelConfig) bool { return m.ID == ref.ID }):
		err = fmt.Errorf("%s is not listed under [[providers.%s.models]]", model, ref.Provider)
	case keyed && p.APIKey == "":
		err = fmt.Errorf("providers.%s has no API key, so %s cannot be asked", ref.Provider, model)
	}

	if err != nil {
		return fmt.Errorf("%s (%s): %w", key, envName(key), err)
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

// resolveKeys reads the providers' keys and the speech endpoint's, and
// checks that each provider's key pays for something.
func (c *config) resolveKeys(lookupEnv func(string) (string, bool)) error {
	if err := c.Providers.readKeys(lookupEnv); err != nil {
		return err
	}

	if err := c.Speech.resolve(lookupEnv, &c.Providers); err != nil {
		return err
	}

	return c.Providers.checkModels(c.paidOtherwise())
}

// paidOtherwise returns the providers whose key pays for something besides
// bot models: the realtime model and the media models.
func (c config) paidOtherwise() []port.Provider {
	var paid []port.Provider

	for _, model := range []string{c.Speech.RealtimeModel, c.Media.Image, c.Media.Video} {
		if ref, err := parseModel(model); err == nil {
			paid = append(paid, ref.Provider)
		}
	}

	return paid
}

// checkModels refuses a provider with a key that pays for nothing: no
// models, and no other use in paid. Which computer use each provider
// offers is its model adapter's to check.
func (ps *providers) checkModels(paid []port.Provider) error {
	for _, n := range ps.named() {
		if n.p.APIKey != "" && len(n.p.Models) == 0 && !slices.Contains(paid, port.Provider(n.name)) {
			return fmt.Errorf("providers.%s has an API key but no models: list them under [[providers.%s.models]]", n.name, n.name)
		}
	}

	return nil
}

// resolve checks the endpoint and reads the headers. Its errors never
// quote the headers' value.
func (t *telemetry) resolve(lookupEnv func(string) (string, bool)) error {
	switch {
	case t.Endpoint == "" && t.HeadersEnv != "":
		return fmt.Errorf("telemetry.headers_env (%s) is set but telemetry.endpoint (%s) is not; set the collector's endpoint",
			envName("telemetry.headers_env"), envName("telemetry.endpoint"))
	case t.Endpoint == "":
		return nil
	case !collectorURL(t.Endpoint):
		return fmt.Errorf("telemetry.endpoint (%s) must be the collector's https logs URL, such as https://collector.example.com:4318/v1/logs, "+
			"or an http URL of a loopback host", envName("telemetry.endpoint"))
	case t.HeadersEnv == "":
		return nil
	}

	value, ok := lookupEnv(t.HeadersEnv)
	if !ok || value == "" {
		return fmt.Errorf("telemetry.headers_env names %s, which is not set; set it to the collector's headers as key=value pairs", t.HeadersEnv)
	}

	var err error
	if t.headers, err = parseHeaders(value); err != nil {
		return fmt.Errorf("telemetry.headers_env names %s, whose value %w", t.HeadersEnv, err)
	}

	return nil
}

// collectorURL reports whether endpoint is an https URL, or plain http to a
// loopback host, since the headers can carry a credential.
func collectorURL(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}

	return u.Scheme == "https" || u.Scheme == "http" && loopbackHost(u.Hostname())
}

// parseHeaders reads key=value pairs separated by commas, each key and
// value percent-encoded, as OTEL_EXPORTER_OTLP_HEADERS has them. Its errors
// never quote the value.
func parseHeaders(value string) (map[string]string, error) {
	headers := map[string]string{}
	errMalformed := errors.New("must be key=value pairs separated by commas, each part percent-encoded")

	for pair := range strings.SplitSeq(value, ",") {
		rawKey, rawValue, ok := strings.Cut(pair, "=")
		key, keyErr := url.PathUnescape(strings.TrimSpace(rawKey))
		val, valErr := url.PathUnescape(strings.TrimSpace(rawValue))

		if !ok || key == "" || keyErr != nil || valErr != nil || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(val) {
			return nil, errMalformed
		}

		headers[key] = val
	}

	return headers, nil
}

// loopbackHost reports whether host is localhost or a loopback address.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}

	a, err := netip.ParseAddr(host)

	return err == nil && a.IsLoopback()
}
