package idecore

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEphemeralPRWorktreeRefusesHeadRefThatLooksLikeOption(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("usa um script sh")
	}
	ctx := context.Background()
	base, repo := t.TempDir(), t.TempDir()
	marker, script := filepath.Join(base, "executado"), filepath.Join(base, "programa")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(base, "remote.git")
	if err := InitGitRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}} {
		if out, err := runGit(ctx, repo, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	_, cleanup, err := PrepareEphemeralPRWorktree(ctx, repo, ProjectPullRequest{Number: 42, HeadRef: "--upload-pack=" + script})
	defer cleanup()
	if err == nil {
		t.Fatal("esperava erro: o PR não existe no remoto")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("o nome da branch do PR executou um programa")
	}
}
