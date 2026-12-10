package cdp

import (
	"context"
	"errors"

	"gosuda.org/dalbang/internal/port"
)

// The bounds and names the meeting tests check against.
const (
	AdmitTimeout  = admitTimeout
	SettleTimeout = settleTimeout
	MeetingWorld  = meetingWorld
)

// ProbedPage is what ProbeMeeting read of a page: the first state it showed
// and, on the pre-join screen, whether the camera and the microphone read
// on.
type ProbedPage struct {
	State           string
	CameraOn, MicOn bool
}

var stateNames = map[pageState]string{
	stateUnknown: "unknown", statePrejoin: "prejoin", stateLobby: "lobby", stateInCall: "in call", stateRefused: "refused",
}

// ProbeMeeting opens address in a tab of its own, as a join does, reads it
// with its platform's table, and closes the tab. It clicks nothing.
func ProbeMeeting(ctx context.Context, mt port.Meeting, address string) (ProbedPage, error) {
	m := mt.(*meeting)

	platform, ok := port.MeetingPlatformOf(address)
	if !ok {
		return ProbedPage{}, errors.New("not a meeting address")
	}

	t, err := m.open(ctx)
	if err != nil {
		return ProbedPage{}, err
	}

	probed, err := probePage(ctx, &joining{t: t, p: meetingPages[platform]}, address)

	return probed, errors.Join(err, m.close(context.WithoutCancel(ctx), t))
}

func probePage(ctx context.Context, j *joining, address string) (ProbedPage, error) {
	if err := j.t.load(ctx, address); err != nil {
		return ProbedPage{}, err
	}

	state, err := j.firstState(ctx)
	if err != nil || state != statePrejoin {
		return ProbedPage{State: stateNames[state]}, err
	}

	camera, err := j.isOn(ctx, j.p.camera, "camera")
	if err != nil {
		return ProbedPage{}, err
	}

	mic, err := j.isOn(ctx, j.p.mic, "microphone")

	return ProbedPage{State: stateNames[state], CameraOn: camera, MicOn: mic}, err
}
