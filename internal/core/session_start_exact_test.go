package core

import "testing"

// Exact resume restarts one stored conversation as it was: every start
// option that would change what runs is refused before any state is opened.
func TestStartExactNativeSessionRefusesStartOptions(t *testing.T) {
	id := "11111111-1111-4111-8111-111111111111"
	cases := []struct {
		name string
		in   SessionStartIn
	}{
		{name: "message", in: SessionStartIn{Message: "hi"}},
		{name: "yolo", in: SessionStartIn{Yolo: true}},
		{name: "auto", in: SessionStartIn{Auto: true}},
		{name: "no wait", in: SessionStartIn{NoWait: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			in.Profile, in.Session, in.ExpectedNativeID = "_test", "fixture", &id
			_, err := startExactNativeSession(in)
			if ce := AsError(err); ce == nil || ce.Code != CodeInvalidInput {
				t.Fatalf("want %s, got %v", CodeInvalidInput, err)
			}
		})
	}
}
