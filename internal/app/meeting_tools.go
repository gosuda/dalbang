package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

type joinMeetingArgs struct {
	URL string `json:"url"`
}

func (joinMeetingArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {"url": {"type": "string", "description": "The https link of a Google Meet, Microsoft Teams or Zoom meeting."}},
		"required": ["url"],
		"additionalProperties": false
	}`)
}

func (a joinMeetingArgs) Validate() error {
	if _, ok := port.MeetingPlatformOf(a.URL); !ok {
		return &port.InvalidError{Field: "url", Reason: "must be an https meeting link at meet.google.com, teams.microsoft.com, teams.live.com or zoom.us"}
	}

	return nil
}

// The most bytes read_captions shows of a caption line's speaker and of its
// text.
const (
	maxCaptionSpeaker = 256
	maxCaptionText    = 4096
)

type readCaptionsArgs struct {
	After int `json:"after,omitempty"`
}

func (readCaptionsArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {"after": {"type": "integer", "minimum": 0, "description": "The number of the last line read; leave it out to read from the start."}},
		"additionalProperties": false
	}`)
}

func (a readCaptionsArgs) Validate() error {
	if a.After < 0 {
		return &port.InvalidError{Field: "after", Reason: "must be 0 or more"}
	}

	return nil
}

type leaveMeetingArgs struct{}

func (leaveMeetingArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}

func (leaveMeetingArgs) Validate() error { return nil }

// meetingTools are the tools of meetings, offered on a server whose
// computers' browsers join them. Meetings run captions-only: the computer
// has no WebRTC, so the bot neither hears nor speaks.
var meetingTools = []tool{joinMeetingTool, readCaptionsTool, leaveMeetingTool}

var joinMeetingTool = typedTool[joinMeetingArgs]{
	Name: port.JoinMeetingTool,
	Description: "Join a web meeting in the computer's browser, with camera and microphone off and the captions on, " +
		"once the person allows it. The bot cannot hear or speak there; it reads the captions with read_captions.",
	Effect: port.JoinMeetingEffect,
	runGranted: func(ctx context.Context, env *taskEnv, a joinMeetingArgs, g granted) (toolResult, error) {
		if !g.covers() {
			return toolResult{}, errUngranted
		}

		name, err := env.meetingName(ctx)
		if err != nil {
			return toolResult{}, err
		}

		// One join at a time on the computer: two that both found no meeting
		// would each open one, and the browser would then be in two.
		joins := &env.r.a.computers.machine(env.owner).meetingJoins
		if !joins.TryLock() {
			return toolResult{}, fmt.Errorf("another task is joining a meeting on the computer: %w", port.ErrConflict)
		}
		defer joins.Unlock()

		err = env.meeting(ctx, true, func(ctx context.Context, m port.Meeting) error { return m.JoinMeeting(ctx, a.URL, name) })
		if err != nil {
			return toolResult{}, err
		}

		return textResult(fmt.Sprintf("Joined the meeting at %s as %s, with camera and microphone off and the captions on. "+
			"Read what is said with read_captions.", a.URL, name)), nil
	},
	describe: func(a joinMeetingArgs) (string, string) {
		platform, _ := port.MeetingPlatformOf(a.URL)

		return fmt.Sprintf("Join a %s meeting", meetingNames[platform]), a.URL
	},
	targets: port.TargetDomain,
	target:  func(a joinMeetingArgs) string { return a.URL },
}

var meetingNames = map[port.MeetingPlatform]string{
	port.MeetingGoogleMeet: "Google Meet",
	port.MeetingTeams:      "Microsoft Teams",
	port.MeetingZoom:       "Zoom",
}

