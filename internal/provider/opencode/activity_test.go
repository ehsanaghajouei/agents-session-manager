package opencode

import (
	"maps"
	"testing"
)

func TestActive(t *testing.T) {
	for _, tt := range []struct {
		name, response string
		want           map[string]bool
	}{
		{"running", `{"data":{"ses_active":{"type":"running"},"ses_other":{"type":"future"}}}`, map[string]bool{"ses_active": true}},
		{"empty", `{"data":{}}`, map[string]bool{}},
		{"missing", `{"error":"not available"}`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ex, check := fixtureExecutor(t, tt.response)
			got, err := NewClient("").Active(t.Context(), ex)
			check("/api/session/active")
			if !maps.Equal(got, tt.want) || (err != nil) != (tt.want == nil) {
				t.Fatalf("Active = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestWaitingForInput(t *testing.T) {
	for _, tt := range []struct {
		name, response string
		waiting, fail  bool
	}{
		{"pending", `{"data":[{"sessionID":"ses_test","id":"form_1"}]}`, true, false},
		{"answered or cancelled", `{"data":[]}`, false, false},
		{"missing data", `{}`, false, true},
		{"null data", `{"data":null}`, false, true},
		{"wrong session", `{"data":[{"sessionID":"ses_other"}]}`, false, true},
		{"invalid response", `not json`, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ex, check := fixtureExecutor(t, tt.response)
			got, err := NewClient("").WaitingForInput(t.Context(), ex, "ses_test")
			check("/api/session/ses_test/form")
			if got != tt.waiting || (err != nil) != tt.fail {
				t.Fatalf("WaitingForInput = %v, %v; want %v, error %v", got, err, tt.waiting, tt.fail)
			}
		})
	}
}

func TestWaitingForInputRejectsInvalidSession(t *testing.T) {
	_, err := NewClient("").WaitingForInput(t.Context(), executor{}, "../bad")
	if err == nil {
		t.Fatal("expected invalid session error")
	}
}
