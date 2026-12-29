package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func dripServer(t *testing.T, chunks int, every time.Duration, hang bool) (*httptest.Server, string) {
	t.Helper()
	body := make([]byte, chunks)
	sum := sha256.Sum256(body)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := range body {
			if hang && i == chunks/2 {
				<-r.Context().Done()
				return
			}
			_, _ = w.Write(body[i : i+1])
			w.(http.Flusher).Flush()
			time.Sleep(every)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, hex.EncodeToString(sum[:])
}

// O Timeout do http.Client conta o corpo: um download lento, mas em andamento,
// era abortado e a atualização nunca terminava.
func TestSlowDownloadOutlivesClientTimeout(t *testing.T) {
	ts, sum := dripServer(t, 20, 30*time.Millisecond, false)
	c := New(ts.URL)
	c.HTTP.Timeout = 150 * time.Millisecond
	c.stall = 5 * time.Second
	path, err := c.DownloadArtifact(context.Background(), &Update{
		Artifact: Artifact{Name: "setup.bin", SHA256: sum, Size: 20}, URL: ts.URL,
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Size() != 20 {
		t.Fatalf("arquivo baixado: %v %v", st, err)
	}
	if c.HTTP.Timeout != 150*time.Millisecond {
		t.Fatal("o cliente do manifesto perdeu o Timeout")
	}
}

func TestStalledDownloadIsAborted(t *testing.T) {
	ts, sum := dripServer(t, 10, 0, true)
	c := New(ts.URL)
	c.stall = 200 * time.Millisecond
	dir := t.TempDir()
	start := time.Now()
	_, err := c.DownloadArtifact(context.Background(), &Update{
		Artifact: Artifact{Name: "setup.bin", SHA256: sum, Size: 10}, URL: ts.URL,
	}, dir)
	if !errors.Is(err, errStalled) {
		t.Fatalf("esperava download parado, veio %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("demorou %s para desistir", took)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("sobrou arquivo parcial: %v", left)
	}
}
