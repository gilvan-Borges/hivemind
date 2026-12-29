// Package contextx provides the single token-aware, non-destructive in-turn
// context compaction shared by the orchestrator and the resident
// (Spec 02 §3.3: unified context_guard.go + resident/prompt.go).
//
// Compaction is a read-projection applied to the LLMRequest right before it is
// sent: Content/Part/FunctionResponse structs are cloned, never mutated in
// place, so sessionx history on disk stays byte-identical (raw transcript is
// the source of truth; a compacted view never overwrites it).
package contextx

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/gilvan-Borges/HiveMind/internal/strx"
)

const (
	// DefaultContextWindow is the conservative window used when the routed
	// model is unknown to the catalog.
	DefaultContextWindow = 128_000

	// MicroThresholdPct of the context window above which older large tool
	// outputs are micro-compacted (Spec 02: 55%).
	MicroThresholdPct = 0.55

	// MicroAbsoluteTokens caps how many tokens may accumulate in huge-window
	// models (e.g. 1M context) before older tool outputs are micro-compacted.
	MicroAbsoluteTokens = 80_000

	// SummaryThresholdPct of the context window above which the aggressive
	// structural cut kicks in (Spec 02: 75%).
	SummaryThresholdPct = 0.75

	defaultKeepToolResults  = 8
	microCompactThreshold   = 600 // bytes; payloads at or below this stay verbatim
	summaryCompactThreshold = 300 // bytes for the aggressive pass
	microPreviewBytes       = 420
	summaryPreviewBytes     = 240
)

// compactableInTurnTools lists read/search/diff tools whose old outputs are
// safe to replace with a compact preview + conclusion note.
var compactableInTurnTools = map[string]bool{
	"read_file":       true,
	"read_skill":      true,
	"list_dir":        true,
	"search_text":     true,
	"find_files":      true,
	"github_pr_diff":  true,
	"github_pr_files": true,
	"git_diff":        true,
	"git_status":      true,
	"run_shell":       true,
}

// neverCompactInTurnTools keeps governance-critical outputs verbatim.
var neverCompactInTurnTools = map[string]bool{
	"github_get_pr":      true,
	"github_ci_status":   true,
	"delegate_to_squad":  true,
	"qa_approve":         true,
	"qa_request_changes": true,
	"sdd_docs_ready":     true,
	// The enable flow is the audit trail of which MCP server the user
	// approved for this task; a preview would hide that record.
	"mcp_enable_server": true,
}

// compactableToolName reports whether one older FunctionResponse payload may
// be replaced by a compact preview. Besides the fixed read/search/diff set,
// every MCP tool response qualifies because remote payloads are re-fetchable.
func compactableToolName(name string) bool {
	return compactableInTurnTools[name] || strings.HasPrefix(name, "mcp_")
}

// Stats reports what one compaction pass saved and where the request stood,
// so the orchestrator can emit usage events (compacted payloads / tokens
// saved / window occupancy).
type Stats struct {
	// Compacted is how many payloads were replaced with compact previews.
	Compacted int
	// BytesSaved is how many request bytes the pass removed.
	BytesSaved int
	// TokensSaved is the conservative token estimate of BytesSaved using
	// the same bytes/4 heuristic as EstimateRequestTokens.
	TokensSaved int
	// ContextTokens is the estimated request size (tokens) BEFORE the pass ran.
	ContextTokens int
	// ContextWindow is the resolved model window used for the decision.
	ContextWindow int
}

// UsagePercent returns ContextTokens as a whole percentage of ContextWindow
// (0 when either side is unknown). Capped at 999 to stay honest yet compact.
func (s Stats) UsagePercent() int {
	if s.ContextTokens <= 0 || s.ContextWindow <= 0 {
		return 0
	}
	pct := s.ContextTokens * 100 / s.ContextWindow
	if pct > 999 {
		pct = 999
	}
	return pct
}

