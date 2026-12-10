// Package speech turns speech into text and text into speech with the
// deployment's speech endpoint. It implements port.Speech in two dialects:
// OpenAI's audio routes, which OpenAI and OpenAI-compatible local servers
// serve, and xAI's. Audio crosses the port as port.Audio, 16-bit PCM at 24
// kHz, and both dialects are asked for exactly that, so the adapter only
// wraps and unwraps it.
//
// The routes and fields come from these sources:
//
//   - OpenAI transcription, POST {base}/audio/transcriptions, multipart
//     model, response_format and file, answering {"text"}: the
//     AudioTranscriptionNewParams of github.com/openai/openai-go/v4 v4.3.0
//     (audiotranscription.go).
//   - OpenAI speech, POST {base}/audio/speech, JSON model, input, voice and
//     response_format "pcm": AudioSpeechNewParams of the same module
//     (audiospeech.go). Its "pcm" is "raw samples in 24kHz (16-bit signed,
//     low-endian), without the header":
//     https://developers.openai.com/api/docs/guides/text-to-speech
//   - xAI transcription, POST {base}/stt, multipart model, audio_format "pcm",
//     sample_rate "24000" and file, the file last, answering {"text"}:
//     https://docs.grok.com/developers/rest-api-reference/inference/voice.md
//     and https://docs.grok.com/developers/model-capabilities/audio/speech-to-text.md
//   - xAI speech, POST {base}/tts, JSON text, voice_id, language and
//     output_format {"codec": "pcm", "sample_rate": 24000}, answering raw
//     audio bytes: the same voice reference and
//     https://docs.grok.com/developers/model-capabilities/audio/text-to-speech.md
//
// No answer's body reaches an error: a failed call is reported by its route
// and status, since a provider's message can quote the request or part of
// the API key.
package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// Dialect is which routes and fields an endpoint serves.
type Dialect string

const (
	// DialectOpenAI is OpenAI's /audio/transcriptions and /audio/speech.
	DialectOpenAI Dialect = "openai"
	// DialectXAI is xAI's /stt and /tts.
	DialectXAI Dialect = "xai"
)

// ErrProtocol means the endpoint answered with something its reference does
// not allow: a body that is not the JSON asked for, audio that is not PCM,
// or audio that ends inside a sample.
var ErrProtocol = errors.New("speech: endpoint protocol violation")

var _ port.Speech = (*Speech)(nil)

const (
	// speechQuiet is the longest a speech call waits for its answer or the
	// next of its audio: an endpoint silent for longer is not answering,
	// and the reply being spoken would wait as long as the connection
	// lasts. A sentence's first audio takes a second or two.
	speechQuiet = 15 * time.Second
	// transcriptionQuiet is the same for a transcription, whose answer
	// comes only once the whole recording is transcribed: five minutes of
	// speech on a local server's CPU.
	transcriptionQuiet = 2 * time.Minute
	// maxTranscript bounds a transcription answer. Five minutes of speech is
	// a few kilobytes of text; xAI adds a timed entry per word.
	maxTranscript = 4 << 20
	// readChunk is how much speech one read takes at most: 100 ms.
	readChunk = port.AudioSampleRate / 10 * 2
)

// Config is one speech endpoint.
type Config struct {
	Dialect Dialect
	// BaseURL is the endpoint's API root, /v1 included, such as
	// https://api.openai.com/v1.
	BaseURL string
	// APIKey is sent as a bearer token; empty sends none, as a local server
	// may take none.
	APIKey string
	// TranscriptionModel names the model that transcribes. OpenAI's dialect
	// needs it; xAI's uses its default without it.
	TranscriptionModel string
	// SpeechModel names the model that speaks. OpenAI's dialect needs it;
	// xAI's speech route takes none.
	SpeechModel string
	// Voice names the voice. OpenAI's dialect needs it; xAI's uses its
	// default without it.
	Voice string
}

// FieldError rejects one field of a Config. Field is its name in snake
// case, as the server's config names it.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Err.Error() }

func (e *FieldError) Unwrap() error { return e.Err }

