package deploy_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

const (
	operatorEnvFile       = "/etc/onshelf/onshelf.env"
	expectedProdImageLine = "Image=apps.tail73a9d1.ts.net:5000/onshelf/onshelf:latest"
)

func parseQuadletSections(raw string) map[string][]string {
	sections := map[string][]string{}
	current := ""
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			current = trimmed[1 : len(trimmed)-1]
			continue
		}
		sections[current] = append(sections[current], trimmed)
	}
	return sections
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func TestWedgwoodAndDeployConfig(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../.wedgwood")
	if err != nil {
		t.Fatalf("read .wedgwood: %v", err)
	}
	var cfg struct {
		Version      int `json:"version"`
		Environments map[string]struct {
			Target   string   `json:"target"`
			URL      string   `json:"url"`
			Paths    []string `json:"paths"`
			Bindings struct {
				Secrets []string `json:"secrets"`
			} `json:"bindings"`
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

	site, ok := cfg.Environments["site"]
	if !ok || site.Target != "apps" || site.URL != "https://onshelf.cc" ||
		!reflect.DeepEqual(site.Paths, []string{"site/**"}) ||
		!reflect.DeepEqual(site.Bindings.Secrets, []string{"onshelf-cloudflare"}) {
		t.Fatalf("unexpected site env: %+v (ok=%v)", site, ok)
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

	for _, script := range []string{"build-stamp.sh", "deploy.sh", "../site/deploy.sh"} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n %s failed: %v\n%s", script, err, out)
		}
	}
}

func TestProductionQuadletOperatorEnvContract(t *testing.T) {
	t.Parallel()

	rawBytes, err := os.ReadFile("onshelf.container")
	if err != nil {
		t.Fatalf("read onshelf.container: %v", err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)

	// Optional systemd host environment loading must live in [Service] with "-".
	var serviceEnvFiles []string
	for _, line := range sections["Service"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			serviceEnvFiles = append(serviceEnvFiles, line)
		}
	}
	wantServiceEnvFile := []string{"EnvironmentFile=-" + operatorEnvFile}
	if !reflect.DeepEqual(serviceEnvFiles, wantServiceEnvFile) {
		t.Fatalf("[Service] EnvironmentFile=%v, want %v", serviceEnvFiles, wantServiceEnvFile)
	}

	// [Container] must never use EnvironmentFile (maps to podman --env-file)
	// or EnvironmentHost (forwards the entire host environment).
	var podmanArgs []string
	for _, line := range sections["Container"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			t.Fatalf("[Container] must not declare %q (not optional in Podman Quadlet)", line)
		}
		if strings.HasPrefix(line, "EnvironmentHost=") {
			t.Fatalf("[Container] must not declare %q (must scope forwarded env vars)", line)
		}
		if strings.HasPrefix(line, "PodmanArgs=") {
			podmanArgs = append(podmanArgs, strings.TrimPrefix(line, "PodmanArgs="))
		}
		if strings.HasPrefix(line, "Environment=") {
			key := strings.SplitN(strings.TrimPrefix(line, "Environment="), "=", 2)[0]
			if strings.HasPrefix(key, "ONSHELF_SSO_") ||
				key == "ONSHELF_GOOGLE_BOOKS_KEY" ||
				key == "ONSHELF_HARDCOVER_TOKEN" ||
				key == "ONSHELF_AUDIOBOOKSHELF_URLS" ||
				key == "ONSHELF_DISABLE_ENRICHMENT" {
				t.Fatalf("operator setting %q must not be hardcoded in Quadlet", line)
			}
		}
	}

	wantPodmanArgs := []string{
		"--env=ONSHELF_SSO_*",
		"--env=ONSHELF_GOOGLE_BOOKS_KEY",
		"--env=ONSHELF_HARDCOVER_TOKEN",
		"--env=ONSHELF_AUDIOBOOKSHELF_URLS",
		"--env=ONSHELF_DISABLE_ENRICHMENT",
	}
	if !reflect.DeepEqual(podmanArgs, wantPodmanArgs) {
		t.Fatalf("[Container] PodmanArgs=%v, want %v", podmanArgs, wantPodmanArgs)
	}

	// Guard retained production defaults.
	if !containsLine(sections["Unit"], "RequiresMountsFor=/home/jduncan/onshelf-data") {
		t.Fatalf("[Unit] missing RequiresMountsFor=/home/jduncan/onshelf-data: %v", sections["Unit"])
	}
	wantDefaults := []string{
		expectedProdImageLine,
		"Network=host",
		"Volume=/home/jduncan/onshelf-data:/data",
		"Environment=ONSHELF_DATA_DIR=/data",
		"Environment=ONSHELF_ADDR=:8089",
		"Environment=ONSHELF_COOKIE_SECURE=1",
		"Environment=TZ=America/New_York",
		"HealthCmd=curl -fsS -m 5 http://127.0.0.1:8089/api/v1/health",
		"HealthInterval=30s",
		"HealthRetries=3",
	}
	for _, want := range wantDefaults {
		if !containsLine(sections["Container"], want) {
			t.Fatalf("[Container] missing retained default %q", want)
		}
	}

	// Quadlet comments and README must agree on path and root-only permissions.
	if !strings.Contains(raw, operatorEnvFile) || !strings.Contains(raw, "0600") {
		t.Fatalf("onshelf.container comments must document %s and mode 0600", operatorEnvFile)
	}
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	if !strings.Contains(string(readme), operatorEnvFile) || !strings.Contains(string(readme), "0600") {
		t.Fatalf("README.md must document %s and mode 0600", operatorEnvFile)
	}
}