// Budget controls one compaction pass.
type Budget struct {
	// ContextWindow is the model's token window. Zero falls back to
	// DefaultContextWindow (unless ContextWindowFn returns > 0).
	ContextWindow int
	// ContextWindowFn optionally resolves the active model's token window
	// dynamically per call (e.g. after Jev routing or mid-run failover).
	ContextWindowFn func() int
	// KeepRecent is the minimum number of recent tool results kept verbatim.
	// Zero falls back to defaultKeepToolResults.
	KeepRecent int
	// OnCompact, when set, receives one Stats per pass that actually trimmed
	// payloads. No-op passes stay silent to avoid event spam.
	OnCompact func(Stats)
	// MaxToolEntryBytes optionally caps individual older (non-latest-turn) tool
	// outputs via head-and-tail truncation even before the global 55% compaction
	// threshold fires (Codex subagent_default_context_limits pattern). Zero disables
	// the proactive per-entry cap.
	MaxToolEntryBytes int
	// Summarizer optionally distills the payloads replaced by the aggressive
	// structural cut (>= SummaryThresholdPct) into a running summary via a cheap
	// auxiliary model call. nil keeps the deterministic-only behavior.
	Summarizer Summarizer
	// SummaryState tracks the running summary and its cooldown ladder for one
	// agent run. Required with Summarizer (nil disables the summary tier).
	SummaryState *SummaryState
}

func (b Budget) window() int {
	if b.ContextWindowFn != nil {
		if w := b.ContextWindowFn(); w > 0 {
			return w
		}
	}
	if b.ContextWindow > 0 {
		return b.ContextWindow
	}
	return DefaultContextWindow
}

func (b Budget) keepRecent() int {
	if b.KeepRecent > 0 {
		return b.KeepRecent
	}
	return defaultKeepToolResults
}

// EstimateRequestTokens returns a fast conservative token estimate for req:
// visible text, serialized function arguments, and the system instruction,
// divided by 4 bytes/token (the canonical ASCII-ish approximation).
func EstimateRequestTokens(req *model.LLMRequest) int {
	if req == nil {
		return 0
	}
	totalBytes := 0
	if req.Config != nil && req.Config.SystemInstruction != nil {
		for _, p := range req.Config.SystemInstruction.Parts {
			if p != nil {
				totalBytes += len(p.Text)
			}
		}
	}
	if req.Config != nil {
		for _, tl := range req.Config.Tools {
			if tl == nil {
				continue
			}
			for _, decl := range tl.FunctionDeclarations {
				if decl == nil {
					continue
				}
				totalBytes += len(decl.Name) + len(decl.Description)
			}
		}
	}
	for _, c := range req.Contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			totalBytes += len(p.Text)
			if p.FunctionCall != nil {
				totalBytes += estimateArgsBytes(p.FunctionCall.Args)
			}
			if p.FunctionResponse != nil {
				totalBytes += estimateArgsBytes(p.FunctionResponse.Response)
			}
			if p.InlineData != nil {
				// Images are charged per tile by most providers; one
				// conservative tile is the honest floor.
				totalBytes += 1024
			}
		}
	}
	if totalBytes <= 0 {
		return 0
	}
	return (totalBytes + 3) / 4
}

// estimateArgsBytes returns the size of args rendered as "key:value" text. It
// only sums lengths: it runs several times per model call over the whole
// history, so building the text just to measure it was a real cost.
func estimateArgsBytes(args map[string]any) int {
	if len(args) == 0 {
		return 0
	}
	return argValueBytes(args)
}

func argValueBytes(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case string:
		return len(t)
	case map[string]any:
		n := 0
		for k, val := range t {
			n += len(k) + 1 + argValueBytes(val)
		}
		return n
	case []any:
		n := 0
		for _, val := range t {
			n += argValueBytes(val)
		}
		return n
	case bool:
		if t {
			return len("true")
		}
		return len("false")
	case int:
		return intBytes(int64(t))
	case int64:
		return intBytes(t)
	case float64:
		// JSON numbers arrive as float64. %v prints whole numbers below 1e6
		// without an exponent; anything else takes the generic path.
		if t == math.Trunc(t) && math.Abs(t) < 1e6 && (t != 0 || !math.Signbit(t)) {
			return intBytes(int64(t))
		}
	}
	var n byteCounter
	_, _ = fmt.Fprintf(&n, "%v", v)
	return int(n)
}

func intBytes(n int64) int {
	var buf [20]byte
	return len(strconv.AppendInt(buf[:0], n, 10))
}

// byteCounter is an io.Writer that keeps only the number of bytes written.
type byteCounter int

