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
	devOperatorEnvFile    = "/etc/onshelf/onshelf-dev.env"
	expectedProdImageLine = "Image=apps.tail73a9d1.ts.net:5000/onshelf/onshelf:latest"
	expectedDevImageLine  = "Image=apps.tail73a9d1.ts.net:5000/onshelf/onshelf-dev:latest"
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
			Target       string   `json:"target"`
			URL          string   `json:"url"`
			Paths        []string `json:"paths"`
			Triggers     []string `json:"triggers"`
			Uses         []string `json:"uses"`
			PromotesFrom []struct {
				Environment string `json:"environment"`
			} `json:"promotes_from"`
			Bindings struct {
				Secrets []string `json:"secrets"`
				OCIPush []string `json:"oci_push"`
			} `json:"bindings"`
			Steps []struct {
				Name           string            `json:"name"`
				Action         string            `json:"action"`
				ContainerBuild bool              `json:"container_build"`
				NodeSelector   map[string]string `json:"node_selector"`
			} `json:"steps"`
		} `json:"environments"`
		CI struct {
			Checks []struct {
				Name string `json:"name"`
			} `json:"checks"`
			Builds []struct {
				Name    string                     `json:"name"`
				Outputs map[string]json.RawMessage `json:"outputs"`
			} `json:"builds"`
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
	buildOutputs := map[string]bool{}
	for _, b := range cfg.CI.Builds {
		for outName := range b.Outputs {
			buildOutputs[outName] = true
		}
	}
	for _, wantOut := range []string{"onshelf-image", "onshelf-binaries", "site-bundle"} {
		if !buildOutputs[wantOut] {
			t.Fatalf("missing ci.builds output %q in .wedgwood (got %v)", wantOut, buildOutputs)
		}
	}

	dev, ok := cfg.Environments["dev"]
	if !ok || dev.Target != "apps" || !reflect.DeepEqual(dev.Triggers, []string{"ci"}) ||
		!reflect.DeepEqual(dev.Uses, []string{"onshelf-image"}) {
		t.Fatalf("unexpected dev env: %+v (ok=%v)", dev, ok)
	}
	for _, s := range dev.Steps {
		if s.ContainerBuild {
			t.Fatalf("dev env step %q must not build containers", s.Name)
		}
	}

	prod, ok := cfg.Environments["prod"]
	if !ok || prod.Target != "apps" || !reflect.DeepEqual(prod.Triggers, []string{"manual"}) ||
		!reflect.DeepEqual(prod.Uses, []string{"onshelf-image"}) ||
		len(prod.PromotesFrom) != 1 || prod.PromotesFrom[0].Environment != "dev" {
		t.Fatalf("unexpected prod env: %+v (ok=%v)", prod, ok)
	}
	for _, s := range prod.Steps {
		if s.ContainerBuild {
			t.Fatalf("prod env step %q must not build containers", s.Name)
		}
	}

	ghRel, ok := cfg.Environments["github-release"]
	if !ok || ghRel.Target != "github" ||
		!reflect.DeepEqual(ghRel.Triggers, []string{"dependency"}) ||
		!reflect.DeepEqual(ghRel.Uses, []string{"onshelf-image", "onshelf-binaries"}) ||
		len(ghRel.PromotesFrom) != 1 || ghRel.PromotesFrom[0].Environment != "prod" ||
		!reflect.DeepEqual(ghRel.Bindings.OCIPush, []string{"onshelf-ghcr"}) ||
		!reflect.DeepEqual(ghRel.Bindings.Secrets, []string{"onshelf-github-release-token", "apple-dev-id-cert", "apple-asc-api"}) {
		t.Fatalf("unexpected github-release env: %+v (ok=%v)", ghRel, ok)
	}

	// Only prod->github-release promotion may spend the mac-mini's single slot.
	macSteps := 0
	for envName, env := range cfg.Environments {
		for _, s := range env.Steps {
			if s.NodeSelector["os"] != "macos" && s.Name != "sign-macos" {
				continue
			}
			macSteps++
			if envName != "github-release" || s.Name != "sign-macos" ||
				!reflect.DeepEqual(s.NodeSelector, map[string]string{"os": "macos", "arch": "arm64", "xcode": "true"}) {
				t.Fatalf("mac-mini step %s/%s must be github-release/sign-macos on os=macos,arch=arm64,xcode=true, got %v", envName, s.Name, s.NodeSelector)
			}
		}
	}
	if macSteps != 1 {
		t.Fatalf("expected exactly one mac-mini sign-macos step, got %d", macSteps)
	}

	site, ok := cfg.Environments["site"]
	if !ok || site.Target != "apps" || site.URL != "https://onshelf.cc" ||
		!reflect.DeepEqual(site.Paths, []string{"site/**"}) ||
		!reflect.DeepEqual(site.Uses, []string{"site-bundle"}) ||
		!reflect.DeepEqual(site.Bindings.Secrets, []string{"onshelf-cloudflare"}) {
		t.Fatalf("unexpected site env: %+v (ok=%v)", site, ok)
	}

	for _, unit := range []string{"onshelf.container", "onshelf-dev.container"} {
		quadlet, err := os.ReadFile(unit)
		if err != nil {
			t.Fatalf("read %s: %v", unit, err)
		}
		imageLines := 0
		for _, line := range strings.Split(string(quadlet), "\n") {
			if strings.HasPrefix(line, "Image=") {
				imageLines++
			}
		}
		if imageLines != 1 {
			t.Fatalf("%s must contain exactly one Image= line, got %d", unit, imageLines)
		}
	}

	knownHosts, err := os.ReadFile("known_hosts")
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if !strings.Contains(string(knownHosts), "apps.tail73a9d1.ts.net") {
		t.Fatal("known_hosts missing apps.tail73a9d1.ts.net")
	}

	for _, script := range []string{
		"build-stamp.sh",
		"build-image.sh",
		"build-binaries.sh",
		"deploy.sh",
		"publish-github-release.sh",
		"github-release-lib.sh",
		"sign-macos-release.sh",
		"../site/build.sh",
		"../site/deploy.sh",
	} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n %s failed: %v\n%s", script, err, out)
		}
	}
}

