package ai

import (
	"strings"
	"testing"
)

func TestExplainExit(t *testing.T) {
	cases := []struct {
		code    int
		name    string
		meaning string
	}{
		{0, "OK", "clean exit"},
		{1, "EPERM", ""},
		{2, "ENOENT", ""},
		{13, "EACCES", ""},
		{137, "SIGKILL", "OOM"},
		{139, "SIGSEGV", ""},
		{143, "SIGTERM", ""},
		{127, "NOT_FOUND", ""},
	}
	for _, c := range cases {
		got, ok := ExplainExit(c.code)
		if !ok {
			t.Errorf("ExplainExit(%d): not found", c.code)
			continue
		}
		if got.Name != c.name {
			t.Errorf("ExplainExit(%d).Name = %q, want %q", c.code, got.Name, c.name)
		}
		if c.meaning != "" && !strings.Contains(got.Meaning, c.meaning) {
			t.Errorf("ExplainExit(%d).Meaning = %q, want it to mention %q", c.code, got.Meaning, c.meaning)
		}
	}
}

func TestExplainExitNegative(t *testing.T) {
	if _, ok := ExplainExit(-1); ok {
		t.Fatal("unknown codes must report ok=false")
	}
}
