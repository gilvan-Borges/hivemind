package diffscan

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Os textos vão para o dossiê do PR: nada de UTF-8 codificado duas vezes.
func TestMessagesAreNotDoubleEncoded(t *testing.T) {
	rep := AnalyzePRFiles([]FilePatchInput{{
		Filename: "internal/api/handler.go",
		Status:   "modified",
		Patch:    "@@ -1,1 +1,2 @@\n ok()\n+\tpanic(\"boom\")\n",
	}})
	texts := []string{rep.FormatDossierSection(), Report{}.FormatDossierSection()}
	for _, r := range rules {
		texts = append(texts, r.message, r.suggestion)
	}
	for _, s := range texts {
		if i := strings.IndexAny(s, "ÃÂâ\u00ad\ufeff"); i >= 0 {
			t.Errorf("texto com mojibake: %q", s)
		}
	}
	if !strings.Contains(texts[0], "Pré-Análise Determinística") || !strings.Contains(texts[0], "código de produção") {
		t.Errorf("dossiê inesperado:\n%s", texts[0])
	}
}

func TestSnippetTruncationKeepsRunesWhole(t *testing.T) {
	// O byte 120 cai no meio de um "ç".
	line := `panic("` + strings.Repeat("ç", 90) + `")`
	rep := AnalyzePRFiles([]FilePatchInput{{
		Filename: "internal/api/handler.go",
		Status:   "modified",
		Patch:    "@@ -1,1 +1,2 @@\n ok()\n+" + line + "\n",
	}})
	if len(rep.Findings) != 1 {
		t.Fatalf("achados = %+v", rep.Findings)
	}
	snip := rep.Findings[0].Snippet
	if !utf8.ValidString(snip) || !strings.HasSuffix(snip, "ç…") || len(snip) > 120+len("…") {
		t.Fatalf("trecho cortado no meio da runa: %q", snip)
	}
}
