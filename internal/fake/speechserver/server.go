// Package speechserver is an in-process speech endpoint for tests. It serves
// OpenAI's audio routes or xAI's, checks each request against the
// provider's reference, records what it was sent, and answers with the
// bodies a test gives it.
//
// It is written from the references, not from the adapter it tests, so the
// two can disagree:
//
//   - OpenAI: POST /audio/transcriptions takes a multipart model and file
//     and answers {"text"}; POST /audio/speech takes JSON model, input, voice
//     and response_format, whose "pcm" is raw 16-bit little-endian samples at
//     24 kHz. github.com/openai/openai-go/v4 v4.3.0 audiotranscription.go and
//     audiospeech.go, and
//     https://developers.openai.com/api/docs/guides/text-to-speech
//   - xAI: POST /stt takes a multipart file, which must be the last part, and
//     for raw audio audio_format and sample_rate; POST /tts takes JSON text,
//     voice_id, language (required) and output_format, and answers raw audio
//     bytes. https://docs.grok.com/developers/rest-api-reference/inference/voice.md
//
// The fake serves only PCM at 24 kHz, the one format dalbang asks for, and
// refuses any other with 400, as the providers refuse a format they do not
// serve.
package speechserver

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"sync"
)

// Dialect selects the routes the server serves.
type Dialect string

const (
	OpenAI Dialect = "openai"
	XAI    Dialect = "xai"
)

// Config says what a Server serves.
type Config struct {
	Dialect Dialect
	// Key is the bearer token every request must carry; empty takes none.
	Key string
	// Transcription is the body of every transcription answer.
	Transcription []byte
	// Speech is the audio of every speech answer.
	Speech []byte
	// Chunks are the sizes of the speech answer's first writes, each flushed
	// on its own; the rest of Speech follows in one write.
	Chunks []int
	// Status, when set, answers every request with it and an error body.
	Status int
}

// Request is one request as the server read it.
type Request struct {
	// Route is the request's path.
	Route string
	// Fields are the names of the multipart fields in the order sent, or
	// of the JSON body's top-level keys sorted.
	Fields []string
	Model  string
	Voice  string
	// Text is the text to speak.
	Text string
	// Language is xAI's language field.
	Language string
	// Audio is the PCM sent for transcription, out of its WAV file when it
	// came in one.
	Audio []byte
}

// Server is the fake endpoint. Its zero value is not usable; call New.
type Server struct {
	cfg Config

	mu sync.Mutex
	// +checklocks:mu
	requests []Request
}

// New returns a Server that serves cfg.
func New(cfg Config) *Server {
	return &Server{cfg: cfg}
}

// Requests returns every request served so far, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.requests)
}

// ServeHTTP serves one request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Key != "" && r.Header.Get("Authorization") != "Bearer "+s.cfg.Key {
		fail(w, http.StatusUnauthorized, "missing or wrong API key")

		return
	}

	if s.cfg.Status != 0 {
		fail(w, s.cfg.Status, http.StatusText(s.cfg.Status))

		return
	}

	routes := map[string]func(*http.Request) (Request, error){
		"/audio/transcriptions": openAITranscription,
		"/audio/speech":         openAISpeech,
	}
	if s.cfg.Dialect == XAI {
		routes = map[string]func(*http.Request) (Request, error){"/stt": xaiSTT, "/tts": xaiTTS}
	}

	route, ok := routes[r.URL.Path]
	if !ok || r.Method != http.MethodPost {
		fail(w, http.StatusNotFound, "no such route")

		return
	}

	req, err := route(r)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())

		return
	}

	req.Route = r.URL.Path

	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()

	if req.Text != "" {
		s.speak(w)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(s.cfg.Transcription)
}

// speak writes Speech as Chunks says.
func (s *Server) speak(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "audio/pcm")
	w.WriteHeader(http.StatusOK)

	rest := s.cfg.Speech
	flusher, _ := w.(http.Flusher)

	for _, n := range s.cfg.Chunks {
		n = min(n, len(rest))
		_, _ = w.Write(rest[:n])
		rest = rest[n:]

		if flusher != nil {
			flusher.Flush()
		}
	}

	_, _ = w.Write(rest)
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]map[string]string{"error": {"message": message}})
}

// form reads a multipart body: its fields by name, their order, and the file.
func form(r *http.Request) (fields map[string]string, order []string, file []byte, err error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, nil, nil, errors.New("want a multipart/form-data body")
	}

	reader := multipart.NewReader(r.Body, params["boundary"])
	fields = map[string]string{}

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return fields, order, file, nil
		}
		if err != nil {
			return nil, nil, nil, err
		}

		data, err := io.ReadAll(part)
		if err != nil {
			return nil, nil, nil, err
		}

		name := part.FormName()
		order = append(order, name)

		if name == "file" {
			if part.FileName() == "" {
				return nil, nil, nil, errors.New("file must be a file part")
			}
			file = data

			continue
		}

		fields[name] = string(data)
	}
}

