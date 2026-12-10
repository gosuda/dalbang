package cdp

import "gosuda.org/dalbang/internal/port"

// meetingPage is where one platform's web client shows each step of a join.
// testdata/meeting/README.md names the recorded page or the dated public
// source of every entry, and which entries no recorded page confirms yet.
type meetingPage struct {
	signs pageSigns
	// dismiss are dialogs closed before the pre-join steps, when shown.
	dismiss []marker
	name    marker
	camera  toggle
	mic     toggle
	// join is the control that asks to join; exactly one element of its
	// markers must show.
	join []marker
	// captionsOn are the controls clicked in turn to turn captions on.
	captionsOn []marker
}

// pageSigns is what the page script reads on every call: the markers of
// each state a join passes through, and where the captions are.
type pageSigns struct {
	// Prejoin shows the screen that takes the name and the devices.
	Prejoin marker `json:"prejoin"`
	// Lobby shows that the meeting holds the browser until someone lets it
	// in, InCall that it is in the call, Refused that it will not be let in.
	Lobby   []marker `json:"lobby"`
	InCall  marker   `json:"inCall"`
	Refused []marker `json:"refused"`
	// CaptionsShown shows that captions are on.
	CaptionsShown marker     `json:"captionsShown"`
	Captions      captionDOM `json:"captions"`
}

// marker is the elements selector names, kept to those whose rendered text
// contains text when text is set.
type marker struct {
	Selector string `json:"selector"`
	Text     string `json:"text,omitzero"`
}

// toggle is a device control whose attr reads one of on or off.
type toggle struct {
	at   marker
	attr string
	on   []string
	off  []string
}

// captionDOM is where the captions are: the entries in region, oldest
// first, each with the speaker and the text inside it. An empty speaker
// reads none; an empty text reads the entry itself.
type captionDOM struct {
	Region  string `json:"region"`
	Entry   string `json:"entry"`
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

// meetingPages holds the page of every platform port.MeetingPlatformOf
// accepts.
var meetingPages = map[port.MeetingPlatform]*meetingPage{
	port.MeetingGoogleMeet: {
		signs: pageSigns{
			Prejoin: marker{Selector: `input[type="text"][aria-label="Your name"]`},
			Lobby:   []marker{{Selector: "body", Text: "Asking to be let in"}},
			InCall:  marker{Selector: `button[jsname="CQylAd"][aria-label="Leave call"]`},
			Refused: []marker{
				{Selector: "h1", Text: "You can't join this video call"},
				{Selector: "body", Text: "denied your request to join"},
				{Selector: "body", Text: "responded to your request to join"},
			},
			CaptionsShown: marker{Selector: `button[aria-label="Turn off captions"]`},
			Captions: captionDOM{
				Region:  `div[role="region"][tabindex="0"]`,
				Entry:   ":scope > div",
				Speaker: ":scope > :nth-last-child(2)",
				Text:    ":scope > :last-child",
			},
		},
		name: marker{Selector: `input[type="text"][aria-label="Your name"]`},
		camera: toggle{
			at:   marker{Selector: `[role="button"][aria-label="Turn off camera"], [role="button"][aria-label="Turn on camera"], button[aria-label="Turn off camera"], button[aria-label="Turn on camera"]`},
			attr: "aria-label",
			on:   []string{"Turn off camera"},
			off:  []string{"Turn on camera"},
		},
		mic: toggle{
			at:   marker{Selector: `[role="button"][aria-label="Turn off microphone"], [role="button"][aria-label="Turn on microphone"], button[aria-label="Turn off microphone"], button[aria-label="Turn on microphone"]`},
			attr: "aria-label",
			on:   []string{"Turn off microphone"},
			off:  []string{"Turn on microphone"},
		},
		join:       []marker{{Selector: "button", Text: "Ask to join"}, {Selector: "button", Text: "Join now"}},
		captionsOn: []marker{{Selector: `button[aria-label="Turn on captions"]`}},
	},
	port.MeetingTeams: {
		signs: pageSigns{
			Prejoin:       marker{Selector: `[data-tid="calling-prejoin-screen"]`},
			Lobby:         []marker{{Selector: `[data-tid="calling-lobby-screen"]`}},
			InCall:        marker{Selector: "#hangup-button"},
			Refused:       []marker{{Selector: "body", Text: "denied access to the meeting"}},
			CaptionsShown: marker{Selector: `[data-tid="closed-caption-renderer-wrapper"]`},
			Captions: captionDOM{
				Region:  `[data-tid="closed-caption-v2-virtual-list-content"]`,
				Entry:   ":scope > *",
				Speaker: `[data-tid="author"]`,
				Text:    `[data-tid="closed-caption-text"]`,
			},
		},
		dismiss: []marker{{Selector: `[data-tid="get-user-media-wrapper"] button[data-focus-target="gum-continue"]`}},
		name:    marker{Selector: `input[data-tid="prejoin-display-name-input"]`},
		camera: toggle{
			at:   marker{Selector: `input[data-tid="toggle-video"]`},
			attr: "data-cid",
			on:   []string{"toggle-video-true"},
			off:  []string{"toggle-video-false"},
		},
		mic: toggle{
			at:   marker{Selector: `input[data-tid="toggle-mute"]`},
			attr: "data-cid",
			on:   []string{"toggle-mute-true"},
			off:  []string{"toggle-mute-false"},
		},
		join: []marker{{Selector: "#prejoin-join-button"}},
		captionsOn: []marker{
			{Selector: "#callingButtons-showMoreBtn"},
			{Selector: "#LanguageSpeechMenuControl-id"},
			{Selector: "#closed-captions-button"},
		},
	},
	port.MeetingZoom: {
		signs: pageSigns{
			Prejoin:       marker{Selector: "#input-for-name"},
			Lobby:         []marker{{Selector: "body", Text: "the meeting host will let you in soon"}},
			InCall:        marker{Selector: ".footer__leave-btn-container"},
			Refused:       []marker{{Selector: "#preview-bot-blocked-info"}},
			CaptionsShown: marker{Selector: ".live-transcription-subtitle__box"},
			Captions: captionDOM{
				Region: ".live-transcription-subtitle__box",
				Entry:  ".live-transcription-subtitle__item",
			},
		},
		name: marker{Selector: "#input-for-name"},
		camera: toggle{
			at:   marker{Selector: "#preview-video-control-button"},
			attr: "aria-label",
			on:   []string{"Stop Video"},
			off:  []string{"Start Video", "Video"},
		},
		mic: toggle{
			at:   marker{Selector: "#preview-audio-control-button"},
			attr: "aria-label",
			on:   []string{"Mute"},
			off:  []string{"Unmute", "Audio"},
		},
		join:       []marker{{Selector: "button.preview-join-button:not(.preview-join-app-button)"}},
		captionsOn: []marker{{Selector: "button", Text: "Show Captions"}},
	},
}
