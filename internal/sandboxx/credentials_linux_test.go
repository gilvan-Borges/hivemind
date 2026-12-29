//go:build linux

package sandboxx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeSecret = "sk-test-fake-0000"

func fakeHome(t *testing.T, files ...string) string {
	t.Helper()
	// Fora de /tmp, como uma home real: a sandbox monta um /tmp próprio.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(cwd, "home-teste-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	for _, name := range files {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fakeSecret), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return home
}

func catInSandbox(t *testing.T, workDir string, readRoots []string, path string) (string, error) {
	t.Helper()
	r := NewOSRunner()
	if probe := r.Probe(); !probe.Available {
		t.Skipf("sandbox indisponível: %s", probe.Reason)
	}
	res, err := r.Run(context.Background(), Options{
		Argv:       []string{"cat", path},
		WorkDir:    workDir,
		ReadRoots:  readRoots,
		WriteRoots: []string{workDir},
		Timeout:    15 * time.Second,
	})
	return res.Stdout + res.Stderr, err
}

// O workspace é a própria home: o pior caso, porque a raiz de escrita traria as
// credenciais de volta se fosse montada depois das máscaras.
func TestSandboxHidesCredentials(t *testing.T) {
	secrets := []string{
		".ssh/id_ed25519", ".aws/credentials", ".docker/config.json",
		".npmrc", ".netrc", ".git-credentials",
		".config/gh/hosts.yml", ".config/git/credentials",
		".config/gcloud/application_default_credentials.json", ".config/glab-cli/config.yml",
		".config/containers/auth.json", ".azure/msal_token_cache.json",
		".config/HiveMind/api-keys.json", ".config/HiveMind/agy-profiles/a/oauth-session.json",
		".hivemind/credentials.json",
	}
	home := fakeHome(t, append(secrets, "notas.txt")...)
	for _, name := range secrets {
		out, _ := catInSandbox(t, home, nil, filepath.Join(home, name))
		if strings.Contains(out, fakeSecret) {
			t.Errorf("%s ficou legível na sandbox", name)
		}
	}
	if out, err := catInSandbox(t, home, nil, filepath.Join(home, "notas.txt")); err != nil || !strings.Contains(out, fakeSecret) {
		t.Fatalf("arquivo comum deixou de ser legível: %q %v", out, err)
	}
	// Arquivo escondido aparece vazio, sem erro de permissão.
	if out, err := catInSandbox(t, home, nil, filepath.Join(home, ".npmrc")); err != nil || out != "" {
		t.Fatalf(".npmrc deveria parecer vazio: %q %v", out, err)
	}
	// Fora da sandbox nada muda.
	if raw, err := os.ReadFile(filepath.Join(home, ".npmrc")); err != nil || string(raw) != fakeSecret {
		t.Fatalf("o arquivo real foi alterado: %q %v", raw, err)
	}
}

func TestSandboxHidesSymlinkedCredentials(t *testing.T) {
	home := fakeHome(t, "dotfiles/npmrc", "dotfiles/ssh/id_ed25519", "notas.txt")
	for link, target := range map[string]string{".npmrc": "dotfiles/npmrc", ".ssh": "dotfiles/ssh"} {
		if err := os.Symlink(filepath.Join(home, target), filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	// Sem esta checagem, uma sandbox que nem inicia passaria no teste abaixo.
	if out, err := catInSandbox(t, home, nil, filepath.Join(home, "notas.txt")); err != nil || !strings.Contains(out, fakeSecret) {
		t.Fatalf("a sandbox não funciona com credenciais em links: %q %v", out, err)
	}
	for _, name := range []string{".npmrc", "dotfiles/npmrc", ".ssh/id_ed25519", "dotfiles/ssh/id_ed25519"} {
		if out, _ := catInSandbox(t, home, nil, filepath.Join(home, name)); strings.Contains(out, fakeSecret) {
			t.Errorf("%s ficou legível na sandbox", name)
		}
	}
}

// As worktrees dos agentes ficam na pasta do HiveMind e precisam continuar
// acessíveis, assim como uma raiz dentro de um diretório escondido.
func TestSandboxKeepsRootsInsideHiddenDirs(t *testing.T) {
	home := fakeHome(t, ".config/HiveMind/workspaces/app/worktrees/dev/main.go", ".config/HiveMind/api-keys.json", ".docker/projeto/main.go", ".docker/config.json", ".config/gh/projeto/main.go", ".config/gh/hosts.yml")
	for _, dir := range []string{".config/HiveMind/workspaces/app/worktrees/dev", ".docker/projeto", ".config/gh/projeto"} {
		work := filepath.Join(home, dir)
		if out, err := catInSandbox(t, work, nil, filepath.Join(work, "main.go")); err != nil || !strings.Contains(out, fakeSecret) {
			t.Fatalf("%s sumiu da sandbox: %q %v", dir, out, err)
		}
	}
	// O resto do diretório continua escondido, também quando outra raiz o contém.
	for work, secret := range map[string]string{".docker/projeto": ".docker/config.json", ".config/gh/projeto": ".config/gh/hosts.yml"} {
		for _, readRoots := range [][]string{nil, {home}} {
			if out, _ := catInSandbox(t, filepath.Join(home, work), readRoots, filepath.Join(home, secret)); strings.Contains(out, fakeSecret) {
				t.Errorf("%s ficou legível com raízes %s e %v", secret, work, readRoots)
			}
		}
	}
}

// As ferramentas aceitam outro local por variável de ambiente.
func TestSandboxHidesCredentialsMovedByEnv(t *testing.T) {
	home := fakeHome(t, "outro/gh/hosts.yml", "outro/kube/a", "outro/kube/b", "outro/npmrc", "notas.txt")
	at := func(name string) string { return filepath.Join(home, name) }
	t.Setenv("GH_CONFIG_DIR", at("outro/gh"))
	t.Setenv("KUBECONFIG", at("outro/kube/a")+string(os.PathListSeparator)+at("outro/kube/b"))
	t.Setenv("NPM_CONFIG_USERCONFIG", at("outro/npmrc"))
	t.Setenv("GNUPGHOME", filepath.Dir(home)) // contém a home: não pode esconder tudo
	for _, name := range []string{"outro/gh/hosts.yml", "outro/kube/a", "outro/kube/b", "outro/npmrc"} {
		if out, _ := catInSandbox(t, home, nil, at(name)); strings.Contains(out, fakeSecret) {
			t.Errorf("%s ficou legível na sandbox", name)
		}
	}
	if out, err := catInSandbox(t, home, nil, at("notas.txt")); err != nil || !strings.Contains(out, fakeSecret) {
		t.Fatalf("arquivo comum deixou de ser legível: %q %v", out, err)
	}
}
