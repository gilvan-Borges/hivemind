package gitx

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestNetworkTimeout(t *testing.T) {
	for _, tc := range []struct {
		env     string
		seconds int
		want    time.Duration
	}{
		{"", 0, 2 * time.Minute},
		{"3m", 0, 3 * time.Minute},
		{"90", 0, 90 * time.Second},
		{"3m", 30, 30 * time.Second},
		{"1s", 0, 2 * time.Minute},
		{"abc", 5, 2 * time.Minute},
	} {
		t.Setenv("HIVEMIND_GIT_TIMEOUT", tc.env)
		if got := NetworkTimeout(tc.seconds); got != tc.want {
			t.Errorf("env %q, %d s: got %s, want %s", tc.env, tc.seconds, got, tc.want)
		}
	}
}

// O servidor aceita a conexão e nunca responde.
func TestRunFetchGivesUpOnSilentRemote(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	prev := fetchTimeout
	fetchTimeout = func() time.Duration { return 500 * time.Millisecond }
	defer func() { fetchTimeout = prev }()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g := Local{}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git://" + ln.Addr().String() + "/app.git"}} {
		if _, err := g.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := runFetch(ctx, g, dir, "origin", "main"); err == nil {
		t.Fatal("o fetch deveria falhar")
	}
	if ctx.Err() != nil {
		t.Fatal("o fetch só parou no limite externo")
	}
}
