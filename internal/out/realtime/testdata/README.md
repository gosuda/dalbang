# Realtime fixtures

No event here was recorded from a live session: no provider key was available. The server events that `realtime_test.go` sends through `internal/fake/realtimeserver` are transcribed from the providers' references, with IDs and values changed where a test needs its own:

| Event | Source |
|---|---|
| `response.output_audio.delta`, `response.output_audio_transcript.done`, `conversation.item.input_audio_transcription.completed`, `input_audio_buffer.speech_started`, `response.function_call_arguments.done`, `response.done` and `error` | The `example` of each server message in https://docs.grok.com/voice-realtime.ws.json, and the field lists of the same events in `realtime.go` of github.com/openai/openai-go/v4 v4.3.0 (`ResponseAudioDeltaEvent`, `ResponseAudioTranscriptDoneEvent`, `ConversationItemInputAudioTranscriptionCompletedEvent`, `InputAudioBufferSpeechStartedEvent`, `ResponseFunctionCallArgumentsDoneEvent`, `ResponseDoneEvent` with `RealtimeResponseUsage`, `RealtimeErrorEvent`) |
| `response.done` without `usage` | The xAI example, whose response carries none |
| `session.created`, `conversation.created`, `session.updated` (sent by the fake) | The xAI examples, and `realtime_websocket_test.go` of the OpenAI module |
| The documented events that report nothing | xAI: the `serverMessages` of the schema above, and https://docs.grok.com/developers/rest-api-reference/inference/voice.md (section Realtime); OpenAI: `RealtimeServerEventUnion.AsAny` in `realtime.go` |

The client events the fake checks come from the same sources: `SessionUpdateEventParam`, `RealtimeSessionCreateRequestParam`, `RealtimeAudioConfigInputParam`, `RealtimeAudioConfigOutputParam`, `ConversationItemCreateEventParam`, `ConversationItemTruncateEventParam` and `ResponseCancelEventParam` for OpenAI, and the `clientMessages` of the xAI schema. xAI's function tools are sent flat, as https://docs.grok.com/developers/model-capabilities/audio/speech-to-speech.md and `examples/voice-agent-phone/xai/src/index.ts` of https://github.com/xai-org/xai-cookbook send them; the schema alone nests them under `function`.
