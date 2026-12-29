package tools

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gilvan-Borges/HiveMind/internal/strx"
)

// scanLinesReference é a implementação anterior de scanFileForQuery sobre o
// conteúdo já lido: uma string por linha e strings.ToLower na linha inteira.
// Fica aqui como oráculo do resultado byte a byte.
func scanLinesReference(content, relSlash string, re *regexp.Regexp, needle string, caseSensitive bool, remaining int) []string {
	if remaining <= 0 {
		return nil
	}
	if remaining > searchMaxMatchesPerFile {
		remaining = searchMaxMatchesPerFile
	}
	probe := content
	if len(probe) > 512 {
		probe = probe[:512]
	}
	if strings.IndexByte(probe, 0) >= 0 {
		return nil
	}
	var out []string
	lineNo := 0
	rest := content
	for len(rest) > 0 {
		var line string
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			line, rest = rest, ""
		}
		line = strings.TrimSuffix(line, "\r") // bufio.ScanLines remove o \r final
		lineNo++
		matched := false
		if re != nil {
			matched = re.MatchString(line)
		} else if caseSensitive {
			matched = strings.Contains(line, needle)
		} else {
			matched = strings.Contains(strings.ToLower(line), needle)
		}
		if !matched {
			continue
		}
		trimmed := strx.TruncateBytes(strings.TrimSpace(line), searchMaxLineBytes, "…")
		out = append(out, fmt.Sprintf("%s:%d: %s", relSlash, lineNo, trimmed))
		if len(out) >= remaining {
			break
		}
	}
	return out
}

func writeScanFile(t testing.TB, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "arquivo.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanFileForQueryMatchesReference(t *testing.T) {
	content := strings.Join([]string{
		"package acme",
		"// TODO: revisar PROJ-123",
		"func ProcessarPedido() error { return nil }",
		"\tconst Saudação = \"OLÁ, MUNDO\"   ",
		"AÇÃO não concluída; ÉPOCA inválida",
		"straße e STRASSE e ΣΊΣΥΦΟΣ e İstanbul e Ǆungla",
		"sinal Kelvin: \u212a e s longo: \u017f e Ⱥ",
		"bytes inválidos: \xff\xfe ação \xc3 fim",
		"linha com \r no meio e ação",
		strings.Repeat("coluna larga ação ", 40),
		"última linha sem quebra AÇÃO",
	}, "\n")
	crlf := strings.ReplaceAll(content, "\n", "\r\n")

	type query struct {
		text          string
		regex         bool
		caseSensitive bool
	}
	queries := []query{
		{"ação", false, false}, {"AÇÃO", false, false}, {"ação", false, true}, {"AÇÃO", false, true},
		{"olá", false, false}, {"todo", false, false}, {"TODO", false, true}, {"proj-123", false, false},
		{"strasse", false, false}, {"straße", false, false}, {"σίσυφος", false, false}, {"istanbul", false, false},
		{"i̇stanbul", false, false}, {"ǆungla", false, false}, {"k e", false, false}, {"\ufffd", false, false},
		{"ⱥ", false, false}, {"inexistente", false, false}, {"e", false, false},
		{`a[çc][ãa]o`, true, false}, {`^func \w+\(`, true, true}, {`É\w+`, true, false}, {`\bproj-\d+`, true, false},
	}
	for _, src := range []string{content, crlf, "", "\n\n", "sem ocorrência\n"} {
		path := writeScanFile(t, src)
		for _, q := range queries {
			for _, remaining := range []int{1, 3, 1000} {
				var re *regexp.Regexp
				needle := q.text
				if q.regex {
					expr := q.text
					if !q.caseSensitive {
						expr = "(?i)" + expr
					}
					re = regexp.MustCompile(expr)
				} else if !q.caseSensitive {
					needle = strings.ToLower(q.text)
				}
				got, err := scanFileForQuery(path, "dir/arquivo.txt", re, needle, q.caseSensitive, remaining)
				if err != nil {
					t.Fatal(err)
				}
				want := scanLinesReference(src, "dir/arquivo.txt", re, needle, q.caseSensitive, remaining)
				if strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Fatalf("consulta %+v (limite %d):\n got  %q\n want %q", q, remaining, got, want)
				}
			}
		}
	}
}

