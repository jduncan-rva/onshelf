package deploy_test

import (
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

const (
	operatorEnvFile      = "/etc/onshelf/onshelf.env"
	devOperatorEnvFile   = "/etc/onshelf/onshelf-dev.env"
	expectedDevImageLine = "Image=apps.tail73a9d1.ts.net:5000/onshelf/onshelf-dev:latest"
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

func TestDevQuadletOperatorEnvContract(t *testing.T) {
	t.Parallel()

	assertQuadletContract(t, "onshelf-dev.container", devOperatorEnvFile, "/home/jduncan/onshelf-dev-data", "8090", expectedDevImageLine)

	example, err := os.ReadFile("examples/onshelf.container")
	if err != nil {
		t.Fatalf("read examples/onshelf.container: %v", err)
	}
	exampleSections := parseQuadletSections(string(example))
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

	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	if !strings.Contains(string(readme), operatorEnvFile) || !strings.Contains(string(readme), "0600") {
		t.Fatalf("README.md must document %s and mode 0600", operatorEnvFile)
	}
}
