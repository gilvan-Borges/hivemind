package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gilvan-Borges/HiveMind/internal/gitx"
)

// O nome da branch vem do autor do PR. "--upload-pack=<programa>" é um nome de
// ref válido, e o git o leria como opção e rodaria o programa.
func TestReviewWorktreeRefusesHeadRefThatLooksLikeOption(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("usa um script sh")
	}
	base := t.TempDir()
	marker, script := filepath.Join(base, "executado"), filepath.Join(base, "programa")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	remote, repo := filepath.Join(base, "remote.git"), filepath.Join(base, "repo")
	for _, args := range [][]string{
		{"init", "--bare", remote},
		{"init", repo},
		{"-C", repo, "remote", "add", "origin", remote},
		{"-C", repo, "-c", "user.name=acme", "-c", "user.email=conta1@example.com", "commit", "--allow-empty", "-m", "base"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	_, cleanup, err := prepareEphemeralReviewWorktree(context.Background(), gitx.Local{}, repo, "acme/app-mobile", 42, "--upload-pack="+script, "lane-1")
	defer cleanup()
	if err == nil {
		t.Fatal("esperava erro: o PR não existe no remoto")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("o nome da branch do PR executou um programa")
	}
}