var readCaptionsTool = typedTool[readCaptionsArgs]{
	Name:        port.ReadCaptionsTool,
	Description: "Read the caption lines of the meeting the computer's browser is in, after the line numbered after.",
	Effect:      port.EffectRead,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a readCaptionsArgs) (toolResult, error) {
		var read port.CaptionRead

		err := env.meeting(ctx, false, func(ctx context.Context, m port.Meeting) error {
			var err error

			read, err = m.Captions(ctx, a.After)

			return err
		})
		// The captions are page text, read from a tab a fill may have
		// reached, so the hold of that tab applies after the read. A read
		// that failed names no tab, and is refused while any tab is held.
		if env.r.a.computers.machine(env.owner).holds.refuses(read.Tab) {
			return toolResult{}, errPageHeld
		}

		if err != nil {
			return toolResult{}, err
		}

		if len(read.Lines) == 0 {
			return textResult(fmt.Sprintf("No caption line after line %d yet.", a.After)), nil
		}

		// A line shows what its speaker and text hold, masked and then cut, so
		// no cut shows the start of a value.
		s, err := env.scrubber(ctx)
		if err != nil {
			return toolResult{}, err
		}

		var b strings.Builder
		for _, c := range read.Lines {
			fmt.Fprintf(&b, "[%d] %s: %s\n", c.Seq, s.maskCut(string(c.Speaker), maxCaptionSpeaker, c.SpeakerCut), s.maskCut(string(c.Text), maxCaptionText, c.TextCut))
		}

		return textResult(b.String()), nil
	},
}

var leaveMeetingTool = typedTool[leaveMeetingArgs]{
	Name:        port.LeaveMeetingTool,
	Description: "Leave the meeting the computer's browser is in and close its tab.",
	Effect:      port.EffectWrite,
	run: func(ctx context.Context, env *taskEnv, _ leaveMeetingArgs) (toolResult, error) {
		if err := env.meeting(ctx, false, func(ctx context.Context, m port.Meeting) error { return m.LeaveMeeting(ctx) }); err != nil {
			return toolResult{}, err
		}

		return textResult("Left the meeting."), nil
	},
}

// addMeetingTools adds the meeting tools on a server whose computers'
// browsers join meetings.
func (a *agent) addMeetingTools(tb *toolbox) {
	if a.ch.Meetings == nil {
		return
	}

	for _, t := range meetingTools {
		tb.add(t)
	}
}

// errNoMeeting fails a read or a leave on a computer that is not Ready,
// or whose browser does not answer: neither can be in a meeting.
var errNoMeeting = fmt.Errorf("the computer's browser is in no meeting: %w", port.ErrNotFound)

// meeting runs use on the meeting side of the browser of the account's
// computer. Only a join, open, wakes the computer and opens its browser,
// as the browser tool does; a read or a leave only connects, and finds no
// meeting where no browser answers.
func (env *taskEnv) meeting(ctx context.Context, open bool, use func(context.Context, port.Meeting) error) error {
	dial := env.r.a.ch.Meetings.DialMeeting

	var (
		m   port.Meeting
		err error
	)

	if open {
		_, r, err := env.computer(ctx)
		if err != nil {
			return err
		}

		if m, err = dialOpening(ctx, r.comp, dial); err != nil {
			return fmt.Errorf("connect to the browser's meetings: %w", err)
		}
	} else {
		mach := env.r.a.computers.machine(env.owner)

		mach.mu.Lock()
		r := mach.run
		mach.mu.Unlock()

		if r == nil {
			return errNoMeeting
		}

		if m, err = dial(ctx, r.comp); err != nil {
			return errNoMeeting
		}
	}

	return errors.Join(use(ctx, m), m.Close())
}

// meetingName is the name of the task's bot cut to the
// MaxMeetingNameRunes a meeting takes, which it joins a meeting as. A bot
// name may be longer, and the bot keeps it everywhere else.
func (env *taskEnv) meetingName(ctx context.Context) (string, error) {
	var b port.Bot

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = tx.Bot(ctx, env.r.bot)

		return err
	})

	return strings.TrimSpace(clipRunes(strings.TrimSpace(b.Name), port.MaxMeetingNameRunes)), err
}
