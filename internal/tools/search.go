package tools

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/gilvan-Borges/HiveMind/internal/pathsec"
	"github.com/gilvan-Borges/HiveMind/internal/strx"
	"github.com/gilvan-Borges/HiveMind/internal/workspace"
)

const (
	searchMaxFileBytes      = 512 * 1024
	searchMaxFilesScanned   = 20000
	searchMaxLineBytes      = 200
	searchMaxOutputBytes    = 24 * 1024
	searchDefaultResults    = 50
	searchHardMaxResults    = 120
	searchMaxMatchesPerFile = 25

	findDefaultResults = 60
	findHardMaxResults = 200
)

var searchIgnoredDirs = map[string]bool{
	".git":         true,
	".hivemind":    true,
	".worktrees":   true,
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".gradle":      true,
	".next":        true,
	"vendor":       true,
	"__pycache__":  true,
	".venv":        true,
	"bin":          true,
	"obj":          true,
}

type searchTextArgs struct {
	Query         string `json:"query" jsonschema:"Texto ou expressão regular a buscar no código."`
	Path          string `json:"path,omitempty" jsonschema:"Subdiretório ou arquivo relativo opcional para restringir a busca (padrão: raiz do workspace)."`
	Glob          string `json:"glob,omitempty" jsonschema:"Filtro de nome de arquivo opcional (ex.: *.ts, *.java, *.go, *Controller*)."`
	Regex         bool   `json:"regex,omitempty" jsonschema:"Quando true, interpreta query como expressão regular (Go RE2)."`
	CaseSensitive bool   `json:"case_sensitive,omitempty" jsonschema:"Quando true, diferencia maiúsculas e minúsculas (padrão: false)."`
	MaxResults    int    `json:"max_results,omitempty" jsonschema:"Limite de ocorrências retornadas (padrão: 50, máximo: 120)."`
}

type findFilesArgs struct {
	Pattern    string `json:"pattern" jsonschema:"Trecho do caminho/nome ou glob (ex.: *.spec.ts, *Route*, a11y-web.txt)."`
	Path       string `json:"path,omitempty" jsonschema:"Subdiretório relativo opcional (padrão: raiz)."`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Limite de caminhos retornados (padrão: 60, máximo: 200)."`
}

func (d Deps) canSearchText() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        "search_text",
		Description: "Busca ocorrências de texto ou regex nos arquivos do workspace, retornando caminho:linha: trecho. Use antes de read_file para localizar símbolos, rotas, DTOs, testes e referências no projeto inteiro em 1 chamada.",
	}, func(ctx agent.Context, args searchTextArgs) (textResult, error) {
		out, err := runSearchText(ctx, d.Root, args)
		if err != nil {
			return textResult{}, err
		}
		return textResult{Text: out}, nil
	})
}

func (d Deps) canFindFiles() (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        "find_files",
		Description: "Encontra arquivos no workspace pelo nome ou padrão glob (ex.: *Cliente*.java, *.spec.ts, a11y*), evitando múltiplas chamadas de list_dir.",
	}, func(ctx agent.Context, args findFilesArgs) (textResult, error) {
		out, err := runFindFiles(ctx, d.Root, args)
		if err != nil {
			return textResult{}, err
		}
		return textResult{Text: out}, nil
	})
}

