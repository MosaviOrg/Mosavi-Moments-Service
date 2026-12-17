package req

import (
	"encoding/json"
	"errors"
	"testing"
)

// Per-post visibility is not supported: only a value that restricts nothing is accepted. Keys are generated per run.
func TestPostVisibilityOnlyEmptyOrPublic(t *testing.T) {
	sk, _ := newKey(t)
	_, other := newKey(t)

	base := PostEventSubmit{Event: signedEvent(t, sk, 3001, `{"content":"hello","mediaList":[]}`, nil)}

	accepted := []string{
		"", // missing
		"null",
		"[]", // what the apps send
		" [ ] ",
		"{}",
		`{"scope":""}`,
		`{"scope":"public"}`,
		`{"scope":"public","includePubkeys":[],"excludePubkeys":[]}`,
		`{"scope":"public","includePubkeys":null}`,
	}

	for _, v := range accepted {
		req := base
		req.Visibility = json.RawMessage(v)

		if err := req.Validate(); err != nil {
			t.Errorf("visibility %q: want accepted, got %v", v, err)
		}
	}

	refused := []string{
		`{"scope":"friends"}`,
		`{"scope":"private"}`,
		`{"scope":"include","includePubkeys":["` + other + `"]}`,
		`{"scope":"exclude","excludePubkeys":["` + other + `"]}`,
		`{"scope":"include"}`,
		`{"scope":"exclude"}`,
		`{"scope":"Public"}`,
		`{"scope":"everyone"}`,
		`{"scope":"public","includePubkeys":["` + other + `"]}`,
		`{"scope":"public","excludePubkeys":["` + other + `"]}`,
		`{"includePubkeys":["` + other + `"]}`,
		`{"scope":"public","allow":["` + other + `"]}`,
		`["` + other + `"]`,
		`[{}]`,
		`"public"`,
		`"friends"`,
		`1`,
		`true`,
	}

	for _, v := range refused {
		req := base
		req.Visibility = json.RawMessage(v)

		if err := req.Validate(); !errors.Is(err, ErrVisibilityNotSupported) {
			t.Errorf("visibility %s: want ErrVisibilityNotSupported, got %v", v, err)
		}
	}
}
