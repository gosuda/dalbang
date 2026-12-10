package speech_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/speechserver"
	"gosuda.org/dalbang/internal/out/speech"
	"gosuda.org/dalbang/internal/port"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

// randomAudio returns n random samples: audio no fixture could match by
// accident.
func randomAudio(n int) port.Audio {
	audio := make(port.Audio, 2*n)
	_, _ = rand.Read(audio)

	return audio
}

func config(dialect speech.Dialect, base, key string) speech.Config {
	cfg := speech.Config{Dialect: dialect, BaseURL: base + "/v1", APIKey: key, Voice: "eve-" + rand.Text()[:6]}
	if dialect == speech.DialectOpenAI {
		cfg.TranscriptionModel, cfg.SpeechModel = "gpt-4o-transcribe", "gpt-4o-mini-tts"
	} else {
		cfg.TranscriptionModel = "grok-voice-transcribe-2.0"
	}

	return cfg
}

// serve runs fake behind /v1, as a base URL with /v1 reaches it.
func serve(t *testing.T, fake *speechserver.Server) string {
	t.Helper()

	srv := httptest.NewServer(http.StripPrefix("/v1", fake))
	t.Cleanup(srv.Close)

	return srv.URL
}

func speak(t *testing.T, s *speech.Speech, ctx context.Context, text string) ([]port.Audio, error) {
	t.Helper()

	var chunks []port.Audio
	for chunk, err := range s.Speak(ctx, text) {
		if err != nil {
			return chunks, err
		}
		chunks = append(chunks, chunk)
	}

	return chunks, nil
}

// TestSpeech_dialects runs a transcription and a speech request in each
// dialect against a fake of its endpoint: the request carries exactly the
// audio or text the port was given, in the shape the reference asks for,
// and the answer comes back as the fixture holds it.
func TestSpeech_dialects(t *testing.T) {
	for _, tc := range []struct {
		dialect                    speech.Dialect
		fake                       speechserver.Dialect
		transcription, transcribed string
		wantSTT, wantTTS           []string
	}{
		{
			dialect: speech.DialectOpenAI, fake: speechserver.OpenAI,
			transcription: "openai-transcription.json", transcribed: "Bonjour, pouvez-vous m'entendre ?",
			wantSTT: []string{"model", "response_format", "file"},
			wantTTS: []string{"input", "model", "response_format", "voice"},
		},
		{
			dialect: speech.DialectXAI, fake: speechserver.XAI,
			transcription: "xai-stt.json", transcribed: "The balance is $167,983.15. That is $23.4 kilograms.",
			wantSTT: []string{"model", "audio_format", "sample_rate", "file"},
			wantTTS: []string{"language", "output_format", "text", "voice_id"},
		},
	} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			key, pcm := rand.Text(), fixture(t, "speech.pcm")
			fake := speechserver.New(speechserver.Config{
				Dialect: tc.fake, Key: key, Transcription: fixture(t, tc.transcription), Speech: pcm, Chunks: []int{1, 4799},
			})
			cfg := config(tc.dialect, serve(t, fake), key)

			s, err := speech.New(http.DefaultTransport, cfg)
			if err != nil {
				t.Fatal(err)
			}

			audio := randomAudio(port.AudioSampleRate)
			text, err := s.Transcribe(t.Context(), audio)
			if err != nil || text != tc.transcribed {
				t.Fatalf("Transcribe = %q, %v; want %q", text, err, tc.transcribed)
			}

			said := "Say this, " + rand.Text()
			chunks, err := speak(t, s, t.Context(), said)
			if err != nil {
				t.Fatalf("Speak: %v", err)
			}
			if got := bytes.Join(asBytes(chunks), nil); !bytes.Equal(got, pcm) {
				t.Errorf("Speak yielded %d bytes, want the %d of the fixture unchanged", len(got), len(pcm))
			}

			wantRequests(t, fake.Requests(), cfg, [2]speechserver.Request{{Audio: audio, Fields: tc.wantSTT}, {Text: said, Fields: tc.wantTTS}})
		})
	}
}

