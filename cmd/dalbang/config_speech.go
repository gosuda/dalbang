package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gosuda.org/dalbang/internal/out/realtime"
	"gosuda.org/dalbang/internal/out/speech"
	"gosuda.org/dalbang/internal/port"
)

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

// voice builds the speech endpoint and the realtime model, each only when
// the config sets it: a nil answer offers none.
func (c config) voice() (port.Speech, port.Realtime, error) {
	var (
		sp port.Speech
		rt port.Realtime
	)

	if c.Speech.BaseURL != "" {
		s, err := speech.New(http.DefaultTransport, c.Speech.speechConfig())
		if err != nil {
			return nil, nil, err
		}

		sp = s
	}

	// resolve has checked the realtime model; empty offers none.
	if ref, err := parseModel(c.Speech.RealtimeModel); err == nil {
		r, err := realtime.New(c.Speech.realtimeConfig(ref, c.Providers.of(ref.Provider)))
		if err != nil {
			return nil, nil, err
		}

		rt = r
	}

	return sp, rt, nil
}

// settings lists the speech keys that an environment variable may set.
func (s *speechSettings) settings() []setting {
	return []setting{
		textSetting("speech.base_url", &s.BaseURL),
		{"speech.api_key", func(v string) error { s.APIKey, s.APIKeyEnv = v, ""; return nil }},
		{"speech.api_key_env", func(v string) error { s.APIKey, s.APIKeyEnv = "", v; return nil }},
		{"speech.dialect", func(v string) error { s.Dialect = speech.Dialect(v); return nil }},
		textSetting("speech.transcription_model", &s.TranscriptionModel),
		textSetting("speech.speech_model", &s.SpeechModel),
		textSetting("speech.voice", &s.Voice),
		textSetting("speech.realtime_model", &s.RealtimeModel),
		textSetting("speech.realtime_voice", &s.RealtimeVoice),
		textSetting("speech.realtime_transcription_model", &s.RealtimeTranscriptionModel),
	}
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