func (c *byteCounter) Write(p []byte) (int, error) {
	*c += byteCounter(len(p))
	return len(p), nil
}

// NewCompactionCallback returns an ADK BeforeModelCallback that trims older,
// large read/search/diff tool outputs inside the active turn without mutating
// the persisted session history. The pass only runs once the request is over
// MicroThresholdPct of the model window (token-aware, Spec 02 §3.3), and
// escalates to the aggressive cut at SummaryThresholdPct.
func NewCompactionCallback(b Budget) llmagent.BeforeModelCallback {
	return func(actx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
		ctx := context.Background()
		if actx != nil {
			ctx = actx
		}
		contextTokens := EstimateRequestTokens(req)
		compacted, bytesSaved, summary := compactRequestContext(ctx, req, b)
		if compacted > 0 && b.OnCompact != nil {
			b.OnCompact(Stats{
				Compacted:     compacted,
				BytesSaved:    bytesSaved,
				TokensSaved:   (bytesSaved + 3) / 4,
				ContextTokens: contextTokens,
				ContextWindow: b.window(),
			})
		}
		if summary {
			injectSummary(req, b.SummaryState)
		}
		return nil, nil
	}
}

// ContextUsageRatio returns the estimated fraction (0.0..1.0+) of the model's
// context window currently occupied by req.
func ContextUsageRatio(req *model.LLMRequest, b Budget) float64 {
	if req == nil || len(req.Contents) == 0 {
		return 0
	}
	window := b.window()
	if window <= 0 {
		return 0
	}
	est := EstimateRequestTokens(req)
	if est <= 0 {
		return 0
	}
	return float64(est) / float64(window)
}

// ContextWindowGuidance returns a concise <context_window_guidance> block when
// req exceeds MicroThresholdPct (55%) of the active model window, helping the
// agent conserve tokens and wrap up cleanly without mutating SystemInstruction/Tools.
func ContextWindowGuidance(req *model.LLMRequest, b Budget) string {
	ratio := ContextUsageRatio(req, b)
	if ratio < MicroThresholdPct {
		return ""
	}
	pct := int(ratio * 100)
	if pct > 99 {
		pct = 99
	}
	if ratio >= SummaryThresholdPct {
		return fmt.Sprintf("<context_window_guidance>\nUso estimado da janela de contexto: ~%d%% (alto). NÃO faça novas leituras exploratórias redundantes — finalize as edições essenciais e entregue o resumo agora.\n</context_window_guidance>", pct)
	}
	return fmt.Sprintf("<context_window_guidance>\nUso estimado da janela de contexto: ~%d%%. Evite releituras de arquivos já vistos, prefira trechos pontuais e conclua a fatia com economia de tokens.\n</context_window_guidance>", pct)
}

// CompactRequest applies one non-destructive compaction pass over req and
// reports how many payloads were compacted and how many bytes were saved.
func CompactRequest(req *model.LLMRequest, b Budget) (compactedCount, bytesSaved int) {
	compacted, saved, _ := compactRequestContext(context.Background(), req, b)
	return compacted, saved
}

// compactRequestContext is the ctx-aware pass: when the summary tier fires it
// also distills the replaced payloads (third return true when a running
// summary exists and should ride the tail reminder).
func compactRequestContext(ctx context.Context, req *model.LLMRequest, b Budget) (compactedCount, bytesSaved int, summary bool) {
	if req == nil || len(req.Contents) == 0 {
		return 0, 0, false
	}
	pruned, prunedSaved := pruneBrowserHistory(req)
	window := b.window()
	est := EstimateRequestTokens(req)
	if est <= 0 {
		return pruned, prunedSaved, false
	}
	ratio := float64(est) / float64(window)
	microTriggered := ratio >= MicroThresholdPct || (window > 250_000 && est >= MicroAbsoluteTokens)
	if !microTriggered {
		// Even below the micro trigger, enforce proactive per-entry head-and-tail caps for
		// older oversized tool outputs when MaxToolEntryBytes is configured
		// (subagent_default_context_limits).
		if b.MaxToolEntryBytes > 0 {
			c, s := capOversizedOlderToolOutputs(req, b.MaxToolEntryBytes)
			return pruned + c, prunedSaved + s, false
		}
		return pruned, prunedSaved, false
	}

	keepRecent := b.keepRecent()
	compactThreshold := microCompactThreshold
	previewBytes := microPreviewBytes
	summaryTier := ratio >= SummaryThresholdPct
	if summaryTier {
		// Structural cut: keep only the 2 most recent tool results verbatim
		// and squeeze harder (Spec 02: 75% summary tier).
		if keepRecent > 2 {
			keepRecent = 2
		}
		compactThreshold = summaryCompactThreshold
		previewBytes = summaryPreviewBytes
	}
	compacted, saved, entries := compactLLMRequestInTurn(req, keepRecent, compactThreshold, previewBytes)
	if summaryTier {
		// Distill what the structural cut is hiding from the model; the
		// deterministic projection stays authoritative and the state ladder
		// keeps a broken summarizer from becoming a per-call tax.
		summarizePending(ctx, b, b.SummaryState, entries, time.Now())
		return pruned + compacted, prunedSaved + saved, b.SummaryState.current() != ""
	}
	return pruned + compacted, prunedSaved + saved, false
}

