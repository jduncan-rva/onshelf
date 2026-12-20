package deploy_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestWedgwoodAndDeployConfig(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../.wedgwood")
	if err != nil {
		t.Fatalf("read .wedgwood: %v", err)
	}
	var cfg struct {
		Version      int `json:"version"`
		Environments map[string]struct {
			Target string `json:"target"`
			URL    string `json:"url"`
		} `json:"environments"`
		CI struct {
			Checks []struct {
				Name string `json:"name"`
			} `json:"checks"`
		} `json:"ci"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse .wedgwood: %v", err)
	}
	if cfg.Version != 2 {
		t.Fatalf("expected version 2, got %d", cfg.Version)
	}
	if len(cfg.CI.Checks) == 0 {
		t.Fatal("expected CI checks in .wedgwood")
	}
	prod, ok := cfg.Environments["prod"]
	if !ok || prod.Target != "apps" {
		t.Fatalf("expected prod env targeting apps, got %+v (ok=%v)", prod, ok)
	}

	quadlet, err := os.ReadFile("onshelf.container")
	if err != nil {
		t.Fatalf("read onshelf.container: %v", err)
	}
	imageLines := 0
	for _, line := range strings.Split(string(quadlet), "\n") {
		if strings.HasPrefix(line, "Image=") {
			imageLines++
		}
	}
	if imageLines != 1 {
		t.Fatalf("onshelf.container must contain exactly one Image= line, got %d", imageLines)
	}

	knownHosts, err := os.ReadFile("known_hosts")
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if !strings.Contains(string(knownHosts), "apps.tail73a9d1.ts.net") {
		t.Fatal("known_hosts missing apps.tail73a9d1.ts.net")
	}

	for _, script := range []string{"build-stamp.sh", "deploy.sh"} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n %s failed: %v\n%s", script, err, out)
		}
	}
}