// wantRequests checks that the endpoint got one transcription request with
// exactly the audio of stt and one speech request with exactly the text of
// tts, each with cfg's model and voice and the fields of its dialect.
func wantRequests(t *testing.T, reqs []speechserver.Request, cfg speech.Config, want [2]speechserver.Request) {
	t.Helper()

	if len(reqs) != 2 {
		t.Fatalf("the endpoint served %d requests, want 2", len(reqs))
	}

	if got, stt := reqs[0], want[0]; !bytes.Equal(got.Audio, stt.Audio) || got.Model != cfg.TranscriptionModel || !equal(got.Fields, stt.Fields) {
		t.Errorf("transcription request: %d bytes of audio, model %q, fields %v; want the %d bytes given, %q, %v",
			len(got.Audio), got.Model, got.Fields, len(stt.Audio), cfg.TranscriptionModel, stt.Fields)
	}

	wantSpeech(t, reqs[1], cfg, want[1])
}

func wantSpeech(t *testing.T, got speechserver.Request, cfg speech.Config, tts speechserver.Request) {
	t.Helper()

	if got.Text != tts.Text || got.Voice != cfg.Voice || got.Model != cfg.SpeechModel || !equal(got.Fields, tts.Fields) {
		t.Errorf("speech request %+v, want text %q, voice %q, model %q and fields %v", got, tts.Text, cfg.Voice, cfg.SpeechModel, tts.Fields)
	}

	if cfg.Dialect == speech.DialectXAI && got.Language != "auto" {
		t.Errorf("xAI speech language %q, want auto: the route requires one", got.Language)
	}
}

func asBytes(chunks []port.Audio) [][]byte {
	out := make([][]byte, len(chunks))
	for i, c := range chunks {
		out[i] = c
	}

	return out
}

func equal(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

// chunkedBody answers with body cut into reads of the given sizes.
type chunkedBody struct {
	data  []byte
	sizes []int
}

func (c *chunkedBody) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}

	n := len(c.data)
	if len(c.sizes) > 0 {
		n, c.sizes = min(c.sizes[0], n), c.sizes[1:]
	}

	n = copy(p, c.data[:n])
	c.data = c.data[n:]

	return n, nil
}

func (*chunkedBody) Close() error { return nil }

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answering(contentType string, body io.ReadCloser) transport {
	return func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("Content-Type", contentType)

		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: body, Request: r}, nil
	}
}

func randInt(t *testing.T, n int) int {
	t.Helper()

	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		t.Fatal(err)
	}

	return int(v.Int64())
}

// TestSpeak_carriesOddBytes cuts a speech answer into random reads, many of
// odd length: every chunk yielded is whole samples, and together they are
// the answer byte for byte. An answer that ends inside a sample yields its
// whole samples, then a protocol error.
func TestSpeak_carriesOddBytes(t *testing.T) {
	for range 500 {
		data := []byte(randomAudio(1 + randInt(t, 25)))
		odd := randInt(t, 2) == 1
		if odd {
			data = append(data, '!')
		}

		sizes := randomReads(t, len(data))

		s, err := speech.New(answering("audio/pcm", &chunkedBody{data: data, sizes: sizes}), config(speech.DialectXAI, "http://speech.test", ""))
		if err != nil {
			t.Fatal(err)
		}

		chunks, err := speak(t, s, t.Context(), "hello")
		wantWhole(t, chunks)

		got, want := bytes.Join(asBytes(chunks), nil), data[:len(data)&^1]
		if !bytes.Equal(got, want) || odd != errors.Is(err, speech.ErrProtocol) || !odd && err != nil {
			t.Fatalf("reads %v of %d bytes: yielded %d bytes, %v; want %d bytes and a protocol error %t", sizes, len(data), len(got), err, len(want), odd)
		}
	}
}

// randomReads cuts n bytes into reads of 1 to 7 bytes.
func randomReads(t *testing.T, n int) []int {
	t.Helper()

	var sizes []int
	for total := 0; total < n; {
		size := 1 + randInt(t, 7)
		sizes, total = append(sizes, size), total+size
	}

	return sizes
}

// wantWhole fails unless every chunk holds whole samples.
func wantWhole(t *testing.T, chunks []port.Audio) {
	t.Helper()

	for _, c := range chunks {
		if len(c) == 0 || len(c)%2 != 0 {
			t.Fatalf("a chunk of %d bytes, want whole samples", len(c))
		}
	}
}