func openAITranscription(r *http.Request) (Request, error) {
	fields, order, file, err := form(r)

	switch {
	case err != nil:
		return Request{}, err
	case fields["model"] == "":
		return Request{}, errors.New("model is required")
	case file == nil:
		return Request{}, errors.New("file is required")
	case fields["response_format"] != "" && fields["response_format"] != "json":
		return Request{}, errors.New("this fake answers response_format json only")
	}

	audio, err := readWAV(file)
	if err != nil {
		return Request{}, err
	}

	return Request{Fields: order, Model: fields["model"], Audio: audio}, nil
}

func xaiSTT(r *http.Request) (Request, error) {
	fields, order, file, err := form(r)

	switch {
	case err != nil:
		return Request{}, err
	case file == nil:
		return Request{}, errors.New("file is required")
	case order[len(order)-1] != "file":
		return Request{}, errors.New("file must be the last field in the multipart form")
	case fields["audio_format"] != "pcm" || fields["sample_rate"] != "24000":
		return Request{}, errors.New("this fake takes raw audio_format pcm at sample_rate 24000 only")
	case len(file)%2 != 0:
		return Request{}, errors.New("pcm is 2 bytes a sample")
	}

	return Request{Fields: order, Model: fields["model"], Audio: file}, nil
}

// jsonBody decodes a JSON object body and returns its keys sorted.
func jsonBody(r *http.Request, into any) ([]string, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, err
	}

	if err := json.Unmarshal(data, into); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)

	return names, nil
}

func openAISpeech(r *http.Request) (Request, error) {
	var body struct {
		Model          string `json:"model"`
		Input          string `json:"input"`
		Voice          string `json:"voice"`
		ResponseFormat string `json:"response_format"`
	}

	keys, err := jsonBody(r, &body)

	switch {
	case err != nil:
		return Request{}, err
	case body.Model == "" || body.Input == "" || body.Voice == "":
		return Request{}, errors.New("model, input and voice are required")
	case body.ResponseFormat != "pcm":
		return Request{}, errors.New("this fake answers response_format pcm only")
	}

	return Request{Fields: keys, Model: body.Model, Voice: body.Voice, Text: body.Input}, nil
}

func xaiTTS(r *http.Request) (Request, error) {
	var body struct {
		Text         string `json:"text"`
		VoiceID      string `json:"voice_id"`
		Language     string `json:"language"`
		OutputFormat struct {
			Codec      string `json:"codec"`
			SampleRate int    `json:"sample_rate"`
		} `json:"output_format"`
	}

	keys, err := jsonBody(r, &body)

	switch {
	case err != nil:
		return Request{}, err
	case body.Text == "" || body.Language == "":
		return Request{}, errors.New("text and language are required")
	case body.OutputFormat.Codec != "pcm" || body.OutputFormat.SampleRate != 24000:
		return Request{}, errors.New("this fake answers codec pcm at sample_rate 24000 only")
	}

	return Request{Fields: keys, Voice: body.VoiceID, Text: body.Text, Language: body.Language}, nil
}

// waveChunks returns the chunks of a RIFF WAVE file whose RIFF size
// matches it.
func waveChunks(file []byte) ([]byte, error) {
	if len(file) < 12 || string(file[:4]) != "RIFF" || string(file[8:12]) != "WAVE" ||
		int(binary.LittleEndian.Uint32(file[4:8])) != len(file)-8 {
		return nil, errors.New("file is not a WAV file whose RIFF size matches it")
	}

	return file[12:], nil
}

// pcm24k is the fmt chunk of PCM, one channel, 16 bits at 24 kHz.
var pcm24k = []byte{1, 0, 1, 0, 0xc0, 0x5d, 0, 0, 0x80, 0xbb, 0, 0, 2, 0, 16, 0}

// readWAV returns the samples of a WAV file, refusing any but PCM, one
// channel, 16 bits at 24 kHz. It walks the RIFF chunks rather than assume
// the 44-byte layout.
func readWAV(file []byte) ([]byte, error) {
	rest, err := waveChunks(file)
	if err != nil {
		return nil, err
	}

	var format []byte

	for len(rest) >= 8 {
		id, size := string(rest[:4]), int(binary.LittleEndian.Uint32(rest[4:8]))
		if size > len(rest)-8 {
			return nil, errors.New("a WAV chunk runs past the file")
		}

		body := rest[8 : 8+size]

		switch {
		case id == "fmt ":
			format = body
		case id == "data" && bytes.Equal(format, pcm24k):
			return body, nil
		case id == "data":
			return nil, errors.New("this fake takes PCM, one channel, 16 bits at 24 kHz only")
		}

		rest = rest[8+size+size%2:]
	}

	return nil, errors.New("the WAV file has no data chunk")
}
