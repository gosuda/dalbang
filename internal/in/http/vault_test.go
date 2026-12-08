package http_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func itemJSON(item port.VaultItem) map[string]any {
	return map[string]any{
		"id": string(item.ID), "name": string(item.Name), "kind": string(item.Kind),
		"origins": []any{string(item.Origins[0])}, "username": item.Username,
		"created_at": item.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": item.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

// TestNew_vaultRoutes: each vault and Secure Form route hands its use case
// the values the body gave, as secrets, and answers with the item, which no
// answer or log line shows a value of.
func TestNew_vaultRoutes(t *testing.T) {
	t.Parallel()

	secret := rand.Text()
	input := map[string]any{
		"name": "Shop login", "kind": "login", "origins": []string{"https://shop.example.com"},
		"username": "ada@example.com", "values": map[string]any{"password": secret},
	}
	answer := map[string]any{"username": "ada@example.com", "values": map[string]any{"password": secret}, "save": true}

	cases := []struct {
		name, method, path string
		body               map[string]any
		wantStatus         int
		wantItems          bool
	}{
		{"list", "GET", "/v1/vault/items", nil, 200, true},
		{"create", "POST", "/v1/vault/items", input, 201, false},
		{"update", "PUT", "/v1/vault/items/item-1", input, 200, false},
		{"delete", "DELETE", "/v1/vault/items/item-1", nil, 204, false},
		{"answer", "POST", "/v1/secure-forms/form-1/answer", answer, 201, false},
		{"decline", "POST", "/v1/secure-forms/form-1/decline", nil, 204, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			var logs bytes.Buffer

			rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))), r)

			want := map[string]any(nil)
			switch {
			case tc.wantItems:
				want = map[string]any{"items": []any{itemJSON(f.item)}}
			case tc.wantStatus != 204:
				want = itemJSON(f.item)
			}

			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, want)
			}

			if strings.Contains(rec.Body.String()+logs.String(), secret) {
				t.Error("the answer or the log holds the value")
			}

			wantGiven(t, f.fakeVault.recorded(), secret)
		})
	}
}

// wantGiven fails the test unless every value the last recorded call
// carries is secret, and an answer arrived whole.
func wantGiven(t *testing.T, calls []any, secret string) {
	t.Helper()

	if len(calls) == 0 {
		return
	}

	if c, ok := calls[len(calls)-1].(answerFormCall); ok && (!c.a.Save || c.a.Username != "ada@example.com") {
		t.Errorf("the answer reached the use case as %+v", c.a)
	}

	for field, v := range givenValues(calls[len(calls)-1]) {
		if field != port.FieldPassword || !v.Equal(port.NewSecret([]byte(secret))) {
			t.Errorf("the use case got %s as another value", field)
		}
	}
}

// givenValues returns the values call carries, nil for a call without any.
func givenValues(call any) port.VaultValues {
	switch c := call.(type) {
	case createVaultItemCall:
		return c.in.Values
	case updateVaultItemCall:
		return c.in.Values
	case answerFormCall:
		return c.a.Values
	default:
		return nil
	}
}

// TestNew_vaultBodyErrors: a body whose values are not strings, or that
// names a field the API lacks, is refused as invalid without quoting it.
func TestNew_vaultBodyErrors(t *testing.T) {
	t.Parallel()

	secret := rand.Text()

	for _, body := range []string{
		`{"name":"Shop","kind":"login","values":{"password":["` + secret + `"]}}`,
		`{"name":"Shop","kind":"login","values":{"password":"` + secret + `"},"value":"` + secret + `"}`,
		`{"values":{"password":"` + secret + `"}`,
	} {
		f := newFakeApp()
		r := newRequest(t, "POST", "/v1/vault/items", body)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

		if rec.Code != 400 || got["code"] != "invalid" || strings.Contains(rec.Body.String(), secret) {
			t.Errorf("body %s answered %d %s, want invalid without the value", body, rec.Code, rec.Body)
		}

		if calls := f.fakeVault.recorded(); len(calls) != 0 {
			t.Errorf("a refused body reached the use case: %+v", calls)
		}
	}
}

// TestNew_vaultErrors: the vault routes answer a failed use case with the
// error contract.
func TestNew_vaultErrors(t *testing.T) {
	t.Parallel()

	for _, fail := range []struct {
		err        error
		wantStatus int
	}{
		{port.ErrNotFound, 404}, {port.ErrConflict, 409}, {port.ErrExpired, 410}, {port.ErrUnavailable, 503}, {errors.New("disk on fire"), 500},
	} {
		f := newFakeApp()
		f.fakeVault.err = fail.err

		r := newRequest(t, "POST", "/v1/secure-forms/form-1/decline", "")
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		if rec, _ := serve(t, newAgentHandler(t, f, discardLogs()), r); rec.Code != fail.wantStatus {
			t.Errorf("a decline that fails with %v answered %d, want %d", fail.err, rec.Code, fail.wantStatus)
		}
	}
}