// TestSpeech_errors maps each failure of the endpoint: overload, rate limits
// and a refused connection are unavailable, other statuses are internal, an
// ended ctx gives its cause, and no error quotes the key or the answer's
// message.
func TestSpeech_errors(t *testing.T) {
	key := rand.Text()

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	cases := []struct {
		name        string
		base        string
		unavailable bool
	}{
		{"429", serve(t, speechserver.New(speechserver.Config{Dialect: speechserver.OpenAI, Status: http.StatusTooManyRequests})), true},
		{"500", serve(t, speechserver.New(speechserver.Config{Dialect: speechserver.OpenAI, Status: http.StatusInternalServerError})), true},
		{"503", serve(t, speechserver.New(speechserver.Config{Dialect: speechserver.OpenAI, Status: http.StatusServiceUnavailable})), true},
		{"refused", closed.URL, true},
		{"401", serve(t, speechserver.New(speechserver.Config{Dialect: speechserver.OpenAI, Key: rand.Text()})), false},
		{"400", serve(t, speechserver.New(speechserver.Config{Dialect: speechserver.OpenAI, Status: http.StatusBadRequest})), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := speech.New(http.DefaultTransport, config(speech.DialectOpenAI, tc.base, key))
			if err != nil {
				t.Fatal(err)
			}

			_, sttErr := s.Transcribe(t.Context(), randomAudio(10))
			_, ttsErr := speak(t, s, t.Context(), "hello")
			wantMapped(t, sttErr, tc.unavailable, key)
			wantMapped(t, ttsErr, tc.unavailable, key)
		})
	}

	t.Run("ctx", func(t *testing.T) {
		cause := errors.New("the person hung up")
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(cause)

		s, err := speech.New(http.DefaultTransport, config(speech.DialectXAI, cases[0].base, key))
		if err != nil {
			t.Fatal(err)
		}

		_, sttErr := s.Transcribe(ctx, randomAudio(10))
		_, ttsErr := speak(t, s, ctx, "hello")
		if !errors.Is(sttErr, cause) || !errors.Is(ttsErr, cause) {
			t.Errorf("errors %v and %v, want the cause of ctx", sttErr, ttsErr)
		}
	})
}

// wantMapped fails unless err is unavailable when it should be, internal
// otherwise, and quotes neither the key nor the answer's message.
func wantMapped(t *testing.T, err error, unavailable bool, key string) {
	t.Helper()

	if err == nil {
		t.Fatal("no error, want one")
	}

	if code, _ := port.Classify(err); errors.Is(err, port.ErrUnavailable) != unavailable || !unavailable && code != port.CodeInternal {
		t.Errorf("error %v (code %s), want unavailable %t, else internal", err, code, unavailable)
	}

	if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "Bad Request") {
		t.Errorf("error %q quotes the key or the answer's message", err)
	}
}

// TestSpeak_breakCancels: leaving the loop after the first chunk cancels
// the request, so the endpoint stops speaking.
func TestSpeak_breakCancels(t *testing.T) {
	cancelled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(make([]byte, 480))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	defer srv.Close()

	s, err := speech.New(http.DefaultTransport, config(speech.DialectXAI, srv.URL, ""))
	if err != nil {
		t.Fatal(err)
	}

	for chunk, err := range s.Speak(t.Context(), "hello") {
		if err != nil || len(chunk) == 0 {
			t.Fatalf("first chunk %d bytes, %v", len(chunk), err)
		}

		break
	}

	<-cancelled
}

// TestSpeech_refusals: audio that holds half a sample never leaves, an
// answer that is not raw PCM or holds no transcript is a protocol error.
func TestSpeech_refusals(t *testing.T) {
	fake := speechserver.New(speechserver.Config{Dialect: speechserver.XAI, Transcription: []byte(`{"language":"en"}`)})
	s, err := speech.New(http.DefaultTransport, config(speech.DialectXAI, serve(t, fake), ""))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Transcribe(t.Context(), port.Audio{1, 2, 3}); !errors.As(err, new(*port.InvalidError)) || len(fake.Requests()) != 0 {
		t.Errorf("half a sample: %v after %d requests, want an invalid audio error and none", err, len(fake.Requests()))
	}

	if _, err := s.Transcribe(t.Context(), randomAudio(10)); !errors.Is(err, speech.ErrProtocol) {
		t.Errorf("an answer without text: %v, want a protocol error", err)
	}

	mp3, err := speech.New(answering("audio/mpeg", io.NopCloser(strings.NewReader("ID3"))), config(speech.DialectXAI, "http://speech.test", ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := speak(t, mp3, t.Context(), "hello"); !errors.Is(err, speech.ErrProtocol) {
		t.Errorf("an MP3 answer: %v, want a protocol error", err)
	}
}

// TestConfig_Validate refuses what would fail every call or be silently
// ignored, naming the field.
// pacedEndpoint is an endpoint that answers after wait, then sends 100 ms
// of audio after each delay in reads, then ends its answer if ends, and
// otherwise sends nothing more until the request is given up. With no
// reads and no ends, it never answers.
type pacedEndpoint struct {
	wait  time.Duration
	reads []time.Duration
	ends  bool
}

func (e pacedEndpoint) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := r.Context()

	if e.reads == nil && !e.ends {
		<-ctx.Done()

		return nil, context.Cause(ctx)
	}

	select {
	case <-time.After(e.wait):
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}

	body := &pacedBody{ctx: ctx, reads: e.reads, ends: e.ends}

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: r}, nil
}