func assertQuadletContract(t *testing.T, path, envFile, dataDir, port, imageLine string) {
	t.Helper()
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)

	var serviceEnvFiles []string
	for _, line := range sections["Service"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			serviceEnvFiles = append(serviceEnvFiles, line)
		}
	}
	wantServiceEnvFile := []string{"EnvironmentFile=-" + envFile}
	if !reflect.DeepEqual(serviceEnvFiles, wantServiceEnvFile) {
		t.Fatalf("%s [Service] EnvironmentFile=%v, want %v", path, serviceEnvFiles, wantServiceEnvFile)
	}

	var podmanArgs []string
	for _, line := range sections["Container"] {
		if strings.HasPrefix(line, "EnvironmentFile=") {
			t.Fatalf("%s [Container] must not declare %q (not optional in Podman Quadlet)", path, line)
		}
		if strings.HasPrefix(line, "EnvironmentHost=") {
			t.Fatalf("%s [Container] must not declare %q (must scope forwarded env vars)", path, line)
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
				t.Fatalf("%s operator setting %q must not be hardcoded in Quadlet", path, line)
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
		t.Fatalf("%s [Container] PodmanArgs=%v, want %v", path, podmanArgs, wantPodmanArgs)
	}

	if !containsLine(sections["Unit"], "RequiresMountsFor="+dataDir) {
		t.Fatalf("%s [Unit] missing RequiresMountsFor=%s: %v", path, dataDir, sections["Unit"])
	}
	wantDefaults := []string{
		imageLine,
		"Network=host",
		"Volume=" + dataDir + ":/data",
		"Environment=ONSHELF_DATA_DIR=/data",
		"Environment=ONSHELF_ADDR=:" + port,
		"Environment=ONSHELF_COOKIE_SECURE=1",
		"Environment=TZ=America/New_York",
		"HealthCmd=/usr/local/bin/onshelf healthcheck",
		"HealthInterval=30s",
		"HealthRetries=3",
	}
	for _, want := range wantDefaults {
		if !containsLine(sections["Container"], want) {
			t.Fatalf("%s [Container] missing retained default %q", path, want)
		}
	}

	if !strings.Contains(raw, envFile) || !strings.Contains(raw, "0600") {
		t.Fatalf("%s comments must document %s and mode 0600", path, envFile)
	}
}

func TestProductionAndDevQuadletOperatorEnvContract(t *testing.T) {
	t.Parallel()

	assertQuadletContract(t, "onshelf.container", operatorEnvFile, "/home/jduncan/onshelf-data", "8089", expectedProdImageLine)
	assertQuadletContract(t, "onshelf-dev.container", devOperatorEnvFile, "/home/jduncan/onshelf-dev-data", "8090", expectedDevImageLine)

	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	if !strings.Contains(string(readme), operatorEnvFile) || !strings.Contains(string(readme), "0600") {
		t.Fatalf("README.md must document %s and mode 0600", operatorEnvFile)
	}
}
