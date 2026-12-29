package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func noProxy(*http.Request) (*url.URL, error) { return nil, nil }

func TestCheckWebDialAddr(t *testing.T) {
	for _, tc := range []struct {
		addr                 string
		strict, withLoopback bool // permitido?
	}{
		{"127.0.0.1:80", false, true},
		{"127.8.9.1:443", false, true},
		{"[::1]:80", false, true},
		{"[::ffff:127.0.0.1]:80", false, true},
		{"169.254.169.254:80", false, false},
		{"[::ffff:169.254.169.254]:80", false, false},
		{"10.0.0.1:80", false, false},
		{"172.16.0.1:80", false, false},
		{"192.168.1.1:80", false, false},
		{"100.100.100.200:80", false, false},
		{"0.0.0.0:80", false, false},
		{"[::]:80", false, false},
		{"[fc00::1]:80", false, false},
		{"[fe80::1%eth0]:80", false, false},
		{"224.0.0.1:80", false, false},
		{"sem-porta", false, false},
		{"nome.example.com:80", false, false}, // Control sempre recebe IP
		{"93.184.215.14:443", true, true},
		{"100.128.0.1:443", true, true},
		{"172.32.0.1:443", true, true},
		{"[2606:4700::1111]:443", true, true},
	} {
		for loopback, want := range map[bool]bool{false: tc.strict, true: tc.withLoopback} {
			if err := checkWebDialAddr(tc.addr, loopback); (err == nil) != want {
				t.Errorf("checkWebDialAddr(%q, %v) = %v, permitido esperado = %v", tc.addr, loopback, err, want)
			}
		}
	}
}

// O nome só é conhecido como loopback depois de resolvido, no connect.
func TestWebFetchTransportRefusesNameResolvingToLoopback(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "segredo interno")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	target := "http://localhost:" + u.Port() + "/"

	get := func(allowLoopback bool) error {
		tr := newWebFetchRoundTripper(allowLoopback, noProxy)
		defer tr.CloseIdleConnections()
		resp, err := (&http.Client{Transport: tr}).Get(target)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(false); err == nil || !strings.Contains(err.Error(), "resolve para loopback") {
		t.Fatalf("conexão a loopback deveria ser recusada, veio %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("o servidor interno foi alcançado")
	}
	if err := get(true); err != nil {
		t.Fatalf("a exceção de loopback deveria permitir: %v", err)
	}
}

// Um proxy em loopback (o caso comum) continua alcançável, e o alvo público é
// pedido a ele; sem proxy, o mesmo endereço segue recusado.
func TestWebFetchWorksBehindLoopbackProxy(t *testing.T) {
	var asked atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.URL.String())
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)

	tr := newWebFetchRoundTripper(false, func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "docs.example.com" {
			return proxyURL, nil
		}
		return nil, nil
	})
	defer tr.CloseIdleConnections()
	d := Deps{HTTPClient: &http.Client{Transport: tr}}
	out, err := d.webFetch(context.Background(), webFetchArgs{URL: "http://docs.example.com/guia"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "via proxy") || asked.Load() != "http://docs.example.com/guia" {
		t.Fatalf("pedido ao proxy = %v, saída:\n%s", asked.Load(), out)
	}
	// Só o endereço do proxy é liberado, não o loopback em geral.
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	if resp, err := (&http.Client{Transport: tr}).Get(other.URL); err == nil {
		resp.Body.Close()
		t.Fatal("outro serviço em loopback não pode ser alcançado")
	}
	// Nem o próprio proxy, quando é ele o alvo e NO_PROXY o deixa sem proxy.
	asked.Store("")
	if resp, err := (&http.Client{Transport: tr}).Get("http://localhost:" + proxyURL.Port() + "/admin"); err == nil {
		resp.Body.Close()
		t.Fatalf("o proxy foi alcançado como alvo direto: %v", asked.Load())
	} else if !strings.Contains(err.Error(), "resolve para loopback") {
		t.Fatal(err)
	}
}

// O motivo da recusa chega ao agente em vez de virar uma URL cortada.
func TestWebFetchReportsDialRefusal(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	tr := newWebFetchRoundTripper(false, noProxy)
	defer tr.CloseIdleConnections()
	// WebFetchAllowLoopback libera o literal em parseWebURL; quem recusa é o dialer.
	d := Deps{HTTPClient: &http.Client{Transport: tr}, WebFetchAllowLoopback: true}
	_, err := d.webFetch(context.Background(), webFetchArgs{URL: srv.URL + "/x?token=abc"})
	if err == nil || !strings.Contains(err.Error(), "resolve para loopback") || strings.Contains(err.Error(), "token") {
		t.Fatalf("erro = %v", err)
	}
}

func TestDefaultWebFetchClientIsGuarded(t *testing.T) {
	tr, ok := (Deps{}).httpClient().Transport.(*webFetchRoundTripper)
	if !ok || tr != webFetchTransport(false) {
		t.Fatalf("cliente padrão sem o transporte protegido: %T", (Deps{}).httpClient().Transport)
	}
	if _, err := tr.direct.DialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil || !strings.Contains(err.Error(), "link-local") {
		t.Fatalf("dial = %v", err)
	}
}
