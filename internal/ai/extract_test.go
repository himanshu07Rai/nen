package ai

import "testing"

func TestExtractJSON(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{`{"a":1}`, `{"a":1}`, true},
		{"```json\n{\"a\":\"}\"}\n```", `{"a":"}"}`, true},
		{"Here you go:\n{\"summary\":\"x\",\"n\":{\"k\":2}}\nhope that helps", `{"summary":"x","n":{"k":2}}`, true},
		{"no json here", "", false},
		{`{"broken":`, "", false},
	}
	for _, c := range cases {
		got, ok := ExtractJSON(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ExtractJSON(%q) = %q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}