// Validate checks that c names a known dialect, an absolute HTTP or HTTPS
// base URL, and the models and voice its dialect needs; it refuses a
// speech model in xAI's dialect, which would be silently ignored.
func (c Config) Validate() error {
	if _, err := c.base(); err != nil {
		return err
	}

	switch c.Dialect {
	case DialectOpenAI:
		for _, f := range []struct{ name, value string }{
			{"transcription_model", c.TranscriptionModel},
			{"speech_model", c.SpeechModel},
			{"voice", c.Voice},
		} {
			if f.value == "" {
				return &FieldError{Field: f.name, Err: errors.New("the openai dialect needs it")}
			}
		}
	case DialectXAI:
		if c.SpeechModel != "" {
			return &FieldError{Field: "speech_model", Err: errors.New("xAI's /tts takes no model; leave it empty")}
		}
	default:
		return &FieldError{Field: "dialect", Err: fmt.Errorf("%q is not %q or %q", c.Dialect, DialectOpenAI, DialectXAI)}
	}

	return nil
}

func (c Config) base() (*url.URL, error) {
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, &FieldError{Field: "base_url", Err: errors.New("must be an http or https URL without credentials, query or fragment, such as https://api.openai.com/v1")}
	}

	return u, nil
}

// Speech is one speech endpoint. It implements port.Speech.
type Speech struct {
	transport http.RoundTripper
	cfg       Config
	base      *url.URL
}

// New returns the Speech of cfg, whose calls go through transport, which
// follows no redirects.
func New(transport http.RoundTripper, cfg Config) (*Speech, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("speech: %w", err)
	}

	base, err := cfg.base()
	if err != nil {
		return nil, fmt.Errorf("speech: %w", err)
	}

	return &Speech{transport: transport, cfg: cfg, base: base}, nil
}

// Transcribe sends audio to the transcription route: in OpenAI's dialect as
// a WAV file, whose header states the format; in xAI's as raw PCM with its
// format in fields.
func (s *Speech) Transcribe(ctx context.Context, audio port.Audio) (string, error) {
	if len(audio)%2 != 0 {
		return "", &port.InvalidError{Field: "audio", Reason: "must be 16-bit PCM, two bytes a sample"}
	}

	form, contentType, err := s.transcriptionForm(audio)
	if err != nil {
		return "", err
	}

	resp, err := s.post(ctx, request{route: s.route(), contentType: contentType, body: form, quiet: transcriptionQuiet})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTranscript+1))

	switch {
	case err != nil:
		return "", s.readError(ctx, resp, err)
	case len(body) > maxTranscript:
		return "", fmt.Errorf("%w: %s answered more than %d bytes", ErrProtocol, where(resp.Request), maxTranscript)
	}

	var answer struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Errorf("%w: %s answered: %w", ErrProtocol, where(resp.Request), err)
	}
	if answer.Text == nil {
		return "", fmt.Errorf("%w: %s answered without text", ErrProtocol, where(resp.Request))
	}

	return *answer.Text, nil
}

