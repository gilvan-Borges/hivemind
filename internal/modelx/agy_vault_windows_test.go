//go:build windows

package modelx

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func makeFakeIDToken(email string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]any{
		"email":          email,
		"email_verified": true,
		"sub":            "1234567890",
	})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("fakesig"))
	return header + "." + payload + "." + sig
}

func TestAgyOAuthLoopbackAndManualCodeExchangeEndToEnd(t *testing.T) {
	// Backup and restore real Windows Credential Manager "gemini:antigravity" after test!
	origCred, origEmail, origErr := ReadLiveAgyOAuthCredential()
	t.Cleanup(func() {
		shutdownPendingAgyServer()
		if origErr == nil && len(origCred) > 0 {
			_ = WriteLiveAgyOAuthCredential(origCred)
		}
		_ = origEmail
	})

	// Isolate profiles.json and agy-profiles vault to a temp directory.
	tmpDir := t.TempDir()
	origProfilesPathFn := profilesFilePathFn
	profilesFilePathFn = func() (string, error) {
		return filepath.Join(tmpDir, "provider-profiles.json"), nil
	}
	t.Cleanup(func() {
		profilesFilePathFn = origProfilesPathFn
	})

	// Seed Conta #1 (conta1@example.com) in the live slot and sync it to profiles.
	seed1 := agyKeyringSessionBlob{
		Token: agyKeyringTokenPayload{
			AccessToken:  "ya29.conta1-access",
			TokenType:    "Bearer",
			RefreshToken: "1//conta1-refresh",
			Expiry:       "2026-11-20T20:00:00Z",
			ExpiresIn:    3599,
		},
		AuthMethod:   "consumer",
		IDTokenEmail: "conta1@empresa.com.br",
		WriterID:     agyDefaultWriterID,
	}
	seed1Bytes, _ := json.Marshal(seed1)
	if err := WriteLiveAgyOAuthCredential(seed1Bytes); err != nil {
		t.Fatalf("WriteLiveAgyOAuthCredential seed1: %v", err)
	}
	if _, err := SyncCurrentLiveAgyAccountToProfiles(); err != nil {
		t.Fatalf("SyncCurrentLiveAgyAccountToProfiles seed1: %v", err)
	}

	// Mock Google's OAuth2 token endpoint.
	nextAccountEmail := "conta2@particular.com.br"
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.FormValue("code")
		if code == "" || strings.Contains(code, "invalid") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Invalid code"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"access_token":  "ya29.mock-" + code,
			"token_type":    "Bearer",
			"refresh_token": "1//mock-refresh-" + code,
			"expires_in":    3599,
			"id_token":      makeFakeIDToken(nextAccountEmail),
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockGoogle.Close()

	origTokenEndpoint := agyOAuthTokenEndpoint
	agyOAuthTokenEndpoint = mockGoogle.URL
	t.Cleanup(func() {
		agyOAuthTokenEndpoint = origTokenEndpoint
	})

	// 1. Start the loopback OAuth flow (what ConnectNewAgyGoogleAccount runs).
	authURL, err := startAgyLoopbackOAuthFlow(seed1Bytes, "conta1@empresa.com.br")
	if err != nil {
		t.Fatalf("startAgyLoopbackOAuthFlow: %v", err)
	}
	parsedAuthURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("url.Parse(authURL): %v", err)
	}
	redirectURI := parsedAuthURL.Query().Get("redirect_uri")
	if !strings.HasPrefix(redirectURI, "http://localhost:") {
		t.Fatalf("unexpected redirect_uri: %q", redirectURI)
	}

	// 2. Simulate the browser redirecting back to http://localhost:<port>/oauth-callback?code=4/0Atest_loopback
	cbResp, err := http.Get(redirectURI + "?code=4/0Atest_loopback&state=" + url.QueryEscape(parsedAuthURL.Query().Get("state")))
	if err != nil {
		t.Fatalf("GET loopback callback failed: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on loopback callback, got %d", cbResp.StatusCode)
	}

	// Verify both Conta #1 and Conta #2 exist in isolated vault folders without overwriting each other!
	ov := ListProfilesOverview("")
	var agyProfs []ProviderProfileSummary
	for _, p := range ov.Profiles {
		if p.Provider == "agy" {
			agyProfs = append(agyProfs, p)
		}
	}
	if len(agyProfs) != 2 {
		t.Fatalf("expected 2 isolated AGY Google accounts in pool, got %d: %+v", len(agyProfs), agyProfs)
	}
	for _, p := range agyProfs {
		vpath, _ := AgyProfileVaultPath(p.ID)
		data, rerr := os.ReadFile(vpath)
		if rerr != nil || len(data) == 0 {
			t.Fatalf("missing isolated vault file for %s at %s: %v", p.ID, vpath, rerr)
		}
		if strings.Contains(string(data), "ya29.") || strings.Contains(string(data), "1//") || !strings.Contains(string(data), `"vault_ref": "vault:`) {
			t.Fatalf("oauth-session.json must store vault_ref metadata without plaintext tokens:\n%s", string(data))
		}
	}

	// 3. Also test manual code paste via SubmitAgyOAuthCode (both raw 4/0A... code and full callback URL).
	nextAccountEmail = "conta3@reserva.com.br"
	ov3, err := SubmitAgyOAuthCode("4/0Amanual_paste_code", "")
	if err != nil {
		t.Fatalf("SubmitAgyOAuthCode failed: %v", err)
	}
	var countAfterPaste int
	for _, p := range ov3.Profiles {
		if p.Provider == "agy" {
			countAfterPaste++
		}
	}
	if countAfterPaste != 3 {
		t.Fatalf("expected 3 isolated AGY Google accounts after manual paste, got %d", countAfterPaste)
	}

	// 4. Live Windows Credential Manager ("gemini:antigravity") MUST still belong to Conta #1!
	_, liveEmailAfterAdd, lerr := ReadLiveAgyOAuthCredential()
	if lerr != nil || liveEmailAfterAdd != "conta1@empresa.com.br" {
		t.Fatalf("adding new HiveMind accounts must not switch Antigravity live account; got %q (err=%v)", liveEmailAfterAdd, lerr)
	}

	// 5. WithAgyVaultLease switches temporarily inside fn and restores Conta #1 right after.
	var emailInsideLease string
	if err := WithAgyVaultLease("agy-conta2-particular-com-br", func() error {
		_, emailInsideLease, _ = ReadLiveAgyOAuthCredential()
		return nil
	}); err != nil {
		t.Fatalf("WithAgyVaultLease failed: %v", err)
	}
	if emailInsideLease != "conta2@particular.com.br" {
		t.Fatalf("expected Conta #2 inside lease, got %q", emailInsideLease)
	}
	_, emailAfterLease, _ := ReadLiveAgyOAuthCredential()
	if emailAfterLease != "conta1@empresa.com.br" {
		t.Fatalf("expected Conta #1 restored after lease exit, got %q", emailAfterLease)
	}
}

