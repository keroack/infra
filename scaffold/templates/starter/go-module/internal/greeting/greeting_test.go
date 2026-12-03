package greeting

import "testing"

func TestForGreetsItsSubject(t *testing.T) {
	if got := For("demo"); got != "Hello from demo." {
		t.Fatalf("For(demo) = %q", got)
	}
}
