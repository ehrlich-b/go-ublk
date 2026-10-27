package logging

import "testing"

func TestLoggerArgumentFormatting(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []any
		want string
	}{
		{"nil", nil, ""},
		{"empty", []any{}, ""},
		{"orphan", []any{"lost"}, ""},
		{"pairs", []any{"a", 1, "b", true}, " a=1 b=true"},
		{"trailing", []any{"a", 1, "lost"}, " a=1"},
		{"nil-value", []any{"a", nil}, " a=<nil>"},
		{"nil-key", []any{nil, "v"}, " <nil>=v"},
		{"mixed", []any{7, false, "name", "two words"}, " 7=false name=two words"},
		{"empty-key", []any{"", "", "b", 2}, " = b=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatArgs(tc.args); got != tc.want {
				t.Fatalf("formatArgs(%#v)=%q want %q", tc.args, got, tc.want)
			}
		})
	}
}
