package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/pelletier/go-toml/v2"

	httpin "gosuda.org/dalbang/internal/in/http"
)

const defaultConfigPath = "dalbang.toml"

// config is the TOML config file after the environment overrides. Every key
// has a default except the model key, so one model key is all a first run
// needs.
type config struct {
	DataDir   string    `toml:"data_dir"`
	Listen    listen    `toml:"listen"`
	Providers providers `toml:"providers"`
	Computers computers `toml:"computers"`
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

// provider holds the API key of one model provider, given inline or by the
// name of the environment variable that holds it, so the file need not hold
// the secret.
type provider struct {
	APIKey    string `toml:"api_key"`
	APIKeyEnv string `toml:"api_key_env"`
}

// setting is a key that an environment variable may set.
type setting struct {
	key string
	set func(value string)
}

// settings lists every key of c. A key's environment variable is envName of
// it, and acme_hosts takes a list separated by commas or spaces there. A
// variable that gives a provider's key replaces the way the file gives it.
func (c *config) settings() []setting {
	text := func(key string, field *string) setting {
		return setting{key, func(v string) { *field = v }}
	}

	settings := []setting{
		text("data_dir", &c.DataDir),
		{"listen.mode", func(v string) { c.Listen.Mode = httpin.Mode(v) }},
		text("listen.addr", &c.Listen.Addr),
		{"listen.acme_hosts", func(v string) {
			c.Listen.ACMEHosts = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
		}},
		text("listen.acme_cache_dir", &c.Listen.ACMECacheDir),
		text("listen.acme_http_addr", &c.Listen.ACMEHTTPAddr),
		text("listen.public_origin", &c.Listen.PublicOrigin),
		text("computers.image", &c.Computers.Image),
		text("computers.platform", &c.Computers.Platform),
	}

	for _, n := range c.Providers.named() {
		settings = append(settings,
			setting{"providers." + n.name + ".api_key", func(v string) { n.p.APIKey, n.p.APIKeyEnv = v, "" }},
			setting{"providers." + n.name + ".api_key_env", func(v string) { n.p.APIKey, n.p.APIKeyEnv = "", v }},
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
// variable then overrides its key. A key the file does not know is refused,
// and so is a config without a model key.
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

	for _, s := range c.settings() {
		if v, ok := lookupEnv(envName(s.key)); ok && v != "" {
			s.set(v)
		}
	}

	return c.resolve(name, lookupEnv)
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

// resolve fills in the defaults, reads each api_key_env, and checks that a
// model key is set.
func (c config) resolve(name string, lookupEnv func(string) (string, bool)) (config, error) {
	if c.DataDir == "" {
		c.DataDir = "data"
	}

	if err := c.Listen.resolve(c.DataDir); err != nil {
		return config{}, err
	}

	if err := c.Providers.readKeys(name, lookupEnv); err != nil {
		return config{}, err
	}

	if err := c.Computers.resolve(); err != nil {
		return config{}, err
	}

	return c, nil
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

// readKeys resolves every provider's key and fails, naming the ways to set
// one, when no provider has a key.
func (ps *providers) readKeys(configName string, lookupEnv func(string) (string, bool)) error {
	named := ps.named()

	keys := 0
	vars := make([]string, len(named))
	for i, n := range named {
		if err := n.p.readKey(n.name, lookupEnv); err != nil {
			return err
		}
		if n.p.APIKey != "" {
			keys++
		}
		vars[i] = envName("providers." + n.name + ".api_key")
	}

	if keys == 0 {
		last := len(vars) - 1

		return fmt.Errorf("no model key: set one of %s or %s, or in %s set api_key, or api_key_env naming the "+
			"variable that holds the key, under [providers.xai], [providers.openai] or [providers.anthropic]",
			strings.Join(vars[:last], ", "), vars[last], configName)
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