func runSearchText(ctx interface{ Done() <-chan struct{} }, root string, args searchTextArgs) (string, error) {
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", fmt.Errorf("informe o parâmetro query para search_text")
	}
	if pathsec.IsSensitivePath(args.Path) {
		return "", fmt.Errorf("busca recusada: %s é um arquivo sensível (credencial, chave ou .env)", args.Path)
	}
	searchDir, absRoot, err := resolveSearchBase(root, args.Path, true)
	if err != nil {
		return "", err
	}

	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = searchDefaultResults
	}
	if maxResults > searchHardMaxResults {
		maxResults = searchHardMaxResults
	}

	var re *regexp.Regexp
	needle := query
	if args.Regex {
		expr := query
		if !args.CaseSensitive {
			expr = "(?i)" + expr
		}
		re, err = regexp.Compile(expr)
		if err != nil {
			return "", fmt.Errorf("regex inválida %q: %w", query, err)
		}
	} else if !args.CaseSensitive {
		needle = strings.ToLower(query)
	}

	glob := strings.TrimSpace(args.Glob)
	isGitignored := loadGitignoreMatcher(absRoot)
	var b strings.Builder
	totalMatches := 0
	filesScanned := 0
	truncated := false
	stopWalk := false

	err = filepath.WalkDir(searchDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx != nil {
			select {
			case <-ctx.Done():
				return fs.SkipAll
			default:
			}
		}
		if stopWalk {
			return fs.SkipAll
		}

		name := entry.Name()
		if entry.IsDir() {
			if path != searchDir {
				if searchIgnoredDirs[strings.ToLower(name)] || pathsec.IsSensitivePath(name) {
					return filepath.SkipDir
				}
				if rel, relErr := filepath.Rel(absRoot, path); relErr == nil {
					if isGitignored(filepath.ToSlash(rel), name, true) {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			relCheck, relErr := filepath.Rel(absRoot, path)
			if relErr != nil {
				return nil
			}
			if _, resErr := workspace.Resolve(root, relCheck); resErr != nil {
				return nil
			}
		}

		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if pathsec.IsSensitivePath(relSlash) || pathsec.IsSensitivePath(path) || isGitignored(relSlash, name, false) {
			return nil
		}
		if glob != "" && !matchGlob(glob, name, relSlash) {
			return nil
		}

		filesScanned++
		if filesScanned > searchMaxFilesScanned {
			truncated = true
			stopWalk = true
			return fs.SkipAll
		}

		info, err := entry.Info()
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > searchMaxFileBytes {
			return nil
		}

		matches, fileErr := scanFileForQuery(path, relSlash, re, needle, args.CaseSensitive, maxResults-totalMatches)
		if fileErr != nil || len(matches) == 0 {
			return nil
		}
		for _, line := range matches {
			if b.Len()+len(line)+1 > searchMaxOutputBytes {
				truncated = true
				stopWalk = true
				return fs.SkipAll
			}
			b.WriteString(line)
			b.WriteByte('\n')
			totalMatches++
			if totalMatches >= maxResults {
				truncated = true
				stopWalk = true
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil && err != fs.SkipAll {
		return "", err
	}

	if totalMatches == 0 {
		return fmt.Sprintf("Nenhuma ocorrência encontrada para %q (%d arquivos verificados).", query, filesScanned), nil
	}
	var hdr strings.Builder
	fmt.Fprintf(&hdr, "# search_text %q — %d ocorrência(s) (%d arquivos verificados", query, totalMatches, filesScanned)
	if truncated {
		hdr.WriteString("; truncado — refine com path ou glob se precisar de mais")
	}
	hdr.WriteString(")\n")
	hdr.WriteString(b.String())
	return strings.TrimRight(hdr.String(), "\n"), nil
}

func scanFileForQuery(fullPath, relSlash string, re *regexp.Regexp, needle string, caseSensitive bool, remaining int) ([]string, error) {
	if remaining <= 0 {
		return nil, nil
	}
	if remaining > searchMaxMatchesPerFile {
		remaining = searchMaxMatchesPerFile
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var probe [512]byte
	n, err := f.Read(probe[:])
	if err != nil && err != io.EOF {
		return nil, err
	}
	if bytes.IndexByte(probe[:n], 0) >= 0 {
		return nil, nil // binary file
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	scratch := searchScratchPool.Get().(*searchScratch)
	defer searchScratchPool.Put(scratch)
	scratch.needle = append(scratch.needle[:0], needle...)

	var out []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(scratch.scan[:0], searchMaxFileBytes+1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		// Compara sobre os bytes do scanner; só a linha que casa vira string.
		raw := scanner.Bytes()
		matched := false
		if re != nil {
			matched = re.Match(raw)
		} else if caseSensitive {
			matched = bytes.Contains(raw, scratch.needle)
		} else {
			scratch.lower = appendLower(scratch.lower[:0], raw)
			matched = bytes.Contains(scratch.lower, scratch.needle)
		}
		if !matched {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		trimmed = strx.TruncateBytes(trimmed, searchMaxLineBytes, "…")
		out = append(out, fmt.Sprintf("%s:%d: %s", relSlash, lineNo, trimmed))
		if len(out) >= remaining {
			break
		}
	}
	return out, nil
}

// searchScratch são os buffers de uma varredura de arquivo, reaproveitados
// entre arquivos: o buffer inicial do scanner, a linha em minúsculas e a
// agulha em bytes.
type searchScratch struct {
	scan   []byte
	lower  []byte
	needle []byte
}

var searchScratchPool = sync.Pool{New: func() any {
	return &searchScratch{scan: make([]byte, 0, 64*1024)}
}}

// appendLower acrescenta a dst a versão em minúsculas de line, com exatamente
// os bytes que strings.ToLower(string(line)) produz (inclusive U+FFFD no lugar
// de UTF-8 inválido), sem alocar uma string por linha.
func appendLower(dst, line []byte) []byte {
	ascii := true
	for _, c := range line {
		if c >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		for _, c := range line {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			dst = append(dst, c)
		}
		return dst
	}
	for len(line) > 0 {
		r, size := utf8.DecodeRune(line)
		line = line[size:]
		dst = utf8.AppendRune(dst, unicode.ToLower(r))
	}
	return dst
}

func runFindFiles(ctx interface{ Done() <-chan struct{} }, root string, args findFilesArgs) (string, error) {
	pattern := strings.TrimSpace(args.Pattern)
	if pattern == "" {
		return "", fmt.Errorf("informe o parâmetro pattern para find_files")
	}
	searchDir, absRoot, err := resolveSearchBase(root, args.Path, false)
	if err != nil {
		return "", err
	}

	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = findDefaultResults
	}
	if maxResults > findHardMaxResults {
		maxResults = findHardMaxResults
	}

	hasGlobMeta := strings.ContainsAny(pattern, "*?[")
	lowPattern := strings.ToLower(strings.ReplaceAll(pattern, "\\", "/"))
	isGitignored := loadGitignoreMatcher(absRoot)

	var matches []string
	filesScanned := 0
	truncated := false

	err = filepath.WalkDir(searchDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx != nil {
			select {
			case <-ctx.Done():
				return fs.SkipAll
			default:
			}
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != searchDir {
				if searchIgnoredDirs[strings.ToLower(name)] || pathsec.IsSensitivePath(name) {
					return filepath.SkipDir
				}
				if rel, relErr := filepath.Rel(absRoot, path); relErr == nil {
					if isGitignored(filepath.ToSlash(rel), name, true) {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			relCheck, relErr := filepath.Rel(absRoot, path)
			if relErr != nil {
				return nil
			}
			if _, resErr := workspace.Resolve(root, relCheck); resErr != nil {
				return nil
			}
		}

		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if pathsec.IsSensitivePath(relSlash) || pathsec.IsSensitivePath(path) || isGitignored(relSlash, name, false) {
			return nil
		}

		filesScanned++
		if filesScanned > searchMaxFilesScanned {
			truncated = true
			return fs.SkipAll
		}

		ok := false
		if hasGlobMeta {
			ok = matchGlob(pattern, name, relSlash)
		} else {
			ok = strings.Contains(strings.ToLower(relSlash), lowPattern)
		}
		if !ok {
			return nil
		}
		matches = append(matches, relSlash)
		if len(matches) >= maxResults {
			truncated = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && err != fs.SkipAll {
		return "", err
	}

	if len(matches) == 0 {
		return fmt.Sprintf("Nenhum arquivo encontrado para %q (%d arquivos verificados).", pattern, filesScanned), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# find_files %q — %d arquivo(s)", pattern, len(matches))
	if truncated {
		b.WriteString(" (truncado — refine pattern ou path)")
	}
	b.WriteByte('\n')
	for _, m := range matches {
		b.WriteString(m)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func resolveSearchBase(root, relPath string, allowFile bool) (searchDir, absRoot string, err error) {
	absRoot, err = filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	if eval, evalErr := filepath.EvalSymlinks(absRoot); evalErr == nil {
		absRoot = eval
	}
	if strings.TrimSpace(relPath) == "" || strings.TrimSpace(relPath) == "." {
		return absRoot, absRoot, nil
	}
	resolved, err := workspace.Resolve(root, relPath)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() && !allowFile {
		return "", "", fmt.Errorf("%s não é um diretório", relPath)
	}
	return resolved, absRoot, nil
}

func matchGlob(glob, baseName, relSlash string) bool {
	g := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(glob, "\\", "/")))
	if g == "" {
		return true
	}
	if ok, _ := filepath.Match(g, strings.ToLower(baseName)); ok {
		return true
	}
	if ok, _ := filepath.Match(g, strings.ToLower(relSlash)); ok {
		return true
	}
	// Support simple "**/suffix" patterns such as "**/*.ts"
	if strings.HasPrefix(g, "**/") {
		sub := strings.TrimPrefix(g, "**/")
		if ok, _ := filepath.Match(sub, strings.ToLower(baseName)); ok {
			return true
		}
		if ok, _ := filepath.Match(sub, strings.ToLower(relSlash)); ok {
			return true
		}
	}
	return false
}

type gitignoreRule struct {
	pattern string
	dirOnly bool
	hasSep  bool
}

func loadGitignoreMatcher(absRoot string) func(relSlash, name string, isDir bool) bool {
	data, err := os.ReadFile(filepath.Join(absRoot, ".gitignore"))
	if err != nil || len(data) == 0 {
		return func(string, string, bool) bool { return false }
	}
	var rules []gitignoreRule
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		line = strings.ReplaceAll(line, "\\", "/")
		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")
		line = strings.TrimPrefix(line, "/")
		line = strings.TrimPrefix(line, "**/")
		if line == "" {
			continue
		}
		rules = append(rules, gitignoreRule{
			pattern: line,
			dirOnly: dirOnly,
			hasSep:  strings.Contains(line, "/"),
		})
	}
	if len(rules) == 0 {
		return func(string, string, bool) bool { return false }
	}
	return func(relSlash, name string, isDir bool) bool {
		for _, r := range rules {
			if r.dirOnly {
				if r.hasSep {
					if relSlash == r.pattern || strings.HasPrefix(relSlash, r.pattern+"/") {
						return true
					}
					if ok, _ := filepath.Match(r.pattern, relSlash); ok {
						return true
					}
				} else if isDir {
					if ok, _ := filepath.Match(r.pattern, name); ok {
						return true
					}
				} else if idx := strings.LastIndexByte(relSlash, '/'); idx > 0 {
					for _, seg := range strings.Split(relSlash[:idx], "/") {
						if ok, _ := filepath.Match(r.pattern, seg); ok {
							return true
						}
					}
				}
				continue
			}
			if r.hasSep {
				if relSlash == r.pattern || strings.HasPrefix(relSlash, r.pattern+"/") {
					return true
				}
				if ok, _ := filepath.Match(r.pattern, relSlash); ok {
					return true
				}
				continue
			}
			if ok, _ := filepath.Match(r.pattern, name); ok {
				return true
			}
		}
		return false
	}
}
