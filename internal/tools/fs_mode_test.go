package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// write_file sobre um arquivo existente mantém o modo dele (bit de execução
// de scripts, modo restrito de arquivos privados); arquivo novo nasce 0644.
func TestWriteFilePreservesExistingMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bits de permissão POSIX não se aplicam no Windows")
	}
	root := t.TempDir()
	d := Deps{Root: root, tracker: newFileReadTracker()}
	for name, mode := range map[string]os.FileMode{
		"gradlew":           0o755,
		"scripts/deploy.sh": 0o750,
		"privado.txt":       0o600,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho v1\n"), mode); err != nil {
			t.Fatal(err)
		}
		// WriteFile aplica a umask; fixa o modo exato.
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := d.writeFile(writeArgs{Path: name, Content: "#!/bin/sh\necho v2\n"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("%s: modo depois do write_file = %o, esperado %o", name, got, mode)
		}
		if data, _ := os.ReadFile(path); string(data) != "#!/bin/sh\necho v2\n" {
			t.Errorf("%s: conteúdo não foi substituído: %q", name, data)
		}
	}

	if _, err := d.writeFile(writeArgs{Path: "novo/arquivo.txt", Content: "olá\n"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "novo", "arquivo.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("arquivo novo com modo %o, esperado 644", got)
	}
}
