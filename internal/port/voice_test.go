package port_test

import (
	"errors"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestVoiceSetup_validate: a conversation runs in one of the two modes.
func TestVoiceSetup_validate(t *testing.T) {
	for _, mode := range []port.VoiceMode{port.VoicePipeline, port.VoiceRealtime} {
		if err := (port.VoiceSetup{Bot: "bot-1", Mode: mode}).Validate(); err != nil {
			t.Errorf("Validate(%s) = %v, want ok", mode, err)
		}
	}

	for _, mode := range []port.VoiceMode{"", "allow", "Realtime"} {
		if invalid, ok := errors.AsType[*port.InvalidError]((port.VoiceSetup{Bot: "bot-1", Mode: mode}).Validate()); !ok || invalid.Field != "mode" {
			t.Errorf("Validate(%q) = %v, want an invalid mode", mode, invalid)
		}
	}
}

// TestVoiceInput_validate: a client streams at most a second of whole
// samples at a time, and names the reply it reports on with a time played
// of zero or more.
func TestVoiceInput_validate(t *testing.T) {
	cases := []struct {
		in    port.VoiceInput
		field string
	}{
		{port.VoiceAudio{Audio: make([]byte, 48000)}, ""},
		{port.VoiceAudio{Audio: make([]byte, 48002)}, "audio"},
		{port.VoiceAudio{Audio: make([]byte, 481)}, "audio"},
		{port.VoiceAudio{}, "audio"},
		{port.VoiceEndOfSpeech{}, ""},
		{port.VoiceBargeIn{Reply: "rep-1", Played: 1200 * time.Millisecond}, ""},
		{port.VoiceBargeIn{Played: time.Second}, "reply_id"},
		{port.VoicePlayed{Reply: "rep-1", Played: -time.Millisecond}, "played_ms"},
		{port.VoicePlayed{Reply: "rep-1"}, ""},
	}

	for _, tc := range cases {
		err := tc.in.Validate()
		if invalid, ok := errors.AsType[*port.InvalidError](err); tc.field == "" && err != nil || tc.field != "" && (!ok || invalid.Field != tc.field) {
			t.Errorf("Validate(%#v) = %v, want field %q", tc.in, err, tc.field)
		}
	}
}