// capOversizedOlderToolOutputs applies head-and-tail truncation to older (non-latest-turn)
// FunctionResponse entries exceeding maxEntryBytes, preserving both leading headers and
// trailing error/test summaries while keeping subagent input tokens lean.
func capOversizedOlderToolOutputs(req *model.LLMRequest, maxEntryBytes int) (compactedCount, bytesSaved int) {
	if req == nil || maxEntryBytes <= 0 {
		return 0, 0
	}
	lastCallContentIdx := -1
	lastRespContentIdx := -1
	for ci, content := range req.Contents {
		if content == nil {
			continue
		}
		for _, part := range content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				lastCallContentIdx = ci
			}
			if part.FunctionResponse != nil {
				lastRespContentIdx = ci
			}
		}
	}
	clonedSlice := false
	for ci, origContent := range req.Contents {
		if origContent == nil {
			continue
		}
		// Never truncate the latest tool-response turn so the model sees fresh outputs in full.
		if ci == lastRespContentIdx || (lastCallContentIdx >= 0 && ci > lastCallContentIdx) {
			continue
		}
		var newParts []*genai.Part
		contentChanged := false
		for pi, origPart := range origContent.Parts {
			if origPart != nil && origPart.FunctionResponse != nil {
				fr := origPart.FunctionResponse
				name := strings.ToLower(strings.TrimSpace(fr.Name))
				if !neverCompactInTurnTools[name] && compactableToolName(name) {
					if rawText, ok := fr.Response["text"].(string); ok && len(rawText) > maxEntryBytes {
						trimmed := truncateHeadTailTokenAware(rawText, maxEntryBytes)
						if len(trimmed) < len(rawText) {
							if !contentChanged {
								newParts = make([]*genai.Part, 0, len(origContent.Parts))
								newParts = append(newParts, origContent.Parts[:pi]...)
								contentChanged = true
							}
							partCopy := *origPart
							frCopy := *fr
							respCopy := make(map[string]any, len(fr.Response))
							for k, v := range fr.Response {
								respCopy[k] = v
							}
							respCopy["text"] = trimmed
							frCopy.Response = respCopy
							partCopy.FunctionResponse = &frCopy
							newParts = append(newParts, &partCopy)
							compactedCount++
							bytesSaved += len(rawText) - len(trimmed)
							continue
						}
					}
				}
			}
			if contentChanged {
				newParts = append(newParts, origPart)
			}
		}
		if contentChanged {
			if !clonedSlice {
				next := make([]*genai.Content, len(req.Contents))
				copy(next, req.Contents)
				req.Contents = next
				clonedSlice = true
			}
			contentCopy := *origContent
			contentCopy.Parts = newParts
			req.Contents[ci] = &contentCopy
		}
	}
	return compactedCount, bytesSaved
}

