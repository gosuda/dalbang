package port_test

import (
	"encoding/json"
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestMCPElicitAnswer_fitsTheForm: a form's accept carries an object of the
// form's own fields, each of its type and among its choices, with every
// required one; a URL question's accept, a decline and a cancel carry none.
func TestMCPElicitAnswer_fitsTheForm(t *testing.T) {
	form := port.MCPElicitation{Mode: port.ElicitForm, Fields: json.RawMessage(`{"type":"object","properties":{
		"name":{"type":"string"},"count":{"type":"integer"},"ok":{"type":"boolean"},"size":{"type":"string","enum":["s","m"]}},
		"required":["name"]}`)}
	page := port.MCPElicitation{Mode: port.ElicitURL, URL: "https://example.com/connect"}

	for _, c := range []struct {
		ask    port.MCPElicitation
		answer port.MCPElicitAnswer
		fits   bool
	}{
		{form, accept(`{"name":"Ada","count":3,"ok":true,"size":"m"}`), true},
		{form, accept(`{"name":"Ada"}`), true},
		{form, accept(`{"count":3}`), false},
		{form, accept(`{"name":"Ada","count":3.5}`), false},
		{form, accept(`{"name":"Ada","size":"xl"}`), false},
		{form, accept(`{"name":"Ada","password":"x"}`), false},
		{form, accept(`{"name":7}`), false},
		{form, port.MCPElicitAnswer{Action: port.ElicitDecline}, true},
		{page, port.MCPElicitAnswer{Action: port.ElicitAccept}, true},
	} {
		err := errors.Join(c.answer.Validate(), c.answer.Fits(c.ask))

		var invalid *port.InvalidError
		if c.fits != (err == nil) || err != nil && (!errors.As(err, &invalid) || invalid.Field != "content") {
			t.Errorf("%s answer %s to %s: %v, want fits %v", c.answer.Action, c.answer.Content, c.ask.Mode, err, c.fits)
		}
	}

	for _, a := range []port.MCPElicitAnswer{
		{Action: "allow"},
		{Action: port.ElicitDecline, Content: json.RawMessage(`{"name":"Ada"}`)},
		{Action: port.ElicitAccept, Content: json.RawMessage(`["Ada"]`)},
	} {
		if a.Validate() == nil {
			t.Errorf("Validate accepted %+v", a)
		}
	}
}

func accept(content string) port.MCPElicitAnswer {
	return port.MCPElicitAnswer{Action: port.ElicitAccept, Content: json.RawMessage(content)}
}
