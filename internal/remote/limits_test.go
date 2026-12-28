package remote

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gilvan-Borges/HiveMind/relaywire"
)

// countingBody registra quanto do corpo o servidor chegou a ler.
type countingBody struct {
	rd   io.Reader
	read int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.rd.Read(p)
	c.read += int64(n)
	return n, err
}

func (c *countingBody) Close() error { return nil }

func redeemRequest(body io.Reader, length int64) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/pair/redeem", nil)
	req.Body = io.NopCloser(body)
	req.ContentLength = length
	req.RemoteAddr = "198.51.100.20:4242"
	return req
}

// O resgate é público e usava o teto de 32 MiB dos quadros: cada tentativa
// anônima fazia o bridge alocar o corpo inteiro.
func TestRedeemRejectsLargeBodyBeforeReading(t *testing.T) {
	srv := testServer(t)
	if _, err := srv.Pairing(); err != nil {
		t.Fatal(err)
	}
	big := `{"appPub":"x","nonce":"y","ciphertext":"` + strings.Repeat("A", 1<<20) + `"}`

	// Content-Length declarado: recusa sem ler um byte.
	cb := &countingBody{rd: strings.NewReader(big)}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, redeemRequest(cb, int64(len(big))))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("1 MiB no resgate deveria ser 413, veio %d (%s)", rec.Code, rec.Body.String())
	}
	if cb.read != 0 {
		t.Fatalf("o corpo foi lido (%d bytes) antes de recusar pelo Content-Length", cb.read)
	}

	// Sem Content-Length (chunked): lê no máximo o teto pequeno.
	cb = &countingBody{rd: strings.NewReader(big)}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, redeemRequest(cb, -1))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("resgate chunked grande deveria ser 413, veio %d", rec.Code)
	}
	if cb.read > maxRedeemBytes+1024 {
		t.Fatalf("leu %d bytes de um resgate anônimo (teto %d)", cb.read, maxRedeemBytes)
	}

	// Um resgate legítimo cabe com muita folga e continua funcionando.
	sess := pairDevice(t, srv)
	if sess.token == "" {
		t.Fatal("pareamento legítimo falhou depois do limite")
	}
}

func TestRealRedeemBodyFitsTheLimit(t *testing.T) {
	app, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	offer, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(redeemPlain{V: lanProto, Offer: strings.Repeat("o", 22), AppPub: app.PublicB64(), Nonce: strings.Repeat("n", 22)})
	box, err := app.Seal(offer.Public, plain)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(redeemBody{AppPub: app.PublicB64(), Nonce: box.Nonce, Ciphertext: box.Ciphertext})
	if len(body)*8 > maxRedeemBytes {
		t.Fatalf("corpo real de resgate tem %d bytes; o teto de %d ficou apertado", len(body), maxRedeemBytes)
	}
}

func frameRequest(body io.Reader, length int64) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Body = io.NopCloser(body)
	req.ContentLength = length
	return req
}

// Sem aparelho pareado nenhum quadro pode ser autêntico: o corpo não é lido.
func TestFrameBodyNotReadWithoutPairedDevice(t *testing.T) {
	srv := testServer(t)
	junk := bytes.Repeat([]byte("A"), 4<<20)
	cb := &countingBody{rd: bytes.NewReader(junk)}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, frameRequest(cb, -1))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sem pareamento deveria ser 401, veio %d", rec.Code)
	}
	if cb.read != 0 {
		t.Fatalf("leu %d bytes de um quadro sem nenhum aparelho pareado", cb.read)
	}
}

// Com aparelho pareado o corpo ainda é lido antes da autenticação, mas só até
// o maior quadro que poderia ser válido (antes: 32 MiB).
func TestFrameBodyCappedBeforeAuthentication(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	cb := &countingBody{rd: bytes.NewReader(nil)}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, frameRequest(cb, maxFrameBytes+1))
	if rec.Code != http.StatusRequestEntityTooLarge || cb.read != 0 {
		t.Fatalf("Content-Length acima do teto: status %d, lidos %d", rec.Code, cb.read)
	}

	junk := bytes.Repeat([]byte("A"), 24<<20)
	cb = &countingBody{rd: bytes.NewReader(junk)}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, frameRequest(cb, -1))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("quadro de 24 MiB deveria ser 413, veio %d", rec.Code)
	}
	if cb.read > maxFrameBytes+(64<<10) {
		t.Fatalf("leu %d bytes antes de autenticar (teto %d)", cb.read, maxFrameBytes)
	}
}

// O maior plaintext aceito (maxPlainBytes) precisa caber no teto do quadro.
func TestLargestValidFrameStillFits(t *testing.T) {
	srv, _, deps, sess := newTestServer(t)
	body := map[string]any{
		"laneId": "l1", "workspace": "/srv/acme/app-mobile", "objective": "anexo grande",
		"images": []map[string]string{{"name": "foto.png", "mimeType": "image/png", "dataBase64": ""}},
	}
	overhead := len(withToken(t, body, sess.token))
	body["images"] = []map[string]string{{
		"name": "foto.png", "mimeType": "image/png",
		"dataBase64": strings.Repeat("A", maxPlainBytes-overhead),
	}}
	plain := withToken(t, body, sess.token)
	if len(plain) != maxPlainBytes {
		t.Fatalf("plaintext de teste com %d bytes, queria %d", len(plain), maxPlainBytes)
	}
	raw := sess.seal(t, body)
	if len(raw) > maxFrameBytes {
		t.Fatalf("quadro válido de %d bytes não cabe no teto de %d", len(raw), maxFrameBytes)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/start", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("o maior quadro válido deveria passar, veio %d", rec.Code)
	}
	if len(deps.started) != 1 || len(deps.started[0].Images) != 1 {
		t.Fatalf("start não chegou ao destino: %+v", len(deps.started))
	}
}
