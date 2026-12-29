package toolspill

import (
	"math/rand"
	"strings"
	"testing"
)

// oldPrecheck is the pre-check RedactSecrets used before mayContainSecret,
// kept here only to compare cost in the benchmark.
func oldPrecheck(s string) bool {
	return strings.Contains(s, "sk-") || strings.Contains(s, "ghp_") || strings.Contains(s, "xox") ||
		strings.Contains(s, "AKIA") || strings.Contains(s, "AIza") || strings.Contains(s, "eyJ") ||
		strings.Contains(s, "github_pat_")
}

// fakeSecrets builds one obviously fake token per alternative of
// secretPatterns. They are assembled at run time so no token-shaped literal
// lives in the repository.
func fakeSecrets() map[string]string {
	alnum := strings.Repeat("a1b2", 10) // 40 chars
	return map[string]string{
		"sk":         "sk" + "-" + "test-fake-0000-" + alnum,
		"ghp":        "ghp" + "_" + alnum,
		"gho":        "gho" + "_" + alnum,
		"ghu":        "ghu" + "_" + alnum,
		"ghs":        "ghs" + "_" + alnum,
		"ghr":        "ghr" + "_" + alnum,
		"github_pat": "github" + "_pat_" + alnum,
		"xoxb":       "xox" + "b-" + alnum,
		"akia":       "AK" + "IA" + strings.Repeat("Z9", 8),
		"aiza":       "AI" + "za" + alnum,
		"jwt":        "ey" + "JhbGciOiJ" + alnum,
	}
}

func TestRedactSecretsCoversEveryPatternInAnyCase(t *testing.T) {
	for name, tok := range fakeSecrets() {
		for variant, secret := range map[string]string{
			"original":  tok,
			"maiúsculo": strings.ToUpper(tok),
			"minúsculo": strings.ToLower(tok),
		} {
			if !secretPatterns.MatchString(secret) {
				t.Fatalf("%s/%s: o token de teste não casa com secretPatterns", name, variant)
			}
			// O segredo é a única coisa "suspeita" da saída.
			in := "saída da ferramenta\nvalor: " + secret + "\nfim\n"
			out := RedactSecrets(in)
			if strings.Contains(out, secret) {
				t.Errorf("%s/%s: segredo não foi redigido: %q", name, variant, out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Errorf("%s/%s: marcador [REDACTED] ausente: %q", name, variant, out)
			}
		}
	}
}

func TestRedactSecretsLeavesCleanTextUntouched(t *testing.T) {
	for _, in := range []string{
		"",
		"compilação concluída sem erros\n",
		"task-list, github actions, axioma, eyes, skate",
		largeText(20_000),
	} {
		if out := RedactSecrets(in); out != in {
			t.Errorf("texto sem segredo foi alterado: %q", out)
		}
	}
}

// A pré-checagem precisa ser verdadeira para tudo que a regexp casa; senão o
// segredo passa sem redação.
func TestMayContainSecretIsSupersetOfPatterns(t *testing.T) {
	pieces := []string{
		"sk-", "SK-", "Sk-", "ghp_", "GHP_", "gho_", "GhO_", "ghu_", "GHS_", "ghr_", "github_pat_", "GITHUB_PAT_",
		"xoxb-", "XOXP-", "xoxs-", "AKIA", "akia", "AIza", "aiza", "AIZA", "eyJhbGciOiJ", "EYJHBGCIOIJ",
		"\u017fk-", "s\u212a-", "a\u212aia", "\u017f", "\u212a",
		" ", "\n", "=", "\"", ":", "_", "-", ".", "a", "Z", "0", "9", "x", "é",
		strings.Repeat("a1", 12), strings.Repeat("Z9", 9), strings.Repeat("b-_", 8),
	}
	rng := rand.New(rand.NewSource(7))
	matched := 0
	for i := 0; i < 200_000; i++ {
		var b strings.Builder
		for n := 1 + rng.Intn(6); n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		s := b.String()
		if secretPatterns.MatchString(s) {
			matched++
			if !mayContainSecret(s) {
				t.Fatalf("regexp casa mas a pré-checagem descarta: %q", s)
			}
		}
	}
	if matched < 1000 {
		t.Fatalf("gerador fraco: só %d entradas casaram com a regexp", matched)
	}
}

func BenchmarkRedactPrecheckCleanText(b *testing.B) {
	text := largeText(100_000) + strings.Repeat("go build ./... ok github.com/acme/app-mobile/internal/pkg 0.123s\n", 400)
	b.Run("antiga", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for i := 0; i < b.N; i++ {
			if oldPrecheck(text) {
				b.Fatal("texto limpo")
			}
		}
	})
	b.Run("nova", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for i := 0; i < b.N; i++ {
			if mayContainSecret(text) {
				b.Fatal("texto limpo")
			}
		}
	})
}
