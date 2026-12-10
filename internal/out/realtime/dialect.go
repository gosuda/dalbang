package realtime

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// dialect is what differs between the providers: how a session is set up,
// and which documented events report nothing an output holds.
type dialect struct {
	sessionUpdate func(setup port.RealtimeSetup, cfg Config) ([]byte, error)
	// silent lists the documented server events that Recv consumes.
	silent []string
}

// pcm is audio/pcm at port.AudioSampleRate, both providers' format object.
type pcm struct {
	Type string `json:"type"`
	Rate int    `json:"rate"`
}

var pcm24k = pcm{Type: "audio/pcm", Rate: port.AudioSampleRate}

type serverVAD struct {
	Type string `json:"type"`
}

type functionTool struct {
	Type        string         `json:"type"`
	Name        port.ToolName  `json:"name"`
	Description string         `json:"description,omitzero"`
	Parameters  jsontext.Value `json:"parameters,omitzero"`
}

// tools converts setup's tools, and only those, to function tools; an
// empty list is sent as [], which replaces whatever the provider offered.
func tools(setup port.RealtimeSetup) []functionTool {
	out := make([]functionTool, 0, len(setup.Tools))
	for _, t := range setup.Tools {
		out = append(out, functionTool{Type: "function", Name: t.Name, Description: t.Description, Parameters: jsontext.Value(t.Parameters)})
	}

	return out
}

func encodeUpdate(session any) ([]byte, error) {
	data, err := json.Marshal(struct {
		Type    string `json:"type"`
		Session any    `json:"session"`
	}{Type: "session.update", Session: session})
	if err != nil {
		return nil, fmt.Errorf("realtime: encode session.update: %w", err)
	}

	return data, nil
}

// transcriptionModel is both providers' transcription object.
type transcriptionModel struct {
	Model string `json:"model"`
}

type openAIInput struct {
	Format        pcm                `json:"format"`
	TurnDetection serverVAD          `json:"turn_detection"`
	Transcription transcriptionModel `json:"transcription"`
}

type openAIOutput struct {
	Format pcm    `json:"format"`
	Voice  string `json:"voice,omitzero"`
}

type openAIAudio struct {
	Input  openAIInput  `json:"input"`
	Output openAIOutput `json:"output"`
}

type openAISession struct {
	Type         string         `json:"type"`
	Instructions string         `json:"instructions"`
	Tools        []functionTool `json:"tools"`
	Audio        openAIAudio    `json:"audio"`
}

// openAI nests the voice under audio.output and the turn detection and
// transcription under audio.input, in a session of type "realtime".
var openAI = dialect{
	sessionUpdate: func(setup port.RealtimeSetup, cfg Config) ([]byte, error) {
		return encodeUpdate(openAISession{
			Type:         "realtime",
			Instructions: setup.Instructions,
			Tools:        tools(setup),
			Audio: openAIAudio{
				Input: openAIInput{
					Format:        pcm24k,
					TurnDetection: serverVAD{Type: "server_vad"},
					Transcription: transcriptionModel{Model: cfg.TranscriptionModel},
				},
				Output: openAIOutput{Format: pcm24k, Voice: cfg.Voice},
			},
		})
	},
	silent: []string{
		"conversation.created",
		"conversation.item.created",
		"conversation.item.deleted",
		"conversation.item.input_audio_transcription.delta",
		"conversation.item.input_audio_transcription.failed",
		"conversation.item.retrieved",
		"conversation.item.truncated",
		"input_audio_buffer.cleared",
		"input_audio_buffer.committed",
		"input_audio_buffer.dtmf_event_received",
		"input_audio_buffer.speech_stopped",
		"rate_limits.updated",
		"response.output_audio_transcript.delta",
		"response.content_part.added",
		"response.content_part.done",
		"response.created",
		"response.function_call_arguments.delta",
		"response.output_item.added",
		"response.output_item.done",
		"response.output_text.delta",
		"response.output_text.done",
		"session.created",
		"session.updated",
		"output_audio_buffer.started",
		"output_audio_buffer.stopped",
		"output_audio_buffer.cleared",
		"conversation.item.added",
		"conversation.item.done",
		"input_audio_buffer.timeout_triggered",
		"conversation.item.input_audio_transcription.segment",
		"mcp_list_tools.in_progress",
		"mcp_list_tools.completed",
		"mcp_list_tools.failed",
		"response.mcp_call_arguments.delta",
		"response.mcp_call_arguments.done",
		"response.mcp_call.in_progress",
		"response.mcp_call.completed",
		"response.mcp_call.failed",
	},
}

type xAISide struct {
	Format pcm `json:"format"`
}

// xAIInput names a transcription model only when one is set: xAI
// transcribes the person without one, and with grok-transcribe adds live
// updates.
type xAIInput struct {
	Format        pcm                 `json:"format"`
	Transcription *transcriptionModel `json:"transcription,omitzero"`
}

type xAIAudio struct {
	Input  xAIInput `json:"input"`
	Output xAISide  `json:"output"`
}

type xAISession struct {
	Instructions  string         `json:"instructions"`
	Voice         string         `json:"voice,omitzero"`
	TurnDetection serverVAD      `json:"turn_detection"`
	Tools         []functionTool `json:"tools"`
	Audio         xAIAudio       `json:"audio"`
}

// xAI takes the voice and the turn detection at the top of the session, and
// transcribes the person whether or not it is given a transcription model.
var xAI = dialect{
	sessionUpdate: func(setup port.RealtimeSetup, cfg Config) ([]byte, error) {
		var transcription *transcriptionModel
		if cfg.TranscriptionModel != "" {
			transcription = &transcriptionModel{Model: cfg.TranscriptionModel}
		}

		return encodeUpdate(xAISession{
			Instructions:  setup.Instructions,
			Voice:         cfg.Voice,
			TurnDetection: serverVAD{Type: "server_vad"},
			Tools:         tools(setup),
			Audio:         xAIAudio{Input: xAIInput{Format: pcm24k, Transcription: transcription}, Output: xAISide{Format: pcm24k}},
		})
	},
	silent: []string{
		"session.created",
		"conversation.created",
		"session.updated",
		"input_audio_buffer.speech_stopped",
		"input_audio_buffer.committed",
		"input_audio_buffer.timeout_triggered",
		"input_audio_buffer.cleared",
		"conversation.item.deleted",
		"conversation.item.added",
		"conversation.item.truncated",
		"conversation.item.input_audio_transcription.updated",
		"input_audio_buffer.dtmf_event_received",
		"response.created",
		"response.output_item.added",
		"response.output_item.done",
		"response.content_part.added",
		"response.content_part.done",
		"response.output_audio_transcript.delta",
		"response.text.delta",
		"response.output_text.delta",
		"response.function_call_arguments.delta",
		"mcp_list_tools.in_progress",
		"mcp_list_tools.completed",
		"mcp_list_tools.failed",
		"response.mcp_call_arguments.delta",
		"response.mcp_call_arguments.done",
		"response.mcp_call.in_progress",
		"response.mcp_call.completed",
		"response.mcp_call.failed",
		// Not in xAI's reference, but handled by its cookbook's working
		// phone agent; response.done follows with the status cancelled.
		"response.cancelled",
	},
}

func (d dialect) isSilent(event string) bool { return slices.Contains(d.silent, event) }
