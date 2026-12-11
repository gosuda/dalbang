package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeChannels is a port.Channels, XLinks and TeamsActivities whose
// answers each test sets. Every use case records its call.
type fakeChannels struct {
	channel   port.Channel
	signInURL string
	// xReturn is the return of the link LandXLink lands.
	xReturn port.XReturn
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	createChannelCall struct {
		bot port.BotID
		in  port.ChannelInput
	}
	updateChannelCall struct {
		id port.ChannelID
		in port.ChannelInput
	}
	teamsActivityCall struct {
		id            port.ChannelID
		authorization string
		body          string
	}
	startXLinkCall struct {
		bot port.BotID
		ret port.XReturn
	}
	landXLinkCall   struct{ state, code string }
	finishXLinkCall struct{ state, handoff string }
)

func newFakeChannels() *fakeChannels {
	created := time.Date(2026, 12, 10, 18, 30, 0, 0, seoul)

	return &fakeChannels{
		channel: port.Channel{
			ID: "channel-1", Bot: "bot-1", Spec: port.SlackChannel{AppToken: "item-app", BotToken: "item-bot"}, Enabled: true,
			State: port.ChannelFailed, Problem: port.ProblemChannelCredentials, CreatedAt: created, UpdatedAt: created.Add(time.Hour),
		},
		signInURL: "https://x.com/i/oauth2/authorize?state=s",
		xReturn:   port.XReturnWeb,
	}
}

func (f *fakeChannels) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeChannels) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeChannels) ListChannels(context.Context, port.Principal) ([]port.Channel, error) {
	return []port.Channel{f.channel}, f.err
}

func (f *fakeChannels) CreateChannel(_ context.Context, _ port.Principal, bot port.BotID, in port.ChannelInput) (port.Channel, error) {
	f.record(createChannelCall{bot, in})

	return f.channel, f.err
}

func (f *fakeChannels) UpdateChannel(_ context.Context, _ port.Principal, id port.ChannelID, in port.ChannelInput) (port.Channel, error) {
	f.record(updateChannelCall{id, in})

	return f.channel, f.err
}

func (f *fakeChannels) DeleteChannel(_ context.Context, _ port.Principal, id port.ChannelID) error {
	f.record(id)

	return f.err
}

func (f *fakeChannels) TestChannel(_ context.Context, _ port.Principal, id port.ChannelID) (port.Channel, error) {
	f.record(id)

	return f.channel, f.err
}

func (f *fakeChannels) StartXLink(_ context.Context, _ port.Principal, bot port.BotID, ret port.XReturn) (string, error) {
	f.record(startXLinkCall{bot, ret})

	return f.signInURL, f.err
}

// LandXLink lands every link with the handoff secret the-handoff.
func (f *fakeChannels) LandXLink(_ context.Context, state string, code port.Secret) (port.XHandoff, port.XReturn, error) {
	f.record(landXLinkCall{state, revealed(code)})

	if f.err != nil {
		return port.XHandoff{}, "", f.err
	}

	return port.XHandoff{State: state, Secret: port.NewSecret([]byte("the-handoff"))}, f.xReturn, nil
}

func (f *fakeChannels) FinishXLink(_ context.Context, _ port.Principal, h port.XHandoff) (port.Channel, error) {
	f.record(finishXLinkCall{h.State, revealed(h.Secret)})

	return port.Channel{ID: "channel-x", Bot: "bot-1", Spec: port.XChannel{UserID: "4242", Username: "ada_lovelace"}, Enabled: true, State: port.ChannelReady}, f.err
}

func (f *fakeChannels) ReceiveTeamsActivity(_ context.Context, id port.ChannelID, authorization string, body []byte) error {
	f.record(teamsActivityCall{id, authorization, string(body)})

	return f.err
}