func TestAgyOAuthRejectsReturnFromAnotherLogin(t *testing.T) {
	tmpDir := t.TempDir()
	origProfilesPathFn := profilesFilePathFn
	profilesFilePathFn = func() (string, error) {
		return filepath.Join(tmpDir, "provider-profiles.json"), nil
	}
	// O Google falso recusa tudo: basta saber se a troca do código foi tentada, e
	// nenhuma conta é gravada.
	var exchanges atomic.Int32
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	origTokenEndpoint := agyOAuthTokenEndpoint
	agyOAuthTokenEndpoint = mockGoogle.URL
	t.Cleanup(func() {
		shutdownPendingAgyServer()
		mockGoogle.Close()
		agyOAuthTokenEndpoint = origTokenEndpoint
		profilesFilePathFn = origProfilesPathFn
	})

	authURL, err := startAgyLoopbackOAuthFlow(nil, "")
	if err != nil {
		t.Fatalf("startAgyLoopbackOAuthFlow: %v", err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	callback := parsed.Query().Get("redirect_uri")
	state := parsed.Query().Get("state")

	get := func(query string) (int, string) {
		t.Helper()
		resp, err := http.Get(callback + query)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	for _, query := range []string{"?code=4/0Aoutro", "?code=4/0Aoutro&state=", "?code=4/0Aoutro&state=errado", "?error=texto-de-fora"} {
		status, body := get(query)
		if status != http.StatusBadRequest || strings.Contains(body, "texto-de-fora") {
			t.Errorf("retorno %s: HTTP %d\n%s", query, status, body)
		}
	}
	for _, pasted := range []string{callback + "?code=4/0Aoutro", callback + "?code=4/0Aoutro&state=errado", "https://example.com/oauth-callback?code=4/0Aoutro&state=errado"} {
		if _, err := SubmitAgyOAuthCode(pasted, ""); err == nil || !strings.Contains(err.Error(), "não pertence") {
			t.Errorf("URL colada %s: erro %v", pasted, err)
		}
	}
	if n := exchanges.Load(); n != 0 {
		t.Fatalf("%d códigos de outro login chegaram à troca", n)
	}

	// O login verdadeiro segue valendo depois das tentativas recusadas.
	for name, submit := range map[string]func(){
		"retorno do navegador": func() { get("?code=4/0Acerto&state=" + url.QueryEscape(state)) },
		"URL colada":           func() { _, _ = SubmitAgyOAuthCode(callback+"?code=4/0Acerto&state="+url.QueryEscape(state), "") },
		"página do agy":        func() { _, _ = SubmitAgyOAuthCode(agyOOBRedirectURI+"?code=4/0Acerto&state=do-agy", "") },
		"código colado":        func() { _, _ = SubmitAgyOAuthCode("4/0Acerto", "") },
	} {
		exchanges.Store(0)
		if submit(); exchanges.Load() == 0 {
			t.Errorf("%s: o código válido não chegou à troca", name)
		}
	}

	// Concluído ou cancelado o login, o state dele deixa de valer.
	for name, finish := range map[string]func(){
		"concluído": shutdownPendingAgyServer,
		"cancelado": func() { CancelAgyOAuthLogin("") },
	} {
		authURL, err := startAgyLoopbackOAuthFlow(nil, "")
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(authURL)
		if err != nil {
			t.Fatal(err)
		}
		finish()
		exchanges.Store(0)
		for _, st := range []string{"", parsed.Query().Get("state")} {
			pasted := parsed.Query().Get("redirect_uri") + "?code=4/0Aoutro&state=" + url.QueryEscape(st)
			if _, err := SubmitAgyOAuthCode(pasted, ""); err == nil || exchanges.Load() != 0 {
				t.Errorf("login %s: a URL com state %q foi aceita: %v", name, st, err)
			}
		}
	}
}
