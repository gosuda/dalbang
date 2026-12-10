# Meeting pages

The meeting tests in `internal/out/cdp` read these files. `meeting_platforms.go` holds each platform's table of markers. This file says where each marker comes from and whether a page recorded from the platform confirms it.

## Recorded pages

`recorded/` holds pages captured from the platforms on 2026-12-10. The capture used headless Chrome 158 over DevTools. Except where the table says otherwise, camera and microphone were denied, as a join denies them. No account was signed in and no meeting host was present. Each file is the document's `outerHTML` at the time of capture. Scripts, frames, `<link>`, images and network addresses were removed from it, and the captured URL was dropped. `meet-cant-join.html` also lost its `<style>` blocks (1.6 MB) and two `data-*-program` attributes. `TestMeeting_chromeReadsRecordedPages` reads each page with its platform's table and checks the state it was captured in.

| File | Source | State |
|---|---|---|
| `zoom-prejoin-mic-on.html` | `https://app.zoom.us/wc/join/<id>` of Zoom's public test meeting (`https://zoom.us/test`), web client 7.2.10.13179, captured without the denial | pre-join, camera off (no camera), microphone on |
| `zoom-prejoin.html` | The same address, with camera and microphone denied | pre-join, camera and microphone off |
| `zoom-bot-blocked.html` | The same page after a name was typed and Join was clicked | refused: "Automated bots aren't allowed to join this meeting" |
| `teams-prejoin.html` | `https://teams.microsoft.com/l/meetup-join/...` with a made-up meeting ID, anonymous join, which redirected to `/light-meetings/launch` | pre-join, camera and microphone off, "Continue without audio or video" dialog shown |
| `teams-lobby.html` | The same page after the dialog was closed, a name was typed and Join now was clicked | lobby: "Someone will let you in when the meeting starts" |
| `meet-cant-join.html` | `https://meet.google.com/abc-defg-hij`, a code that does not exist | refused: "You can't join this video call" |

## Markers, by source

A recorded page confirms a marker when the marker matches that page. A marker taken from a public source is unverified until a recorded page confirms it. The sources are:

- **attendee**: [attendee-labs/attendee](https://github.com/attendee-labs/attendee), `bots/google_meet_bot_adapter/google_meet_ui_methods.py` at commit `ba5d038a7834388e376305d4b478f367ac43ede4` (2026-12-02), read on 2026-12-10.
- **transcriptonic**: [vivek-nexus/transcriptonic](https://github.com/vivek-nexus/transcriptonic), `extension/content-scripts/*/config.js` and `index.js` at commit `1e38252610b2d6ab2347e3a15a5d1d1da325505c` (2026-11-05), read on 2026-12-10.

| Platform | Marker | Source | Status |
|---|---|---|---|
| Zoom | pre-join and name `#input-for-name` | recorded | confirmed |
| Zoom | camera `#preview-video-control-button` reads "Video" when off | recorded | confirmed |
| Zoom | microphone `#preview-audio-control-button` reads "Audio" when off and "Mute" when on | recorded | confirmed |
| Zoom | camera "Stop Video" (on) and "Start Video" (off), microphone "Unmute" (off) | none | unverified |
| Zoom | join `button.preview-join-button:not(.preview-join-app-button)` | recorded | confirmed |
| Zoom | refused `#preview-bot-blocked-info` | recorded | confirmed |
| Zoom | lobby text "the meeting host will let you in soon" | none | unverified |
| Zoom | in call `.footer__leave-btn-container` | transcriptonic | unverified |
| Zoom | captions box `.live-transcription-subtitle__box` | transcriptonic | unverified |
| Zoom | captions control "Show Captions" and entry `.live-transcription-subtitle__item` | none | unverified |
| Teams | dialog `[data-tid="get-user-media-wrapper"] button[data-focus-target="gum-continue"]` | recorded | confirmed |
| Teams | pre-join `[data-tid="calling-prejoin-screen"]`, lobby `[data-tid="calling-lobby-screen"]` | recorded | confirmed |
| Teams | name `input[data-tid="prejoin-display-name-input"]`, join `#prejoin-join-button` | recorded | confirmed |
| Teams | camera `input[data-tid="toggle-video"]` and microphone `input[data-tid="toggle-mute"]` read `data-cid` "...-false" when off | recorded | confirmed |
| Teams | `data-cid` "...-true" when on | none | unverified |
| Teams | in call `#hangup-button` | transcriptonic | unverified |
| Teams | captions `[data-tid="closed-caption-renderer-wrapper"]`, `[data-tid="closed-caption-v2-virtual-list-content"]` | transcriptonic | unverified |
| Teams | captions controls `#callingButtons-showMoreBtn`, `#LanguageSpeechMenuControl-id`, `#closed-captions-button`; speaker `[data-tid="author"]`, text `[data-tid="closed-caption-text"]`; refused text "denied access to the meeting" | none | unverified |
| Meet | refused `h1` "You can't join this video call" | recorded | confirmed |
| Meet | name and pre-join `input[type="text"][aria-label="Your name"]` | attendee | unverified |
| Meet | camera and microphone "Turn off ..." (on) and "Turn on ..." (off) | attendee | unverified |
| Meet | join buttons "Ask to join" and "Join now", lobby text "Asking to be let in", refused texts "denied your request to join" and "responded to your request to join" | attendee | unverified |
| Meet | in call `button[jsname="CQylAd"][aria-label="Leave call"]` | attendee | unverified |
| Meet | captions control "Turn on captions", "Turn off captions" when on | attendee | unverified |
| Meet | captions region `div[role="region"][tabindex="0"]` | transcriptonic | unverified |
| Meet | entry `:scope > div`, speaker in the entry's next-to-last child, text in its last child | transcriptonic | unverified. transcriptonic notes that the last two children of the region are not captions, and their markup is not known. |

Only a join to a live meeting can confirm the markers of the call itself: the in-call screen, the captions controls and the caption entries. That join needs a meeting account and a host to admit the bot. Zoom refused the headless capture as a bot. Whether it refuses the computer's own Chromium, which is not headless, is also unverified.

## Reproduced pages

`meet.html`, `teams.html` and `zoom.html` reproduce each platform's join with the markers of its table. `stage.js` drives them: it shows the lobby after Join, then the call, or a refusal when the address has `?refuse`. It then plays `captions.json` once captions are on, and posts every device toggle and the join to `/record`. These pages are synthetic. They prove the adapter's steps, not the platforms' markers.
