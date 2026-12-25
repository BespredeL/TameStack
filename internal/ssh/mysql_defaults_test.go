package ssh

import "testing"

func TestEscapeMySQLOptionValue(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{name: "plain", input: "simple-password", want: "simple-password"},
		{name: "quote", input: `pass"word`, want: `pass\"word`},
		{name: "backslash", input: `pass\word`, want: `pass\\word`},
		{name: "mixed", input: `a\"b`, want: `a\\\"b`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := escapeMySQLOptionValue(tc.input); got != tc.want {
				t.Fatalf("escapeMySQLOptionValue(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