// Speak asks the speech route for text as PCM and yields it as it arrives.
func (s *Speech) Speak(ctx context.Context, text string) iter.Seq2[port.Audio, error] {
	return func(yield func(port.Audio, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		body, err := s.speechRequest(text)
		if err != nil {
			yield(nil, err)

			return
		}

		resp, err := s.post(ctx, request{route: s.speechRoute(), contentType: "application/json", body: body, quiet: speechQuiet})
		if err != nil {
			yield(nil, err)

			return
		}
		defer func() { _ = resp.Body.Close() }()

		if err := checkPCM(resp); err != nil {
			yield(nil, err)

			return
		}

		s.stream(ctx, resp, yield)
	}
}

// stream yields the body of resp in whole samples. A chunk boundary of the
// HTTP body may split a sample, so a trailing odd byte is held for the next
// read; a body that ends on one is refused.
func (s *Speech) stream(ctx context.Context, resp *http.Response, yield func(port.Audio, error) bool) {
	buf := make([]byte, readChunk+1)
	held := 0

	for {
		n, err := resp.Body.Read(buf[held:])
		total := held + n
		whole := total &^ 1

		if whole > 0 && !yield(port.Audio(bytes.Clone(buf[:whole])), nil) {
			return
		}

		held = total - whole
		if held == 1 {
			buf[0] = buf[whole]
		}

		if err != nil {
			if end := s.streamEnd(ctx, resp, err, held); end != nil {
				yield(nil, end)
			}

			return
		}
	}
}

// streamEnd says why a speech body that stopped with err failed, or nil
// when it ended cleanly on a whole sample.
func (s *Speech) streamEnd(ctx context.Context, resp *http.Response, err error, held int) error {
	switch {
	case !errors.Is(err, io.EOF):
		return s.readError(ctx, resp, err)
	case held != 0:
		return fmt.Errorf("%w: %s ended inside a sample", ErrProtocol, where(resp.Request))
	default:
		return nil
	}
}

// checkPCM refuses an answer that declares itself something other than
// raw audio, such as an MP3 or a JSON error, which would play as noise.
func checkPCM(resp *http.Response) error {
	declared := resp.Header.Get("Content-Type")
	if declared == "" {
		return nil
	}

	mediaType, _, err := mime.ParseMediaType(declared)
	if err != nil || (mediaType != "audio/pcm" && mediaType != "application/octet-stream") {
		return fmt.Errorf("%w: %s answered %q, not raw PCM", ErrProtocol, where(resp.Request), declared)
	}

	return nil
}

func (s *Speech) route() *url.URL {
	if s.cfg.Dialect == DialectXAI {
		return s.base.JoinPath("stt")
	}

	return s.base.JoinPath("audio", "transcriptions")
}

func (s *Speech) speechRoute() *url.URL {
	if s.cfg.Dialect == DialectXAI {
		return s.base.JoinPath("tts")
	}

	return s.base.JoinPath("audio", "speech")
}

// transcriptionForm builds the multipart body of a transcription request.
func (s *Speech) transcriptionForm(audio port.Audio) ([]byte, string, error) {
	if s.cfg.Dialect == DialectXAI {
		return multipartForm([][2]string{
			{"model", s.cfg.TranscriptionModel},
			{"audio_format", "pcm"},
			{"sample_rate", strconv.Itoa(port.AudioSampleRate)},
		}, audio, "audio/pcm", "speech.pcm")
	}

	file, err := wav(audio)
	if err != nil {
		return nil, "", err
	}

	return multipartForm([][2]string{{"model", s.cfg.TranscriptionModel}, {"response_format", "json"}}, file, "audio/wav", "speech.wav")
}

// multipartForm writes the fields that are set, in order, then the file
// last, as xAI requires and OpenAI allows.
func multipartForm(fields [][2]string, file []byte, fileType, name string) ([]byte, string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)

	for _, f := range fields {
		if f[1] == "" {
			continue
		}
		if err := form.WriteField(f[0], f[1]); err != nil {
			return nil, "", fmt.Errorf("speech: build the form: %w", err)
		}
	}

	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, name))
	header.Set("Content-Type", fileType)

	part, err := form.CreatePart(header)
	if err == nil {
		_, err = part.Write(file)
	}
	if err == nil {
		err = form.Close()
	}
	if err != nil {
		return nil, "", fmt.Errorf("speech: build the form: %w", err)
	}

	return body.Bytes(), form.FormDataContentType(), nil
}

// speechRequest builds the JSON body of a speech request.
func (s *Speech) speechRequest(text string) ([]byte, error) {
	var req any = struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		Voice          string `json:"voice"`
		ResponseFormat string `json:"response_format"`
	}{Model: s.cfg.SpeechModel, Input: text, Voice: s.cfg.Voice, ResponseFormat: "pcm"}

	if s.cfg.Dialect == DialectXAI {
		type outputFormat struct {
			Codec      string `json:"codec"`
			SampleRate int    `json:"sample_rate"`
		}

		// xAI requires a language; "auto" detects it from the text.
		req = struct {
			Text         string       `json:"text"`
			VoiceID      string       `json:"voice_id,omitempty"`
			Language     string       `json:"language"`
			OutputFormat outputFormat `json:"output_format"`
		}{Text: text, VoiceID: s.cfg.Voice, Language: "auto", OutputFormat: outputFormat{Codec: "pcm", SampleRate: port.AudioSampleRate}}
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("speech: encode the request: %w", err)
	}

	return body, nil
}

// request is one call to the endpoint: body, of contentType, to route,
// given up when the endpoint sends nothing for quiet.
type request struct {
	route       *url.URL
	contentType string
	body        []byte
	quiet       time.Duration
}

