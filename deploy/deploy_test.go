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
	operatorEnvFile      = "/etc/onshelf/onshelf.env"
	devOperatorEnvFile   = "/etc/onshelf/onshelf-dev.env"
	expectedDevImageLine = "Image=localhost/wedgwood-quadlet:onshelf-dev"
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

func TestDeployScriptsSyntax(t *testing.T) {
	t.Parallel()

	quadlet, err := os.ReadFile("onshelf-dev.container")
	if err != nil {
		t.Fatalf("read onshelf-dev.container: %v", err)
	}
	imageLines := 0
	for _, line := range strings.Split(string(quadlet), "\n") {
		if strings.HasPrefix(line, "Image=") {
			imageLines++
		}
	}
	if imageLines != 1 {
		t.Fatalf("onshelf-dev.container must contain exactly one Image= line, got %d", imageLines)
	}

	for _, script := range []string{
		"build-stamp.sh",
		"build-image.sh",
		"build-binaries.sh",
		"publish-ghcr.sh",
		"publish-github-release.sh",
		"../site/deploy.sh",
	} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Fatalf("bash -n %s failed: %v\n%s", script, err, out)
		}
	}
}

func assertQuadletMasterKey(t *testing.T, path, raw string, containerLines []string, secretName string) {
	t.Helper()
	mountPath := "/run/secrets/" + secretName
	if strings.HasPrefix(mountPath, "/data/") || mountPath == "/data" {
		t.Fatalf("%s master key mount %q must be outside /data", path, mountPath)
	}
	wantSecret := "Secret=" + secretName + ",type=mount,target=" + mountPath
	wantEnv := "Environment=ONSHELF_MASTER_KEY_FILE=" + mountPath
	if !containsLine(containerLines, wantSecret) {
		t.Fatalf("%s [Container] missing %q: %v", path, wantSecret, containerLines)
	}
	if !containsLine(containerLines, wantEnv) {
		t.Fatalf("%s [Container] missing %q: %v", path, wantEnv, containerLines)
	}
	for _, line := range containerLines {
		if strings.Contains(line, "ONSHELF_MASTER_KEY_BASE64") {
			t.Fatalf("%s [Container] must not set both master key sources: %q", path, line)
		}
	}
	if !strings.Contains(raw, secretName) || !strings.Contains(raw, "out-of-band") {
		t.Fatalf("%s comments must document out-of-band provisioning of %s", path, secretName)
	}
}

func assertQuadletContract(t *testing.T, path, envFile, dataDir, port, imageLine, secretName string) {
	t.Helper()
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)
	assertQuadletMasterKey(t, path, raw, sections["Container"], secretName)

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
				key == "ONSHELF_OPENWARNINGS_BASE_URL" ||
				key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_URL" ||
				key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN" ||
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
		"--env=ONSHELF_OPENWARNINGS_BASE_URL",
		"--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_URL",
		"--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN",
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

func assertComposeMasterKeyContract(t *testing.T) {
	t.Helper()
	rawBytes, err := os.ReadFile("examples/compose.yaml")
	if err != nil {
		t.Fatalf("read examples/compose.yaml: %v", err)
	}
	raw := string(rawBytes)
	for _, want := range []string{
		"ONSHELF_MASTER_KEY_FILE: /run/secrets/onshelf_master_key",
		"onshelf_master_key",
		"file: ./secrets/onshelf-master-key",
		"out-of-band",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("examples/compose.yaml missing %q", want)
		}
	}
	if strings.Contains(raw, "ONSHELF_MASTER_KEY_BASE64") {
		t.Fatal("examples/compose.yaml must not set ONSHELF_MASTER_KEY_BASE64")
	}
}

func assertSystemdMasterKeyContract(t *testing.T) {
	t.Helper()
	rawBytes, err := os.ReadFile("examples/onshelf.service")
	if err != nil {
		t.Fatalf("read examples/onshelf.service: %v", err)
	}
	raw := string(rawBytes)
	sections := parseQuadletSections(raw)
	for _, want := range []string{
		"LoadCredential=master-key:/etc/onshelf/master.key",
		"Environment=ONSHELF_MASTER_KEY_FILE=%d/master-key",
	} {
		if !containsLine(sections["Service"], want) {
			t.Fatalf("examples/onshelf.service [Service] missing %q: %v", want, sections["Service"])
		}
	}
	for _, line := range sections["Service"] {
		if strings.Contains(line, "ONSHELF_MASTER_KEY_BASE64") {
			t.Fatalf("examples/onshelf.service must not set both master key sources: %q", line)
		}
	}
	if !strings.Contains(raw, "out-of-band") || !strings.Contains(raw, "/etc/onshelf/master.key") {
		t.Fatal("examples/onshelf.service comments must document out-of-band provisioning of /etc/onshelf/master.key")
	}
}

