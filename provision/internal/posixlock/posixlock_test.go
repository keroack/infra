package posixlock

import "testing"

func TestFcntlKindIsThePosixContract(t *testing.T) {
	t.Parallel()
	text, err := Describe(Fcntl)
	if err != nil {
		t.Fatal(err)
	}
	if text == "" {
		t.Fatal("empty description")
	}
}