// post sends r. A failure that waiting may cure wraps port.ErrUnavailable,
// and a call that ends with ctx fails with its cause. An endpoint that
// sends nothing for r.quiet, before its answer or within its body, is
// given up as unavailable; the answer's body ends the call when it is
// closed.
func (s *Speech) post(ctx context.Context, r request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	quiet := r.quiet

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.route.String(), bytes.NewReader(r.body))
	if err != nil {
		cancel(nil)

		return nil, fmt.Errorf("speech: build the request: %w", err)
	}

	silent := time.AfterFunc(quiet, func() {
		cancel(fmt.Errorf("speech: %s sent nothing for %s: %w", where(req), quiet, port.ErrUnavailable))
	})

	resp, err := s.send(req, r.contentType)
	if err != nil {
		silent.Stop()
		cancel(nil)

		return nil, err
	}

	silent.Reset(quiet)
	gaveUp := func() error {
		if ctx.Err() == nil {
			return nil
		}

		return context.Cause(ctx)
	}
	resp.Body = &watchedBody{ReadCloser: resp.Body, silent: silent, quiet: quiet, cancel: cancel, gaveUp: gaveUp}

	return resp, nil
}

// watchedBody is an answer's body that holds off its call's quiet timer
// while bytes come, and ends the call when it is closed. A read the call
// gave up on fails with why, gaveUp's error.
type watchedBody struct {
	io.ReadCloser
	silent *time.Timer
	quiet  time.Duration
	cancel context.CancelCauseFunc
	gaveUp func() error
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.silent.Reset(b.quiet)
	}

	if err != nil {
		if why := b.gaveUp(); why != nil {
			err = why
		}
	}

	return n, err
}

func (b *watchedBody) Close() error {
	b.silent.Stop()
	b.cancel(nil)

	return b.ReadCloser.Close()
}

// send sends req, whose body is of contentType, and returns its 2xx
// answer.
func (s *Speech) send(req *http.Request, contentType string) (*http.Response, error) {
	ctx := req.Context()

	req.Header.Set("Content-Type", contentType)
	if s.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.APIKey)
	}

	resp, err := s.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}

		return nil, fmt.Errorf("speech: %s: %w: %w", where(req), port.ErrUnavailable, err)
	}

	if resp.StatusCode/100 == 2 {
		return resp, nil
	}

	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, fmt.Errorf("speech: %s answered %d: %w", where(req), resp.StatusCode, port.ErrUnavailable)
	}

	return nil, fmt.Errorf("speech: %s answered %d", where(req), resp.StatusCode)
}

// readError reports a body that broke off: with ctx's cause when ctx
// ended, and as unavailable otherwise, since the connection dropped or the
// endpoint went silent.
func (s *Speech) readError(ctx context.Context, resp *http.Response, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	return fmt.Errorf("speech: read %s: %w: %w", where(resp.Request), port.ErrUnavailable, err)
}

// where names a request in an error by method, host and path.
func where(req *http.Request) string {
	return req.Method + " " + req.URL.Host + strings.TrimSuffix(req.URL.Path, "/")
}

// maxWAVData is the most audio a WAV file holds: its RIFF size, a 32-bit
// count, covers the data and 36 bytes of header.
const maxWAVData uint64 = math.MaxUint32 - 36

// wav wraps audio in the 44-byte header of a canonical WAV file: PCM, one
// channel, 16 bits at port.AudioSampleRate.
func wav(audio port.Audio) ([]byte, error) {
	const (
		channels      = 1
		bitsPerSample = 16
		blockAlign    = channels * bitsPerSample / 8
	)

	header := make([]byte, 0, 44+len(audio))
	header = append(header, "RIFF"...)
	size := uint64(len(audio))
	if size > maxWAVData {
		return nil, &port.InvalidError{Field: "audio", Reason: "must fit in one WAV file, under 4 GiB"}
	}

	header = binary.LittleEndian.AppendUint32(header, uint32(size)+36)
	header = append(header, "WAVEfmt "...)
	header = binary.LittleEndian.AppendUint32(header, 16)
	header = binary.LittleEndian.AppendUint16(header, 1)
	header = binary.LittleEndian.AppendUint16(header, channels)
	header = binary.LittleEndian.AppendUint32(header, port.AudioSampleRate)
	header = binary.LittleEndian.AppendUint32(header, port.AudioSampleRate*blockAlign)
	header = binary.LittleEndian.AppendUint16(header, blockAlign)
	header = binary.LittleEndian.AppendUint16(header, bitsPerSample)
	header = append(header, "data"...)
	header = binary.LittleEndian.AppendUint32(header, uint32(size))

	return append(header, audio...), nil
}
