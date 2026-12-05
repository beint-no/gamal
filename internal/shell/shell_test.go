package shell

import "testing"

func TestJoinQuotesShellMetacharacters(t *testing.T) {
	got := Join([]string{"docker", "logs", "container;touch /tmp/unsafe", "plain"})
	want := "docker logs 'container;touch /tmp/unsafe' plain"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
