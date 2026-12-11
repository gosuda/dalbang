# Speech fixtures

None of these were recorded from a live endpoint: no provider key was available when they were made. Each answer body is transcribed from the provider's reference, and the audio is synthesized.

| File | What it is | Source |
|---|---|---|
| `openai-transcription.json` | The answer of `POST /v1/audio/transcriptions` with `response_format` `json` | The example answer in https://developers.openai.com/api/docs/guides/speech-to-text, and `Transcription` in `audiotranscription.go` of github.com/openai/openai-go/v4 v4.3.0 |
| `xai-stt.json` | The answer of `POST /v1/stt` | The response example of "Speech to text - REST" in https://docs.grok.com/developers/rest-api-reference/inference/voice.md |
| `speech.pcm` | 100 ms of a 440 Hz tone at amplitude 12000: 2400 samples of 16-bit signed little-endian PCM, one channel, 24 kHz, the format both speech routes are asked for | Synthesized; OpenAI documents its `pcm` as "raw samples in 24kHz (16-bit signed, low-endian), without the header" (https://developers.openai.com/api/docs/guides/text-to-speech), and xAI's `output_format` `{"codec": "pcm", "sample_rate": 24000}` as raw audio bytes (https://docs.grok.com/developers/model-capabilities/audio/text-to-speech.md) |

The request side is grounded the same way: the routes and fields in the doc comment of `speech.go`, which `internal/fake/speechserver` checks from the references independently.
