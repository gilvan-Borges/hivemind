package idecore

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

// chunkReader devolve os dados em pedaços de tamanho fixo, simulando leituras
// do PTY que cortam caracteres multibyte ao meio.
type chunkReader struct {
	data []byte
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.size
	if n > len(c.data) {
		n = len(c.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

// Regressão: um caractere UTF-8 partido entre duas leituras era emitido como
// dois fragmentos inválidos (U+FFFD no terminal).
func TestPumpPTYOutputNeverSplitsUTF8(t *testing.T) {
	input := strings.Repeat("ação concluída ✓ 🐝 ┌──┐ ", 200)
	for size := 1; size <= 9; size++ {
		var got bytes.Buffer
		pumpPTYOutput(&chunkReader{data: []byte(input), size: size}, func(chunk []byte) {
			if !utf8.Valid(chunk) {
				t.Fatalf("leituras de %d byte(s): pedaço inválido em UTF-8: %q", size, chunk)
			}
			got.Write(chunk)
		})
		if got.String() != input {
			t.Fatalf("leituras de %d byte(s): saída difere da entrada", size)
		}
	}
}

func TestPumpPTYOutputPassesInvalidAndTruncatedBytes(t *testing.T) {
	// Bytes inválidos não podem ficar retidos; um prefixo truncado no fim do
	// fluxo é entregue como veio, sem perder dados.
	input := []byte{'o', 'k', 0xff, 0xfe, 'x', 0xe2, 0x9c}
	var got bytes.Buffer
	pumpPTYOutput(&chunkReader{data: append([]byte(nil), input...), size: 2}, func(chunk []byte) {
		got.Write(chunk)
	})
	if !bytes.Equal(got.Bytes(), input) {
		t.Fatalf("bytes perdidos: obtive %v, esperava %v", got.Bytes(), input)
	}
}

func TestSplitIncompleteUTF8(t *testing.T) {
	cases := []struct {
		in       string
		complete string
		rest     string
	}{
		{"abc", "abc", ""},
		{"", "", ""},
		{"a\xc3", "a", "\xc3"},                 // 1º byte de "ã"
		{"a\xe2\x9c", "a", "\xe2\x9c"},         // 2 de 3 bytes de "✓"
		{"a\xf0\x9f\x90", "a", "\xf0\x9f\x90"}, // 3 de 4 bytes de "🐝"
		{"a✓", "a✓", ""},
		{"a\x9c", "a\x9c", ""}, // continuação solta: inválido, passa direto
	}
	for _, c := range cases {
		complete, rest := splitIncompleteUTF8([]byte(c.in))
		if string(complete) != c.complete || string(rest) != c.rest {
			t.Errorf("splitIncompleteUTF8(%q) = (%q, %q); esperado (%q, %q)", c.in, complete, rest, c.complete, c.rest)
		}
	}
}

func TestPTYHistoryStaysBoundedAndKeepsTail(t *testing.T) {
	mp := &managedPTY{}
	line := []byte("linha de saída do build ✓\n")
	var all bytes.Buffer
	for i := 0; i < 20000; i++ {
		mp.appendHistory(line)
		all.Write(line)
		if len(mp.history) > 2*ptyMaxHistory+len(line) {
			t.Fatalf("histórico cresceu além do teto: %d bytes", len(mp.history))
		}
	}
	snap := mp.snapshot()
	if len(snap) > ptyMaxHistory {
		t.Fatalf("snapshot com %d bytes; teto é %d", len(snap), ptyMaxHistory)
	}
	if !utf8.ValidString(snap) {
		t.Fatal("snapshot começou no meio de um caractere")
	}
	if !strings.HasSuffix(all.String(), snap) {
		t.Fatal("snapshot não é o final da saída")
	}
}

// Com o histórico cheio, cada leitura alocava e copiava 32 KiB.
func TestPTYAppendHistoryDoesNotAllocatePerChunk(t *testing.T) {
	mp := &managedPTY{}
	chunk := bytes.Repeat([]byte("x"), 512)
	for i := 0; i < 1000; i++ { // enche e estabiliza a capacidade.
		mp.appendHistory(chunk)
	}
	allocs := testing.AllocsPerRun(2000, func() { mp.appendHistory(chunk) })
	if allocs > 0.01 {
		t.Fatalf("appendHistory aloca %.2f vez(es) por pedaço com o histórico cheio; esperado ~0", allocs)
	}
}
