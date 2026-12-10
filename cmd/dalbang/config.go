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
	"gosuda.org/dalbang/internal/out/realtime"
	"gosuda.org/dalbang/internal/out/speech"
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

// speechSettings is the speech endpoint every voice use case needs, and
// the realtime model a realtime conversation needs besides: an OpenAI or
// xAI model, paid for and reached with its provider's api_key and
// base_url. Without base_url the server takes no voice.
type speechSettings struct {
	BaseURL            string         `toml:"base_url"`
	APIKey             string         `toml:"api_key"`
	APIKeyEnv          string         `toml:"api_key_env"`
	Dialect            speech.Dialect `toml:"dialect"`
	TranscriptionModel string         `toml:"transcription_model"`
	SpeechModel        string         `toml:"speech_model"`
	Voice              string         `toml:"voice"`
	RealtimeModel      string         `toml:"realtime_model"`
	RealtimeVoice      string         `toml:"realtime_voice"`
	// RealtimeTranscriptionModel transcribes the person in a realtime
	// conversation: OpenAI's transcribes nothing without one, and xAI's
	// adds live updates with grok-transcribe.
	RealtimeTranscriptionModel string `toml:"realtime_transcription_model"`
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
		text("auto_review_model", &c.AutoReviewModel),
		{"monthly_token_budget", func(v string) error {
			budget, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("monthly_token_budget (%s) must be a whole number of tokens", envName("monthly_token_budget"))
			}
			c.MonthlyTokenBudget = port.TokenBudget(budget)

			return nil
		}},
		text("speech.base_url", &c.Speech.BaseURL),
		{"speech.api_key", func(v string) error { c.Speech.APIKey, c.Speech.APIKeyEnv = v, ""; return nil }},
		{"speech.api_key_env", func(v string) error { c.Speech.APIKey, c.Speech.APIKeyEnv = "", v; return nil }},
		{"speech.dialect", func(v string) error { c.Speech.Dialect = speech.Dialect(v); return nil }},
		text("speech.transcription_model", &c.Speech.TranscriptionModel),
		text("speech.speech_model", &c.Speech.SpeechModel),
		text("speech.voice", &c.Speech.Voice),
		text("speech.realtime_model", &c.Speech.RealtimeModel),
		text("speech.realtime_voice", &c.Speech.RealtimeVoice),
		text("speech.realtime_transcription_model", &c.Speech.RealtimeTranscriptionModel),
		text("media.image", &c.Media.Image),
		text("media.video", &c.Media.Video),
		text("computers.image", &c.Computers.Image),
		text("computers.platform", &c.Computers.Platform),
		{"vault.identity_file", func(v string) error { c.Vault.IdentityFile, c.Vault.IdentityEnv = v, ""; return nil }},
		{"vault.identity_env", func(v string) error { c.Vault.IdentityFile, c.Vault.IdentityEnv = "", v; return nil }},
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

	if err := c.resolveKeys(lookupEnv); err != nil {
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

	if err := errors.Join(c.checkListed("default_model", c.DefaultModel, false), c.checkListed("auto_review_model", c.AutoReviewModel, true)); err != nil {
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

// resolve reads the speech key, defaults the dialect to openai, and checks
// the endpoint and the realtime model as their adapters will use them. A
// speech setting without base_url is refused, since it would be ignored.
func (s *speechSettings) resolve(lookupEnv func(string) (string, bool), ps *providers) error {
	if err := s.readKey(lookupEnv); err != nil {
		return err
	}

	if s.BaseURL == "" {
		if set := s.setKeys(); len(set) > 0 {
			return fmt.Errorf("%s set but speech.base_url (%s) is not; set the speech endpoint, which every voice use case needs",
				strings.Join(set, ", "), envName("speech.base_url"))
		}

		return nil
	}

	if s.Dialect == "" {
		s.Dialect = speech.DialectOpenAI
	}

	if err := s.speechConfig().Validate(); err != nil {
		return explainField(err, func(field string) string { return "speech." + field })
	}

	return s.resolveRealtime(ps)
}

// resolveRealtime checks the realtime model as its adapter will use it,
// with its provider's key and base URL.
func (s *speechSettings) resolveRealtime(ps *providers) error {
	if s.RealtimeModel == "" {
		if s.RealtimeVoice != "" || s.RealtimeTranscriptionModel != "" {
			return fmt.Errorf("speech.realtime_voice and speech.realtime_transcription_model need speech.realtime_model (%s)",
				envName("speech.realtime_model"))
		}

		return nil
	}

	ref, err := parseModel(s.RealtimeModel)
	if err != nil {
		return fmt.Errorf("speech.realtime_model (%s): %w", envName("speech.realtime_model"), err)
	}

	return explainField(s.realtimeConfig(ref, ps.of(ref.Provider)).Validate(), func(field string) string {
		switch field {
		case "api_key", "base_url":
			return "providers." + string(ref.Provider) + "." + field
		case "transcription_model":
			return "speech.realtime_transcription_model"
		default:
			return "speech.realtime_model"
		}
	})
}

// setKeys names the speech keys that are set, but the key.
func (s *speechSettings) setKeys() []string {
	var set []string

	for _, k := range []struct{ key, value string }{
		{"speech.dialect", string(s.Dialect)},
		{"speech.transcription_model", s.TranscriptionModel},
		{"speech.speech_model", s.SpeechModel},
		{"speech.voice", s.Voice},
		{"speech.realtime_model", s.RealtimeModel},
		{"speech.realtime_voice", s.RealtimeVoice},
		{"speech.realtime_transcription_model", s.RealtimeTranscriptionModel},
	} {
		if k.value != "" {
			set = append(set, fmt.Sprintf("%s (%s) is", k.key, envName(k.key)))
		}
	}

	return set
}

// readKey reads api_key_env; a local endpoint may take no key at all.
func (s *speechSettings) readKey(lookupEnv func(string) (string, bool)) error {
	switch {
	case s.APIKeyEnv == "":
		return nil
	case s.APIKey != "":
		return errors.New("speech sets both api_key and api_key_env; keep one")
	}

	key, ok := lookupEnv(s.APIKeyEnv)
	if !ok || key == "" {
		return fmt.Errorf("speech.api_key_env names %s, which is not set; set it to the speech endpoint's API key", s.APIKeyEnv)
	}
	s.APIKey = key

	return nil
}

func (s *speechSettings) speechConfig() speech.Config {
	return speech.Config{
		Dialect:            s.Dialect,
		BaseURL:            s.BaseURL,
		APIKey:             s.APIKey,
		TranscriptionModel: s.TranscriptionModel,
		SpeechModel:        s.SpeechModel,
		Voice:              s.Voice,
	}
}

// realtimeConfig is the realtime model ref of provider p.
func (s *speechSettings) realtimeConfig(ref port.ModelRef, p *provider) realtime.Config {
	return realtime.Config{
		Model:              ref,
		APIKey:             p.APIKey,
		BaseURL:            p.BaseURL,
		Voice:              s.RealtimeVoice,
		TranscriptionModel: s.RealtimeTranscriptionModel,
	}
}

// explainField names the setting and its environment variable behind an
// adapter's field error, key giving the setting of each field. The value is
// never quoted, since it may hold a secret.
func explainField(err error, key func(field string) string) error {
	named := func(field string, err error) error {
		k := key(field)

		return fmt.Errorf("%s (%s): %w", k, envName(k), err)
	}

	if f, ok := errors.AsType[*speech.FieldError](err); ok {
		return named(f.Field, f.Err)
	}

	if f, ok := errors.AsType[*realtime.FieldError](err); ok {
		return named(f.Field, f.Err)
	}

	return err
}
