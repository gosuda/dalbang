package botframework

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

const (
	// grantURL is Microsoft Entra's token endpoint of a tenant, and
	// connectorScope the Bot Connector service's.
	grantURL       = "https://login.microsoftonline.com/%s/oauth2/v2.0/token"
	connectorScope = "https://api.botframework.com/.default"
	maxAnswerBytes = 64 << 10
)

// refusals are the OAuth errors of Entra's token endpoint that refuse the
// app's ID, tenant or secret: a wrong secret is invalid_client, an unknown
// tenant invalid_request.
var refusals = []string{"invalid_client", "unauthorized_client", "invalid_grant", "invalid_request"}

// CheckTeams trades the app's secret for a token.
func (c *Client) CheckTeams(ctx context.Context, app port.TeamsApp) error {
	_, err := c.connectorToken(ctx, app)

	return err
}

// connectorToken trades the app's secret for a Bot Connector token at
// Entra. Neither the secret nor Entra's answer appears in an error.
func (c *Client) connectorToken(ctx context.Context, app port.TeamsApp) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {app.AppID}, "scope": {connectorScope}}
	_ = app.Secret.Use(func(v []byte) error {
		form.Set("client_secret", string(v))

		return nil
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf(grantURL, url.PathEscape(app.TenantID)), strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("entra token: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return "", fmt.Errorf("entra token: %w: %w", port.ErrUnavailable, err)
	}

	defer func() { _ = resp.Body.Close() }()

	var answer struct {
		Error       string `json:"error"`
		AccessToken string `json:"access_token"`
	}

	decoded := json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(&answer) == nil

	switch {
	case resp.StatusCode == http.StatusOK && decoded && answer.AccessToken != "":
		return answer.AccessToken, nil
	case (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized) && slices.Contains(refusals, answer.Error):
		return "", fmt.Errorf("entra refused the app's ID, tenant or secret: %w", port.ErrChannelCredentials)
	default:
		return "", fmt.Errorf("entra token answered HTTP %d: %w", resp.StatusCode, port.ErrUnavailable)
	}
}

// SendTeams posts text to the conversation of to, as a reply to its thread,
// at its service URL.
func (c *Client) SendTeams(ctx context.Context, app port.TeamsApp, to port.ChannelAddress, text string) error {
	if err := to.Validate(port.ChannelTeams); err != nil {
		return fmt.Errorf("bot connector: %w", err)
	}

	token, err := c.connectorToken(ctx, app)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	req, err := replyRequest(ctx, to, text)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("bot connector: %w: %w", port.ErrUnavailable, err)
	}

	_ = resp.Body.Close()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("bot connector refused the app's token with HTTP %d: %w", resp.StatusCode, port.ErrChannelCredentials)
	default:
		return fmt.Errorf("bot connector answered HTTP %d: %w", resp.StatusCode, port.ErrUnavailable)
	}
}

// replyRequest is the Bot Connector request that posts text to the
// conversation of to: a reply to its thread when it names one, as the send
// and receive document shows, and a new message in the conversation when
// not.
func replyRequest(ctx context.Context, to port.ChannelAddress, text string) (*http.Request, error) {
	endpoint := strings.TrimSuffix(to.ServiceURL, "/") + "/v3/conversations/" + url.PathEscape(to.Conversation) + "/activities"
	reply := map[string]any{"type": "message", "text": text, "conversation": map[string]string{"id": to.Conversation}}

	if to.Thread != "" {
		endpoint += "/" + url.PathEscape(to.Thread)
		reply["replyToId"] = to.Thread
	}

	body, err := json.Marshal(reply)
	if err != nil {
		return nil, fmt.Errorf("bot connector: encode the reply: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("bot connector: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	return req, nil
}
