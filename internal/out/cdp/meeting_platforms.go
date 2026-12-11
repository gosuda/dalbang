package cdp

import (
	"net/url"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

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
	// captionsOn are the controls clicked in turn to turn captions on. A
	// control is passed over when the one after it already shows.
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
			at:   marker{Selector: `div[aria-label="Turn off camera"], button[aria-label="Turn off camera"], div[aria-label="Turn on camera"], button[aria-label="Turn on camera"]`},
			attr: "aria-label",
			on:   []string{"Turn off camera"},
			off:  []string{"Turn on camera"},
		},
		mic: toggle{
			at:   marker{Selector: `div[aria-label="Turn off microphone"], button[aria-label="Turn off microphone"], div[aria-label="Turn on microphone"], button[aria-label="Turn on microphone"]`},
			attr: "aria-label",
			on:   []string{"Turn off microphone"},
			off:  []string{"Turn on microphone"},
		},
		join:       []marker{{Selector: "button", Text: "Ask to join"}, {Selector: "button", Text: "Join now"}},
		captionsOn: []marker{{Selector: `button[aria-label="Turn on captions"]`}},
	},
	port.MeetingTeams: {
		signs: pageSigns{
			Prejoin: marker{Selector: `[data-tid="calling-prejoin-screen"]`},
			Lobby:   []marker{{Selector: `[data-tid="calling-lobby-screen"]`}},
			InCall:  marker{Selector: "#hangup-button"},
			Refused: []marker{
				{Selector: "body", Text: "denied access to the meeting"},
				{Selector: "body", Text: "Your request to join was declined"},
			},
			CaptionsShown: marker{Selector: `[data-tid="closed-caption-renderer-wrapper"]`},
			Captions: captionDOM{
				Region:  `[data-tid="closed-caption-renderer-wrapper"]`,
				Entry:   ".fui-ChatMessageCompact",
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
			Prejoin: marker{Selector: "#input-for-name"},
			Lobby:   []marker{{Selector: "body", Text: "host to start the meeting"}},
			InCall:  marker{Selector: ".footer__leave-btn-container"},
			Refused: []marker{
				{Selector: "#preview-bot-blocked-info"},
				{Selector: "body", Text: "Passcode wrong"},
				{Selector: "body", Text: "The host requires authentication on the commercial Zoom platform to join this meeting"},
			},
			CaptionsShown: marker{Selector: ".live-transcription-subtitle__box"},
			Captions: captionDOM{
				Region: ".live-transcription-subtitle__box",
				Entry:  ":scope > *",
			},
		},
		name: marker{Selector: "#input-for-name"},
		camera: toggle{
			at:   marker{Selector: "#preview-video-control-button"},
			attr: "aria-label",
			off:  []string{"Video"},
		},
		mic: toggle{
			at:   marker{Selector: "#preview-audio-control-button"},
			attr: "aria-label",
			on:   []string{"Mute"},
			off:  []string{"Audio"},
		},
		join: []marker{{Selector: "button.preview-join-button:not(.preview-join-app-button)"}},
		captionsOn: []marker{
			{Selector: `div[aria-label="More meeting control "]`},
			{Selector: `a[aria-label="Captions"]`},
			{Selector: `a[aria-label="Your caption settings grouping Show Captions"]`},
		},
	},
}

// joinAddress is the address the browser opens to join the meeting at u. A
// Zoom invite link, /j/<id>, opens a page that offers the desktop app; the
// web client is /wc/join/<id> on app.zoom.us, which takes the invite's
// query and the passcode in it.
func joinAddress(platform port.MeetingPlatform, u *url.URL) string {
	id, invite := strings.CutPrefix(u.Path, "/j/")
	if platform != port.MeetingZoom || !invite || id == "" || strings.Trim(id, "0123456789") != "" {
		return u.String()
	}

	return (&url.URL{Scheme: "https", Host: "app.zoom.us", Path: "/wc/join/" + id, RawQuery: u.RawQuery}).String()
}