func truncateHeadTailTokenAware(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) <= maxBytes || maxBytes < 64 {
		return trimmed
	}
	headBytes := (maxBytes * 45) / 100
	tailBytes := (maxBytes * 45) / 100
	omittedBytes := len(trimmed) - (headBytes + tailBytes)
	if omittedBytes <= 40 {
		return trimmed
	}
	approxTokens := (omittedBytes + 3) / 4
	head := strx.TruncateBytes(trimmed, headBytes, "")
	tailRaw := trimmed[len(trimmed)-tailBytes:]
	// Advance tailRaw to a valid UTF-8 rune boundary if needed.
	for len(tailRaw) > 0 && (tailRaw[0]&0xC0) == 0x80 {
		tailRaw = tailRaw[1:]
	}
	return fmt.Sprintf("%s\n<truncated omitted_approx_tokens=\"%d\" />\n%s", head, approxTokens, tailRaw)
}

type toolRespLoc struct {
	contentIdx int
	partIdx    int
}

// compactLLMRequestInTurn replaces older, large FunctionResponse payloads in
// req.Contents with compact previews + metadata notes, cloning only the
// modified Content/Part/FunctionResponse structs so the underlying session
// history is untouched. The original bytes of every replaced payload are
// returned so the summary tier can distill them before they leave the view.
func compactLLMRequestInTurn(req *model.LLMRequest, keepRecent, compactThreshold, previewBytes int) (compactedCount int, bytesSaved int, entries []CompactedEntry) {
	callTargets := make(map[string]string)
	var responses []toolRespLoc
	var calls []toolRespLoc
	lastRespContentIdx := -1
	lastCallContentIdx := -1
	for ci, content := range req.Contents {
		if content == nil {
			continue
		}
		for pi, part := range content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				if part.FunctionCall.ID != "" {
					callTargets[part.FunctionCall.ID] = formatCompactTarget(part.FunctionCall.Name, part.FunctionCall.Args)
				}
				calls = append(calls, toolRespLoc{contentIdx: ci, partIdx: pi})
				lastCallContentIdx = ci
			}
			if part.FunctionResponse != nil {
				responses = append(responses, toolRespLoc{contentIdx: ci, partIdx: pi})
				lastRespContentIdx = ci
			}
		}
	}
	if len(responses) <= keepRecent && len(calls) <= keepRecent {
		return 0, 0, nil
	}

	toCompactResp := make(map[int]map[int]bool)
	if len(responses) > keepRecent {
		cutoff := len(responses) - keepRecent
		for _, loc := range responses[:cutoff] {
			// NEVER compact any response from the latest tool-response turn
			// (whether grouped in lastRespContentIdx or split across Contents
			// after lastCallContentIdx): a parallel batch of 7-10 tool calls
			// must be seen in full by the model on the very next turn, or it
			// enters a re-read loop.
			if loc.contentIdx == lastRespContentIdx || (lastCallContentIdx >= 0 && loc.contentIdx > lastCallContentIdx) {
				continue
			}
			if toCompactResp[loc.contentIdx] == nil {
				toCompactResp[loc.contentIdx] = make(map[int]bool)
			}
			toCompactResp[loc.contentIdx][loc.partIdx] = true
		}
	}
	toCompactCall := make(map[int]map[int]bool)
	if len(calls) > keepRecent {
		cutoff := len(calls) - keepRecent
		for _, loc := range calls[:cutoff] {
			if loc.contentIdx == lastCallContentIdx {
				continue
			}
			if toCompactCall[loc.contentIdx] == nil {
				toCompactCall[loc.contentIdx] = make(map[int]bool)
			}
			toCompactCall[loc.contentIdx][loc.partIdx] = true
		}
	}

	affectedContents := make(map[int]bool, len(toCompactResp)+len(toCompactCall))
	for ci := range toCompactResp {
		affectedContents[ci] = true
	}
	for ci := range toCompactCall {
		affectedContents[ci] = true
	}

	clonedSlice := false
	for ci := range affectedContents {
		origContent := req.Contents[ci]
		if origContent == nil {
			continue
		}
		respSet := toCompactResp[ci]
		callSet := toCompactCall[ci]
		var newParts []*genai.Part
		contentChanged := false

		for pi, origPart := range origContent.Parts {
			if origPart == nil {
				if contentChanged {
					newParts = append(newParts, origPart)
				}
				continue
			}
			if respSet[pi] && origPart.FunctionResponse != nil {
				fr := origPart.FunctionResponse
				newResp, saved, ok := compactFunctionResponseMap(fr, callTargets[fr.ID], compactThreshold, previewBytes)
				if ok {
					if !contentChanged {
						newParts = make([]*genai.Part, 0, len(origContent.Parts))
						newParts = append(newParts, origContent.Parts[:pi]...)
						contentChanged = true
					}
					// Keep the original bytes for the summary tier before the
					// preview replaces them in the projection. Fall back to a
					// stable position key when FunctionResponse.ID is empty so
					// SummaryState still marks the payload as covered.
					if raw, rawOK := fr.Response["text"].(string); rawOK && raw != "" {
						entryID := fr.ID
						if entryID == "" {
							entryID = fmt.Sprintf("%s#%d:%d", fr.Name, ci, pi)
						}
						entries = append(entries, CompactedEntry{
							ID:    entryID,
							Tool:  strings.ToLower(strings.TrimSpace(fr.Name)),
							Label: callTargets[fr.ID],
							Text:  capEntryText(raw),
						})
					}
					partCopy := *origPart
					frCopy := *fr
					frCopy.Response = newResp
					partCopy.FunctionResponse = &frCopy
					newParts = append(newParts, &partCopy)
					compactedCount++
					bytesSaved += saved
					continue
				}
			}
			if callSet[pi] && origPart.FunctionCall != nil {
				fc := origPart.FunctionCall
				newArgs, saved, ok := compactFunctionCallArgs(fc, compactThreshold)
				if ok {
					if !contentChanged {
						newParts = make([]*genai.Part, 0, len(origContent.Parts))
						newParts = append(newParts, origContent.Parts[:pi]...)
						contentChanged = true
					}
					partCopy := *origPart
					fcCopy := *fc
					fcCopy.Args = newArgs
					partCopy.FunctionCall = &fcCopy
					newParts = append(newParts, &partCopy)
					compactedCount++
					bytesSaved += saved
					continue
				}
			}
			if contentChanged {
				newParts = append(newParts, origPart)
			}
		}

		if contentChanged {
			if !clonedSlice {
				next := make([]*genai.Content, len(req.Contents))
				copy(next, req.Contents)
				req.Contents = next
				clonedSlice = true
			}
			contentCopy := *origContent
			contentCopy.Parts = newParts
			req.Contents[ci] = &contentCopy
		}
	}

	return compactedCount, bytesSaved, entries
}