type pacedBody struct {
	ctx   context.Context
	reads []time.Duration
	ends  bool
}

func (b *pacedBody) Read(p []byte) (int, error) {
	if len(b.reads) == 0 {
		if b.ends {
			return 0, io.EOF
		}

		<-b.ctx.Done()

		return 0, context.Cause(b.ctx)
	}

	select {
	case <-time.After(b.reads[0]):
	case <-b.ctx.Done():
		return 0, context.Cause(b.ctx)
	}

	b.reads = b.reads[1:]

	return min(len(p), port.AudioSampleRate/5), nil
}

func (*pacedBody) Close() error { return nil }

// An endpoint that sends nothing for 15 seconds while it speaks, before
// its answer or within it, or for 2 minutes while it transcribes, is not
// answering: the call fails as unavailable then, rather than hold its
// caller for as long as the connection lasts. One that speaks slowly but
// keeps sending is waited for.
func TestSpeech_endpointThatStopsSending(t *testing.T) {
	steady := []time.Duration{14 * time.Second, 14 * time.Second, 14 * time.Second}
	cases := map[string]struct {
		endpoint   pacedEndpoint
		transcribe bool
		after      time.Duration
		fails      bool
	}{
		"speech never answers":         {after: 15 * time.Second, fails: true},
		"speech stops within its body": {endpoint: pacedEndpoint{reads: []time.Duration{time.Second}}, after: 16 * time.Second, fails: true},
		"speech slow but steady":       {endpoint: pacedEndpoint{wait: 14 * time.Second, reads: steady, ends: true}, after: 56 * time.Second},
		"transcription never answers":  {transcribe: true, after: 2 * time.Minute, fails: true},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, err := speech.New(c.endpoint, config(speech.DialectOpenAI, "https://speech.example", ""))
				if err != nil {
					t.Fatal(err)
				}

				start := time.Now()

				if c.transcribe {
					_, err = s.Transcribe(t.Context(), randomAudio(10))
				} else {
					_, err = speak(t, s, t.Context(), "Hello.")
				}

				if took := time.Since(start); errors.Is(err, port.ErrUnavailable) != c.fails || (err == nil) == c.fails || took != c.after {
					t.Errorf("the call ended with %v after %s, want it to fail as unavailable: %t, after %s", err, took, c.fails, c.after)
				}
			})
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	good := config(speech.DialectOpenAI, "https://api.openai.com", "")

	cases := []struct {
		field string
		edit  func(*speech.Config)
	}{
		{"dialect", func(c *speech.Config) { c.Dialect = "azure" }},
		{"base_url", func(c *speech.Config) { c.BaseURL = "api.openai.com/v1" }},
		{"base_url", func(c *speech.Config) { c.BaseURL = "https://user:pass@api.openai.com/v1" }},
		{"transcription_model", func(c *speech.Config) { c.TranscriptionModel = "" }},
		{"speech_model", func(c *speech.Config) { c.SpeechModel = "" }},
		{"voice", func(c *speech.Config) { c.Voice = "" }},
		{"speech_model", func(c *speech.Config) { c.Dialect = speech.DialectXAI }},
	}

	if err := good.Validate(); err != nil {
		t.Fatalf("a full openai config: %v", err)
	}

	if err := (speech.Config{Dialect: speech.DialectXAI, BaseURL: "http://127.0.0.1:8000/v1"}).Validate(); err != nil {
		t.Errorf("an xAI config with its defaults: %v", err)
	}

	for _, tc := range cases {
		cfg := good
		tc.edit(&cfg)

		field, ok := errors.AsType[*speech.FieldError](cfg.Validate())
		if !ok || field.Field != tc.field {
			t.Errorf("config %+v: %v, want a FieldError for %s", cfg, cfg.Validate(), tc.field)
		}
	}
}
