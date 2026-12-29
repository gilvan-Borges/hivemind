package remote

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// callsControls conta toda chamada que chegaria ao disco com um workspace.
type callsControls struct {
	stubControls
	calls []string
}

func (c *callsControls) SetPermissionMode(ws, _ string) error {
	c.calls = append(c.calls, ws)
	return nil
}

func scopeRequest(srv *Server, method, url, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := srv.AttachLocal(httptest.NewRequest(method, url, strings.NewReader(body)))
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// O celular pareado age nos projetos do usuário, não em qualquer pasta.
func TestWorkspaceOutsideProjectsIsRefused(t *testing.T) {
	hub := NewHub()
	hub.RegisterProject("/srv/acme/app-mobile", "app-mobile", "", "", "")
	deps := &callsControls{}
	srv := NewServer(hub, deps, Config{})
	routes := []struct{ method, url, body string }{
		{http.MethodGet, "/api/v1/sessions?workspace=WS", ""},
		{http.MethodGet, "/api/v1/session?workspace=WS&id=s", ""},
		{http.MethodPost, "/api/v1/runs/start", `{"laneId":"l","workspace":"WS","objective":"x"}`},
		{http.MethodPost, "/api/v1/runs/start", `{"runMode":"resident","workspace":"WS","objective":"x"}`},
		{http.MethodPost, "/api/v1/runs/redirect", `{"laneId":"l","workspace":"WS","objective":"x"}`},
		{http.MethodGet, "/api/v1/git/diffs?workspace=WS", ""},
		{http.MethodGet, "/api/v1/git/prs?workspace=WS", ""},
		{http.MethodGet, "/api/v1/git/issues?workspace=WS", ""},
		{http.MethodGet, "/api/v1/autoreview/status?workspace=WS", ""},
		{http.MethodPost, "/api/v1/autoreview/poll?workspace=WS", ""},
		{http.MethodPost, "/api/v1/autoreview/poll", `{"workspace":"WS"}`},
		{http.MethodPost, "/api/v1/session/read", `{"workspace":"WS","sessionId":"s"}`},
		{http.MethodPost, "/api/v1/session/delete", `{"workspace":"WS","sessionId":"s"}`},
		{http.MethodPost, "/api/v1/project/permission", `{"workspace":"WS","permissionMode":"full"}`},
		{http.MethodPost, "/api/v1/git/commit", `{"workspace":"WS","message":"m"}`},
		{http.MethodPost, "/api/v1/git/pr", `{"workspace":"WS","title":"t"}`},
		{http.MethodGet, "/api/v1/loops?workspace=WS", ""},
		{http.MethodPost, "/api/v1/loops/stop", `{"workspace":"WS","id":"i"}`},
		{http.MethodPost, "/api/v1/loops/pause", `{"workspace":"WS","id":"i"}`},
		{http.MethodPost, "/api/v1/loops/resume", `{"workspace":"WS","id":"i"}`},
	}
	for _, ws := range []string{"/srv/acme", "/srv/acme/app-mobile/../org-beta", "/srv/org-alpha"} {
		for _, r := range routes {
			url, body := strings.ReplaceAll(r.url, "WS", ws), strings.ReplaceAll(r.body, "WS", ws)
			if rec := scopeRequest(srv, r.method, url, body); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "projeto não encontrado") {
				t.Errorf("%s %s com %s = %d %s", r.method, r.url, ws, rec.Code, rec.Body.String())
			}
		}
	}
	if len(deps.started) != 0 || len(deps.calls) != 0 || deps.deleted != "" || deps.stopped != "" || deps.readID != "" {
		t.Fatalf("pasta recusada chegou ao host: %+v", deps)
	}
	// As mesmas rotas aceitam o projeto aberto.
	for _, r := range routes {
		url, body := strings.ReplaceAll(r.url, "WS", "/srv/acme/app-mobile"), strings.ReplaceAll(r.body, "WS", "/srv/acme/app-mobile")
		if rec := scopeRequest(srv, r.method, url, body); strings.Contains(rec.Body.String(), "projeto não encontrado") {
			t.Errorf("%s %s recusou o projeto aberto", r.method, r.url)
		}
	}
}

// O agente residente pode começar sem projeto.
func TestResidentRunWithoutWorkspaceIsAccepted(t *testing.T) {
	deps := &fakeDeps{}
	srv := NewServer(NewHub(), deps, Config{})
	rec := scopeRequest(srv, http.MethodPost, "/api/v1/runs/start", `{"runMode":"resident","objective":"oi"}`)
	if rec.Code != http.StatusAccepted || len(deps.started) != 1 {
		t.Fatalf("residente sem projeto = %d %s", rec.Code, rec.Body.String())
	}
}

func TestResolveWorkspaceUsesTheHostPath(t *testing.T) {
	hub := NewHub()
	hub.RegisterProject(`C:\work\acme`, "acme", "", "", "")
	hub.RegisterProject("/srv/App", "App", "", "", "")
	hub.RegisterProject("/srv/app", "app", "", "", "")
	hub.SetRecentWorkspaces(func() []string { return []string{"/srv/org-beta"} })
	for in, want := range map[string]string{
		"c:/work/acme/":  `C:\work\acme`,
		"/srv/App":       "/srv/App",
		"/srv/app":       "/srv/app",
		"/srv/org-beta":  "/srv/org-beta",
		"/srv/org-alpha": "",
		"":               "",
		"/":              "",
	} {
		if got, ok := hub.ResolveWorkspace(in); got != want || ok != (want != "") {
			t.Errorf("ResolveWorkspace(%q) = %q %v, queria %q", in, got, ok, want)
		}
	}
}