func compactFunctionCallArgs(fc *genai.FunctionCall, compactThreshold int) (map[string]any, int, bool) {
	if fc == nil || len(fc.Args) == 0 {
		return nil, 0, false
	}
	var fields []string
	switch strings.ToLower(strings.TrimSpace(fc.Name)) {
	case "write_file", "write_doc":
		fields = []string{"content"}
	case "edit_file":
		fields = []string{"old_text", "new_text"}
	default:
		return nil, 0, false
	}
	var cloned map[string]any
	saved := 0
	for _, field := range fields {
		raw, ok := fc.Args[field].(string)
		if !ok || len(raw) <= compactThreshold {
			continue
		}
		note := fmt.Sprintf("[argumento %s de %s compactado: %s já aplicado no arquivo]", field, fc.Name, formatCompactSize(len(raw)))
		if len(note) >= len(raw) {
			continue
		}
		if cloned == nil {
			cloned = make(map[string]any, len(fc.Args))
			for k, v := range fc.Args {
				cloned[k] = v
			}
		}
		cloned[field] = note
		saved += len(raw) - len(note)
	}
	if cloned == nil {
		return nil, 0, false
	}
	return cloned, saved, true
}

func compactFunctionResponseMap(fr *genai.FunctionResponse, callTarget string, compactThreshold, previewBytes int) (map[string]any, int, bool) {
	if fr == nil || len(fr.Response) == 0 {
		return nil, 0, false
	}
	name := strings.ToLower(strings.TrimSpace(fr.Name))
	if neverCompactInTurnTools[name] || !compactableToolName(name) {
		return nil, 0, false
	}
	// Never compact error responses so the model can still diagnose failures.
	if errVal, hasErr := fr.Response["error"]; hasErr && strings.TrimSpace(fmt.Sprint(errVal)) != "" {
		return nil, 0, false
	}

	label := callTarget
	if label == "" {
		label = name
	}

	if rawText, ok := fr.Response["text"].(string); ok {
		if len(rawText) <= compactThreshold {
			return nil, 0, false
		}
		compacted := buildCompactNotice(name, label, rawText, previewBytes)
		if len(compacted) >= len(rawText) {
			return nil, 0, false
		}
		cloned := make(map[string]any, len(fr.Response))
		for k, v := range fr.Response {
			cloned[k] = v
		}
		cloned["text"] = compacted
		return cloned, len(rawText) - len(compacted), true
	}

	if entriesRaw, ok := fr.Response["entries"]; ok && entriesRaw != nil {
		serialized := fmt.Sprint(entriesRaw)
		if len(serialized) <= compactThreshold {
			return nil, 0, false
		}
		compacted := buildCompactNotice(name, label, serialized, previewBytes)
		if len(compacted) >= len(serialized) {
			return nil, 0, false
		}
		cloned := make(map[string]any, len(fr.Response))
		for k, v := range fr.Response {
			cloned[k] = v
		}
		cloned["entries"] = []string{compacted}
		return cloned, len(serialized) - len(compacted), true
	}

	return nil, 0, false
}

