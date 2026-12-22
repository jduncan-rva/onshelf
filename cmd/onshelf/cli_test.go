package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	cliBuildOnce sync.Once
	cliBuildDir  string
	cliBinPath   string
	cliBuildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if cliBuildDir != "" {
		if err := os.RemoveAll(cliBuildDir); err != nil {
			fmt.Fprintf(os.Stderr, "remove temp CLI build dir %s: %v\n", cliBuildDir, err)
			if code == 0 {
				code = 1
			}
		}
	}
	os.Exit(code)
}

func onshelfBinary(t *testing.T) string {
	t.Helper()
	cliBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "onshelf-cli-test-*")
		if err != nil {
			cliBuildErr = fmt.Errorf("create temp dir for onshelf CLI: %w", err)
			return
		}
		cliBuildDir = dir
		bin := filepath.Join(dir, "onshelf")
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			cliBuildErr = fmt.Errorf("go build failed: %v\n%s", err, out)
			return
		}
		cliBinPath = bin
	})
	if cliBuildErr != nil {
		t.Fatal(cliBuildErr)
	}
	return cliBinPath
}
