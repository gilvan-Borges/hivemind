package idecore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadLocalMediaDataURI(t *testing.T) {
	ws := t.TempDir()
	imgPath := filepath.Join(ws, "shot.png")
	pngStub := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if err := os.WriteFile(imgPath, pngStub, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ReadLocalMediaDataURI(ws, "shot.png")
	if err != nil {
		t.Fatalf("ReadLocalMediaDataURI relative falhou: %v", err)
	}
	if !strings.HasPrefix(got, "data:image/png;base64,") {
		t.Fatalf("esperava data:image/png;base64,..., obtido: %q", got)
	}

	fileURI := "file:///" + filepath.ToSlash(imgPath)
	gotURI, err := ReadLocalMediaDataURI(ws, fileURI)
	if err != nil || !strings.HasPrefix(gotURI, "data:image/png;base64,") {
		t.Fatalf("ReadLocalMediaDataURI file:// falhou: err=%v got=%q", err, gotURI)
	}

	// Rejeita extensão não-imagem
	txtPath := filepath.Join(ws, "notes.txt")
	_ = os.WriteFile(txtPath, []byte("oi"), 0o644)
	if _, err := ReadLocalMediaDataURI(ws, "notes.txt"); err == nil {
		t.Fatal("deveria recusar extensão .txt")
	}

	// Rejeita caminho fora das pastas permitidas
	if _, err := ReadLocalMediaDataURI(ws, filepath.Join("Z:\\fora\\permitido", "shot.png")); err == nil {
		t.Fatal("deveria recusar caminho fora dos diretórios permitidos")
	}
}

// Regressão: no Windows o caminho passava por `cmd /c start`, que interpreta
// metacaracteres de shell em nomes de arquivo sem espaços.
func TestLocalOpenCommandNeverUsesAShell(t *testing.T) {
	hostile := `C:\acme\relatorio&calc&.pdf`
	for _, goos := range []string{"windows", "darwin", "linux"} {
		name, args := localOpenCommand(goos, hostile)
		low := strings.ToLower(name)
		if low == "cmd" || low == "cmd.exe" || low == "sh" || strings.Contains(low, "powershell") {
			t.Fatalf("%s: abertura não pode passar por shell (%s)", goos, name)
		}
		if len(args) == 0 || args[len(args)-1] != hostile {
			t.Fatalf("%s: o caminho deve ser o último argumento, intacto; args=%q", goos, args)
		}
	}
}

func TestOpenLocalFileRejectsExecutableTypes(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"run.bat", "payload.js", "tool.exe", "atalho.lnk", "page.hta", "script.vbs", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := OpenLocalFile(ws, name); err == nil {
			t.Fatalf("OpenLocalFile deveria recusar %s", name)
		}
	}
	if !isOpenableLocalExt(filepath.Join(ws, "Relatorio.PDF")) {
		t.Fatal("PDF deveria continuar permitido (extensão sem diferenciar maiúsculas)")
	}
}