func assertCloudMasterKeyTemplates(t *testing.T) {
	t.Helper()

	flyBytes, err := os.ReadFile("examples/fly.toml")
	if err != nil {
		t.Fatalf("read examples/fly.toml: %v", err)
	}
	flyRaw := string(flyBytes)
	if !strings.Contains(flyRaw, "fly secrets set ONSHELF_MASTER_KEY_BASE64=") || !strings.Contains(flyRaw, "out-of-band") {
		t.Fatal("examples/fly.toml must document out-of-band fly secrets set ONSHELF_MASTER_KEY_BASE64")
	}
	for _, line := range strings.Split(flyRaw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "ONSHELF_MASTER_KEY_BASE64") || strings.Contains(trimmed, "ONSHELF_MASTER_KEY_FILE") {
			t.Fatalf("examples/fly.toml must not commit master key env var in active config: %q", trimmed)
		}
	}

	railwayBytes, err := os.ReadFile("examples/railway.json")
	if err != nil {
		t.Fatalf("read examples/railway.json: %v", err)
	}
	var railway struct {
		Services struct {
			OnShelf struct {
				Variables map[string]string `json:"variables"`
			} `json:"onshelf"`
		} `json:"services"`
	}
	if err := json.Unmarshal(railwayBytes, &railway); err != nil {
		t.Fatalf("parse examples/railway.json: %v", err)
	}
	if val, ok := railway.Services.OnShelf.Variables["ONSHELF_MASTER_KEY_BASE64"]; !ok || val != "" {
		t.Fatalf("examples/railway.json ONSHELF_MASTER_KEY_BASE64 must be present with empty value (no committed key), got ok=%v val=%q", ok, val)
	}
	if _, ok := railway.Services.OnShelf.Variables["ONSHELF_MASTER_KEY_FILE"]; ok {
		t.Fatal("examples/railway.json must not set both master key sources")
	}

	renderBytes, err := os.ReadFile("examples/render.yaml")
	if err != nil {
		t.Fatalf("read examples/render.yaml: %v", err)
	}
	renderRaw := string(renderBytes)
	if !strings.Contains(renderRaw, "key: ONSHELF_MASTER_KEY_BASE64\n        sync: false") || !strings.Contains(renderRaw, "out-of-band") {
		t.Fatal("examples/render.yaml must declare ONSHELF_MASTER_KEY_BASE64 with sync: false and out-of-band comment")
	}
	if strings.Contains(renderRaw, "ONSHELF_MASTER_KEY_FILE") {
		t.Fatal("examples/render.yaml must not set both master key sources")
	}
}

func TestDevQuadletOperatorEnvContract(t *testing.T) {
	t.Parallel()

	assertQuadletContract(t, "onshelf-dev.container", devOperatorEnvFile, "/home/jduncan/onshelf-dev-data", "8090", expectedDevImageLine, "onshelf-dev-master-key")

	example, err := os.ReadFile("examples/onshelf.container")
	if err != nil {
		t.Fatalf("read examples/onshelf.container: %v", err)
	}
	exampleSections := parseQuadletSections(string(example))
	assertQuadletMasterKey(t, "examples/onshelf.container", string(example), exampleSections["Container"], "onshelf-master-key")
	for _, want := range []string{
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_BASE_URL",
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_URL",
		"PodmanArgs=--env=ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN",
	} {
		if !containsLine(exampleSections["Container"], want) {
			t.Fatalf("examples/onshelf.container missing %s: %v", want, exampleSections["Container"])
		}
	}
	for _, line := range exampleSections["Container"] {
		if strings.HasPrefix(line, "Environment=") {
			key := strings.SplitN(strings.TrimPrefix(line, "Environment="), "=", 2)[0]
			if key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_URL" || key == "ONSHELF_OPENWARNINGS_CONTRIBUTE_TOKEN" {
				t.Fatalf("examples/onshelf.container operator setting %q must not be hardcoded in Quadlet", line)
			}
		}
	}

	assertComposeMasterKeyContract(t)
	assertSystemdMasterKeyContract(t)
	assertCloudMasterKeyTemplates(t)

	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	if !strings.Contains(string(readme), operatorEnvFile) || !strings.Contains(string(readme), "0600") {
		t.Fatalf("README.md must document %s and mode 0600", operatorEnvFile)
	}
}
