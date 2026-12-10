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

		name, err := env.botName(ctx)
		if err != nil {
			return toolResult{}, err
		}

		err = env.meeting(ctx, func(ctx context.Context, m port.Meeting) error { return m.JoinMeeting(ctx, a.URL, name) })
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
		var lines []port.Caption

		err := env.meeting(ctx, func(ctx context.Context, m port.Meeting) error {
			var err error

			lines, err = m.Captions(ctx, a.After)

			return err
		})
		if err != nil {
			return toolResult{}, err
		}

		if len(lines) == 0 {
			return textResult(fmt.Sprintf("No caption line after line %d yet.", a.After)), nil
		}

		var b strings.Builder
		for _, c := range lines {
			fmt.Fprintf(&b, "[%d] %s: %s\n", c.Seq, c.Speaker, c.Text)
		}

		return textResult(b.String()), nil
	},
}

var leaveMeetingTool = typedTool[leaveMeetingArgs]{
	Name:        port.LeaveMeetingTool,
	Description: "Leave the meeting the computer's browser is in and close its tab.",
	Effect:      port.EffectWrite,
	run: func(ctx context.Context, env *taskEnv, _ leaveMeetingArgs) (toolResult, error) {
		if err := env.meeting(ctx, func(ctx context.Context, m port.Meeting) error { return m.LeaveMeeting(ctx) }); err != nil {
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

// meeting runs use on the meeting side of the browser of the account's
// computer, woken first when it is not Ready.
func (env *taskEnv) meeting(ctx context.Context, use func(context.Context, port.Meeting) error) error {
	_, r, err := env.computer(ctx)
	if err != nil {
		return err
	}

	m, err := dialOpening(ctx, r.comp, env.r.a.ch.Meetings.DialMeeting)
	if err != nil {
		return fmt.Errorf("connect to the browser's meetings: %w", err)
	}

	return errors.Join(use(ctx, m), m.Close())
}

// botName is the name of the task's bot, which it joins a meeting as.
func (env *taskEnv) botName(ctx context.Context) (string, error) {
	var b port.Bot

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = tx.Bot(ctx, env.r.bot)

		return err
	})

	return b.Name, err
}