func buildCompactNotice(toolName, label, raw string, previewBytes int) string {
	lines := strings.Count(raw, "\n") + 1
	sizeLabel := formatCompactSize(len(raw))
	preview := truncateHeadTailTokenAware(raw, previewBytes)
	hint := "NÃO releia sem necessidade; use as conclusões já obtidas"
	if toolName == "read_file" {
		hint = "já lido neste turno; NÃO releia o mesmo trecho — avance na tarefa ou leia outra faixa start_line/end_line só se realmente faltar um detalhe"
	} else if toolName == "github_pr_diff" {
		hint = "diff já lido em turno anterior; NÃO chame github_pr_diff novamente para o mesmo arquivo — use as informações já analisadas"
	}
	return fmt.Sprintf("%s\n[saída anterior de %s compactada: %d linhas / %s — %s]", preview, label, lines, sizeLabel, hint)
}

func formatCompactSize(bytesLen int) string {
	if bytesLen < 1024 {
		return fmt.Sprintf("%d B", bytesLen)
	}
	return fmt.Sprintf("%.1f KiB", float64(bytesLen)/1024.0)
}

func formatCompactTarget(name string, args map[string]any) string {
	if len(args) == 0 {
		return name
	}
	detail := summarizeToolArgs(name, args)
	if detail == "" {
		return name
	}
	return fmt.Sprintf("%s(%q)", name, detail)
}

// summarizeToolArgs renders a one-line label of the most relevant call argument
// so the compact notice can point back to the exact file/query/PR it replaces.
func summarizeToolArgs(name string, args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	switch name {
	case "read_file":
		if p, ok := args["path"]; ok && p != nil {
			s := strings.TrimSpace(fmt.Sprint(p))
			if s != "" && s != "<nil>" {
				start := parseIntArg(args["start_line"])
				end := parseIntArg(args["end_line"])
				if start > 0 && end > 0 {
					s = fmt.Sprintf("%s:%d-%d", s, start, end)
				} else if start > 0 {
					s = fmt.Sprintf("%s:%d", s, start)
				}
				return strx.TruncateRunes(strings.ReplaceAll(s, "\n", " "), 120, "…")
			}
		}
	case "search_text":
		q := strings.TrimSpace(fmt.Sprint(args["query"]))
		if q != "" && q != "<nil>" {
			if g := strings.TrimSpace(fmt.Sprint(args["glob"])); g != "" && g != "<nil>" {
				q += " (" + g + ")"
			} else if p := strings.TrimSpace(fmt.Sprint(args["path"])); p != "" && p != "<nil>" {
				q += " em " + p
			}
			return strx.TruncateRunes(strings.ReplaceAll(q, "\n", " "), 120, "…")
		}
	case "find_files":
		pat := strings.TrimSpace(fmt.Sprint(args["pattern"]))
		if pat != "" && pat != "<nil>" {
			if p := strings.TrimSpace(fmt.Sprint(args["path"])); p != "" && p != "<nil>" {
				pat += " em " + p
			}
			return strx.TruncateRunes(strings.ReplaceAll(pat, "\n", " "), 120, "…")
		}
	}
	if strings.HasPrefix(name, "github_") {
		if num, ok := args["number"]; ok && num != nil {
			n := strings.TrimSpace(fmt.Sprint(num))
			if n != "" && n != "<nil>" {
				if f, ok := args["file"]; ok && f != nil && strings.TrimSpace(fmt.Sprint(f)) != "" {
					return strx.TruncateRunes(fmt.Sprintf("#%s · %s", n, strings.TrimSpace(fmt.Sprint(f))), 120, "…")
				}
				return "#" + n
			}
		}
	}
	for _, key := range []string{"path", "query", "pattern", "command", "message", "title", "number", "key", "jql", "ref", "note", "notes"} {
		if v, ok := args[key]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return strx.TruncateRunes(strings.ReplaceAll(s, "\n", " "), 120, "…")
			}
		}
	}
	return ""
}

