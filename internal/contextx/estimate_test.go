package contextx

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// estimateArgsBytesReference é a implementação anterior, que montava o texto
// inteiro só para medir o tamanho. Fica aqui como oráculo.
func estimateArgsBytesReference(args map[string]any) int {
	if len(args) == 0 {
		return 0
	}
	var b strings.Builder
	appendArgValueReference(&b, args)
	return b.Len()
}

func appendArgValueReference(b *strings.Builder, v any) {
	switch t := v.(type) {
	case string:
		b.WriteString(t)
	case map[string]any:
		for k, val := range t {
			b.WriteString(k)
			b.WriteByte(':')
			appendArgValueReference(b, val)
		}
	case []any:
		for _, val := range t {
			appendArgValueReference(b, val)
		}
	default:
		if v != nil {
			fmt.Fprintf(b, "%v", v)
		}
	}
}

func TestEstimateArgsBytesMatchesReference(t *testing.T) {
	type custom struct {
		A int
		B string
	}
	type alias string
	var nilPtr *custom
	var nilMap map[string]any
	var nilSlice []any
	values := []any{
		nil, "", "texto", "ação ✓", true, false,
		0, 1, -1, 123456789, math.MaxInt, math.MinInt,
		int64(math.MaxInt64), int64(math.MinInt64), int32(-7), uint8(200), uint64(math.MaxUint64),
		0.0, math.Copysign(0, -1), 1.0, -1.0, 3.5, -0.001, 1e-7, 100000.0, 1e6, 999999999999999.0, 1e15, -1e15,
		1e20, 1e21, 1e22, 1.5e300, math.NaN(), math.Inf(1), math.Inf(-1), float32(1.25),
		json.Number("12.50"), json.RawMessage(`{"a":1}`), []byte("abc"), alias("apelido"),
		custom{1, "x"}, &custom{2, "y"}, nilPtr, nilMap, nilSlice, fmt.Errorf("falha"),
		[]string{"a", "b c"}, map[string]string{"k": "v"}, []map[string]any{{"n": 1.0}},
		[]any{}, map[string]any{}, []any{"a", nil, 2.0, []any{true, map[string]any{"z": -3.0}}},
		map[string]any{"": "vazio", "path": "a/b.go", "lista": []any{1.0, "dois", map[string]any{"três": 3.25}}},
	}
	all := map[string]any{}
	for i, v := range values {
		args := map[string]any{"campo": v, "aninhado": map[string]any{"x": []any{v, v}}}
		if got, want := estimateArgsBytes(args), estimateArgsBytesReference(args); got != want {
			t.Errorf("valor %d (%T %v): %d bytes, referência %d", i, v, v, got, want)
		}
		all[fmt.Sprintf("k%d", i)] = v
	}
	for _, args := range []map[string]any{nil, {}, all} {
		if got, want := estimateArgsBytes(args), estimateArgsBytesReference(args); got != want {
			t.Errorf("%d bytes, referência %d", got, want)
		}
	}
}

func estimateBenchRequest() *model.LLMRequest {
	req := &model.LLMRequest{}
	payload := strings.Repeat("x", 8*1024)
	for i := 0; i < 200; i++ {
		req.Contents = append(req.Contents,
			&genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "c", Name: "read_file", Args: map[string]any{"path": "a/b/c.go", "start_line": 1.0}}}}},
			&genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "c", Name: "read_file", Response: map[string]any{"output": payload}}}}},
		)
	}
	return req
}

// Medir o histórico não pode copiá-lo.
func TestEstimateRequestTokensDoesNotAllocate(t *testing.T) {
	req := estimateBenchRequest()
	if n := testing.AllocsPerRun(20, func() { _ = EstimateRequestTokens(req) }); n > 1 {
		t.Fatalf("EstimateRequestTokens faz %.0f alocações por chamada", n)
	}
}

func BenchmarkEstimateRequestTokens(b *testing.B) {
	req := estimateBenchRequest()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = EstimateRequestTokens(req)
	}
}

func BenchmarkEstimateArgsBytesReference(b *testing.B) {
	req := estimateBenchRequest()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if p.FunctionCall != nil {
					_ = estimateArgsBytesReference(p.FunctionCall.Args)
				}
				if p.FunctionResponse != nil {
					_ = estimateArgsBytesReference(p.FunctionResponse.Response)
				}
			}
		}
	}
}
