//go:build linux

package sandboxx

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// credentialDirs e credentialFiles são relativos à home. As listas
// configCredential* são relativas à pasta de configuração (~/.config ou
// XDG_CONFIG_HOME). O bwrap monta a raiz inteira em modo leitura, então tudo que
// não estiver aqui continua legível para o comando dentro da sandbox.
var (
	credentialDirs  = []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure"}
	credentialFiles = []string{".npmrc", ".netrc", ".git-credentials"}

	configCredentialDirs  = []string{"gh", "glab-cli", "gcloud"}
	configCredentialFiles = []string{"git/credentials", "containers/auth.json"}

	// Variáveis com que as mesmas ferramentas trocam o local padrão. Podem
	// apontar para uma pasta ou arquivo; KUBECONFIG aceita uma lista.
	credentialEnvVars = []string{
		"GH_CONFIG_DIR", "GLAB_CONFIG_DIR", "CLOUDSDK_CONFIG", "GOOGLE_APPLICATION_CREDENTIALS",
		"AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE", "AZURE_CONFIG_DIR", "DOCKER_CONFIG",
		"KUBECONFIG", "GNUPGHOME", "NPM_CONFIG_USERCONFIG", "npm_config_userconfig", "NETRC",
		"REGISTRY_AUTH_FILE",
	}
)

// findCredentials lista as credenciais que existem neste host, já com os links
// simbólicos resolvidos.
func findCredentials() (dirs, files []string) {
	home, _ := os.UserHomeDir()
	configDir, _ := os.UserConfigDir()
	seen := map[string]bool{}
	// O bwrap não monta sobre um link simbólico: esconde o destino dele.
	resolve := func(path string) (string, os.FileInfo) {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || seen[real] {
			return "", nil
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", nil
		}
		seen[real] = true
		return real, info
	}
	addDir := func(path string) {
		if real, info := resolve(path); info != nil && info.IsDir() {
			dirs = append(dirs, real)
		}
	}
	addFile := func(path string) {
		if real, info := resolve(path); info != nil && info.Mode().IsRegular() {
			files = append(files, real)
		}
	}

	var hivemindDirs, configDirs []string
	if home != "" {
		for _, sub := range credentialDirs {
			addDir(filepath.Join(home, sub))
		}
		for _, name := range credentialFiles {
			addFile(filepath.Join(home, name))
		}
		configDirs = append(configDirs, filepath.Join(home, ".config"))
		hivemindDirs = append(hivemindDirs, filepath.Join(home, ".hivemind"))
	}
	if configDir != "" {
		configDirs = append(configDirs, configDir)
	}
	for _, dir := range configDirs {
		for _, sub := range configCredentialDirs {
			addDir(filepath.Join(dir, sub))
		}
		for _, name := range configCredentialFiles {
			addFile(filepath.Join(dir, name))
		}
		hivemindDirs = append(hivemindDirs, filepath.Join(dir, "HiveMind"))
	}
	// As worktrees dos agentes podem ficar na mesma pasta, então só os arquivos
	// de configuração do HiveMind (chaves e contas) são escondidos.
	for _, dir := range hivemindDirs {
		found, _ := filepath.Glob(filepath.Join(globEscape(dir), "*.json"))
		for _, path := range found {
			addFile(path)
		}
		addDir(filepath.Join(dir, "agy-profiles"))
	}
	for _, name := range credentialEnvVars {
		for _, path := range filepath.SplitList(os.Getenv(name)) {
			// Esconder uma pasta que contém a home deixaria o comando sem nada.
			if !filepath.IsAbs(path) || (home != "" && pathInside(path, home)) {
				continue
			}
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				addDir(path)
			} else {
				addFile(path)
			}
		}
	}
	return dirs, files
}

func globEscape(path string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(path)
}

// pathInside informa se path é dir ou está dentro dele.
func pathInside(dir, path string) bool {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// insideAny informa se path está dentro de algum dos dirs.
func insideAny(dirs []string, path string) bool {
	for _, dir := range dirs {
		if pathInside(dir, path) {
			return true
		}
	}
	return false
}

// credentialMaskArgs esconde dirs com um tmpfs vazio e troca cada arquivo por um
// vazio. O conteúdo vem de um descritor herdado (firstFD em diante) porque
// montar /dev/null por cima daria "permissão negada", e ferramentas como o npm
// falham nesse caso em vez de seguir sem o arquivo. rebind são montagens
// refeitas entre as duas etapas: raízes pedidas de propósito que ficam dentro de
// um diretório escondido. O chamador fecha os arquivos devolvidos.
func credentialMaskArgs(dirs, rebind, files []string, firstFD int) ([]string, []*os.File, error) {
	var args []string
	for _, dir := range dirs {
		args = append(args, "--tmpfs", dir)
	}
	args = append(args, rebind...)
	var opened []*os.File
	for _, path := range files {
		empty, err := os.Open(os.DevNull)
		if err != nil {
			closeFiles(opened)
			return nil, nil, err
		}
		args = append(args, "--ro-bind-data", strconv.Itoa(firstFD+len(opened)), path)
		opened = append(opened, empty)
	}
	return args, opened, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