// appendLower tem de produzir exatamente os bytes de strings.ToLower, inclusive
// para UTF-8 inválido e para runas cujo tamanho muda ao trocar de caixa.
func TestAppendLowerEqualsStringsToLower(t *testing.T) {
	fixed := []string{
		"", "abc", "ABC", "MiXeD 123 _-", "AÇÃO", "ÉPOCA", "İstanbul", "ΣΊΣΥΦΟΣ", "ǅ ǈ ǋ", "\u212a\u017fȺȾ",
		"\xff", "A\xffB", "\xc3", "É\xc3", "\xe2\x84", "\ufffd", "A\ufffdB", "\xed\xa0\x80", "\xf4\x90\x80\x80",
		"日本語 ＡＢＣ", "ẞ ß", "Ⅷ ⅷ", "😀 ÀÉÎÕÜ",
	}
	check := func(s string) {
		t.Helper()
		if got, want := string(appendLower(nil, []byte(s))), strings.ToLower(s); got != want {
			t.Fatalf("appendLower(%q) = %q, strings.ToLower = %q", s, got, want)
		}
	}
	for _, s := range fixed {
		check(s)
	}
	rng := rand.New(rand.NewSource(11))
	runes := []rune("aZçÇéÉİıΣσςǅẞßKſȺȾⱥ日😀 \t-_09")
	for i := 0; i < 20_000; i++ {
		var b []byte
		for n := rng.Intn(24); n > 0; n-- {
			switch rng.Intn(10) {
			case 0:
				b = append(b, byte(0x80+rng.Intn(0x80))) // byte solto, UTF-8 inválido
			case 1:
				b = utf8.AppendRune(b, rune(rng.Intn(0x2FFF)))
			default:
				b = utf8.AppendRune(b, runes[rng.Intn(len(runes))])
			}
		}
		check(string(b))
	}
	// O buffer de destino é reaproveitado sem misturar conteúdo.
	buf := appendLower(nil, []byte("PRIMEIRA LINHA LONGA"))
	buf = appendLower(buf[:0], []byte("Éa"))
	if string(buf) != "éa" {
		t.Fatalf("buffer reaproveitado = %q", buf)
	}
}

func searchBenchFile(b *testing.B) string {
	var sb strings.Builder
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&sb, "\tif err := servico.ProcessarPedido(ctx, pedido%d); err != nil { return fmt.Errorf(\"falha: %%w\", err) }\n", i)
		if i%500 == 0 {
			sb.WriteString("// TODO: revisar a regra de arredondamento\n")
		}
	}
	return writeScanFile(b, sb.String())
}

func BenchmarkScanFileForQuery(b *testing.B) {
	path := searchBenchFile(b)
	b.Run("literal-sem-caixa", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, err := scanFileForQuery(path, "a.go", nil, "todo: revisar", false, 100); err != nil || len(got) != 8 {
				b.Fatalf("got %d err %v", len(got), err)
			}
		}
	})
	b.Run("literal-com-caixa", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, err := scanFileForQuery(path, "a.go", nil, "TODO: revisar", true, 100); err != nil || len(got) != 8 {
				b.Fatalf("got %d err %v", len(got), err)
			}
		}
	})
	b.Run("regex", func(b *testing.B) {
		re := regexp.MustCompile(`(?i)todo:\s+revisar`)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got, err := scanFileForQuery(path, "a.go", re, "", false, 100); err != nil || len(got) != 8 {
				b.Fatalf("got %d err %v", len(got), err)
			}
		}
	})
}