const browserHistoryStub = "navegador: saída antiga omitida; use read_page para o estado atual"

func browserHeavyOutput(name string, args map[string]any) bool {
	tool := strings.ToLower(strings.TrimSpace(name))
	if tool == "mcp_call" {
		if args == nil {
			return false
		}
		server, _ := args["server"].(string)
		if !strings.EqualFold(strings.TrimSpace(server), "hivemind-browser") {
			return false
		}
		if named, _ := args["tool"].(string); strings.TrimSpace(named) != "" {
			tool = strings.ToLower(named)
		}
	}
	for _, key := range []string{"read_page", "get_page_text", "get_dom", "screenshot", "console_read", "network_read", "javascript_exec", "computed_styles"} {
		if strings.Contains(tool, key) {
			return true
		}
	}
	return false
}

// pruneBrowserHistory troca saídas antigas do navegador por uma linha. A
// última fica inteira: é o estado atual da página. Vale abaixo do limiar de
// 55% porque uma árvore de acessibilidade repetida enche a janela sozinha.
func pruneBrowserHistory(req *model.LLMRequest) (compactedCount, bytesSaved int) {
	if req == nil {
		return 0, 0
	}
	type loc struct{ ci, pi int }
	callArgs := map[string]map[string]any{}
	var heavy []loc
	for ci, content := range req.Contents {
		if content == nil {
			continue
		}
		for pi, part := range content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil && part.FunctionCall.ID != "" {
				callArgs[part.FunctionCall.ID] = part.FunctionCall.Args
			}
			if part.FunctionResponse == nil {
				continue
			}
			if browserHeavyOutput(part.FunctionResponse.Name, callArgs[part.FunctionResponse.ID]) {
				heavy = append(heavy, loc{ci, pi})
			}
		}
	}
	if len(heavy) < 2 {
		return 0, 0
	}
	drop := map[int]map[int]bool{}
	for _, item := range heavy[:len(heavy)-1] {
		if drop[item.ci] == nil {
			drop[item.ci] = map[int]bool{}
		}
		drop[item.ci][item.pi] = true
	}
	cloned := false
	for ci, orig := range req.Contents {
		set := drop[ci]
		if orig == nil || len(set) == 0 {
			continue
		}
		changed := false
		var parts []*genai.Part
		for pi, part := range orig.Parts {
			if part == nil || !set[pi] || part.FunctionResponse == nil {
				if changed {
					parts = append(parts, part)
				}
				continue
			}
			raw, _ := part.FunctionResponse.Response["text"].(string)
			if raw == "" || len(raw) <= len(browserHistoryStub) {
				if changed {
					parts = append(parts, part)
				}
				continue
			}
			if !changed {
				parts = append([]*genai.Part{}, orig.Parts[:pi]...)
				changed = true
			}
			partCopy := *part
			frCopy := *part.FunctionResponse
			respCopy := make(map[string]any, len(frCopy.Response))
			for k, v := range frCopy.Response {
				respCopy[k] = v
			}
			respCopy["text"] = browserHistoryStub
			frCopy.Response = respCopy
			partCopy.FunctionResponse = &frCopy
			parts = append(parts, &partCopy)
			compactedCount++
			bytesSaved += len(raw) - len(browserHistoryStub)
		}
		if !changed {
			continue
		}
		if !cloned {
			req.Contents = append([]*genai.Content(nil), req.Contents...)
			cloned = true
		}
		contentCopy := *orig
		contentCopy.Parts = parts
		req.Contents[ci] = &contentCopy
	}
	return compactedCount, bytesSaved
}

func parseIntArg(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}
