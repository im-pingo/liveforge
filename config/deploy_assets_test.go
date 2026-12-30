package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var deployCredentialEnv = map[string]string{
	"LIVEFORGE_API_TOKEN":        "lf_deploy_test_api_token_0123456789",
	"LIVEFORGE_CONSOLE_PASSWORD": "deploy-test-console-password",
	"LIVEFORGE_PUBLISH_SECRET":   "deploy-test-publish-secret-0123456789",
	"LIVEFORGE_SUBSCRIBE_SECRET": "deploy-test-subscribe-secret-0123456789",
}

func setDeployCredentialEnv(t *testing.T) {
	t.Helper()
	for key, value := range deployCredentialEnv {
		t.Setenv(key, value)
	}
}

func assertHardenedDeployConfig(t *testing.T, name string, cfg *Config, dataPrefix string) {
	t.Helper()
	if cfg.Server.Name != "liveforge" {
		t.Errorf("%s server.name = %q, want liveforge", name, cfg.Server.Name)
	}
	if !cfg.API.Enabled || cfg.API.Listen != ":8090" {
		t.Errorf("%s api = %+v, want enabled on :8090", name, cfg.API)
	}
	if cfg.API.Auth.BearerToken != deployCredentialEnv["LIVEFORGE_API_TOKEN"] {
		t.Errorf("%s api.auth.bearer_token = %q, want the expanded LIVEFORGE_API_TOKEN", name, cfg.API.Auth.BearerToken)
	}
	if cfg.API.Console.Username != "admin" || cfg.API.Console.Password != deployCredentialEnv["LIVEFORGE_CONSOLE_PASSWORD"] {
		t.Errorf("%s api.console = %+v, want admin with the expanded LIVEFORGE_CONSOLE_PASSWORD", name, cfg.API.Console)
	}
	if !cfg.Auth.Enabled || cfg.Auth.Publish.Mode != "token" || cfg.Auth.Subscribe.Mode != "token" {
		t.Errorf("%s auth = %+v, want enabled token publish and subscribe", name, cfg.Auth)
	}
	if cfg.Auth.Publish.Token.Secret != deployCredentialEnv["LIVEFORGE_PUBLISH_SECRET"] {
		t.Errorf("%s auth.publish.token.secret = %q, want the expanded LIVEFORGE_PUBLISH_SECRET", name, cfg.Auth.Publish.Token.Secret)
	}
	if cfg.Auth.Subscribe.Token.Secret != deployCredentialEnv["LIVEFORGE_SUBSCRIBE_SECRET"] {
		t.Errorf("%s auth.subscribe.token.secret = %q, want the expanded LIVEFORGE_SUBSCRIBE_SECRET", name, cfg.Auth.Subscribe.Token.Secret)
	}
	if !cfg.RTMP.Enabled || !cfg.RTSP.Enabled || !cfg.HTTP.Enabled || !cfg.WebRTC.Enabled || !cfg.SRT.Enabled {
		t.Errorf("%s core media listeners are not all enabled", name)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.Listen != ":9090" || cfg.Metrics.Path != "/metrics" {
		t.Errorf("%s metrics = %+v, want enabled on :9090 /metrics", name, cfg.Metrics)
	}
	if !strings.HasPrefix(cfg.API.Audit.Path, dataPrefix) {
		t.Errorf("%s api.audit.path = %q, want a path under %s", name, cfg.API.Audit.Path, dataPrefix)
	}
	if strings.Contains(cfg.API.Auth.BearerToken, "${") || strings.Contains(cfg.API.Console.Password, "${") {
		t.Errorf("%s credentials still contain unexpanded placeholders", name)
	}
}

func TestDeployComposeConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	cfg, err := Load(filepath.Join("..", "deploy", "compose", "liveforge.yaml"))
	if err != nil {
		t.Fatalf("Load deploy/compose/liveforge.yaml: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/compose", cfg, "/data")

	raw, err := os.ReadFile(filepath.Join("..", "deploy", "compose", "docker-compose.yaml"))
	if err != nil {
		t.Fatalf("read deploy/compose/docker-compose.yaml: %v", err)
	}
	var compose struct {
		Services map[string]struct {
			User         string   `yaml:"user"`
			ReadOnly     bool     `yaml:"read_only"`
			CapDrop      []string `yaml:"cap_drop"`
			SecurityOpt  []string `yaml:"security_opt"`
			Healthcheck  struct {
				Test []string `yaml:"test"`
			} `yaml:"healthcheck"`
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatalf("parse deploy/compose/docker-compose.yaml: %v", err)
	}
	svc, ok := compose.Services["liveforge"]
	if !ok {
		t.Fatal("deploy/compose/docker-compose.yaml has no liveforge service")
	}
	if svc.User != "10001:10001" {
		t.Errorf("compose user = %q, want 10001:10001", svc.User)
	}
	if !svc.ReadOnly {
		t.Error("compose liveforge service must set read_only: true")
	}
	if len(svc.CapDrop) != 1 || svc.CapDrop[0] != "ALL" {
		t.Errorf("compose cap_drop = %v, want [ALL]", svc.CapDrop)
	}
	if len(svc.SecurityOpt) != 1 || svc.SecurityOpt[0] != "no-new-privileges:true" {
		t.Errorf("compose security_opt = %v, want [no-new-privileges:true]", svc.SecurityOpt)
	}
	health := strings.Join(svc.Healthcheck.Test, " ")
	if !strings.Contains(health, "doctor") || !strings.Contains(health, "--skip-ports") {
		t.Errorf("compose healthcheck = %q, want liveforge doctor --skip-ports", health)
	}
	mountedConfig := false
	for _, volume := range svc.Volumes {
		if strings.Contains(volume, "/etc/liveforge/liveforge.yaml:ro") {
			mountedConfig = true
		}
	}
	if !mountedConfig {
		t.Errorf("compose volumes = %v, want a read-only /etc/liveforge/liveforge.yaml mount", svc.Volumes)
	}
}

func TestDeploySystemdConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	cfg, err := Load(filepath.Join("..", "deploy", "systemd", "liveforge.yaml.example"))
	if err != nil {
		t.Fatalf("Load deploy/systemd/liveforge.yaml.example: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/systemd", cfg, "/var/lib/liveforge")

	unit, err := os.ReadFile(filepath.Join("..", "deploy", "systemd", "liveforge.service"))
	if err != nil {
		t.Fatalf("read deploy/systemd/liveforge.service: %v", err)
	}
	text := string(unit)
	for _, want := range []string{
		"ExecStart=/usr/local/bin/liveforge -c /etc/liveforge/liveforge.yaml",
		"ExecReload=/bin/kill -HUP $MAINPID",
		"EnvironmentFile=-/etc/liveforge/liveforge.env",
		"User=liveforge",
		"NoNewPrivileges=true",
		"ProtectSystem=strict",
		"ProtectHome=true",
		"StateDirectory=liveforge",
		"Restart=on-failure",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("systemd unit is missing %q", want)
		}
	}
}

func TestDeployKubernetesManifestConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	raw, err := os.ReadFile(filepath.Join("..", "deploy", "k8s", "liveforge.yaml"))
	if err != nil {
		t.Fatalf("read deploy/k8s/liveforge.yaml: %v", err)
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	var kinds []string
	var configDoc string
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("parse deploy/k8s/liveforge.yaml: %v", err)
		}
		if len(doc) == 0 {
			continue
		}
		kind, _ := doc["kind"].(string)
		kinds = append(kinds, kind)
		if kind == "ConfigMap" {
			data, _ := doc["data"].(map[string]any)
			if text, ok := data["liveforge.yaml"].(string); ok {
				configDoc = text
			}
		}
	}
	for _, want := range []string{"Namespace", "Secret", "ConfigMap", "PersistentVolumeClaim", "Deployment", "ServiceAccount", "Service"} {
		found := false
		for _, kind := range kinds {
			if kind == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("deploy/k8s/liveforge.yaml has no %s document (found %v)", want, kinds)
		}
	}
	if configDoc == "" {
		t.Fatal("deploy/k8s/liveforge.yaml ConfigMap has no liveforge.yaml data")
	}
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err := os.WriteFile(path, []byte(configDoc), 0o600); err != nil {
		t.Fatalf("write ConfigMap config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load ConfigMap liveforge.yaml: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/k8s", cfg, "/data")
}

func TestHelmChartDefaultConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	chartDir := filepath.Join("..", "deploy", "helm", "liveforge")
	raw, err := os.ReadFile(filepath.Join(chartDir, "values.yaml"))
	if err != nil {
		t.Fatalf("read Helm values.yaml: %v", err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatalf("parse Helm values.yaml: %v", err)
	}
	defaultConfig, ok := values["defaultConfig"]
	if !ok {
		t.Fatal("Helm values.yaml has no defaultConfig")
	}
	rendered, err := yaml.Marshal(defaultConfig)
	if err != nil {
		t.Fatalf("marshal Helm defaultConfig: %v", err)
	}
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err := os.WriteFile(path, rendered, 0o600); err != nil {
		t.Fatalf("write Helm defaultConfig: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load Helm defaultConfig: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/helm", cfg, "/data")

	chartRaw, err := os.ReadFile(filepath.Join(chartDir, "Chart.yaml"))
	if err != nil {
		t.Fatalf("read Helm Chart.yaml: %v", err)
	}
	var chart struct {
		APIVersion string `yaml:"apiVersion"`
		Name       string `yaml:"name"`
		Version    string `yaml:"version"`
		AppVersion string `yaml:"appVersion"`
	}
	if err := yaml.Unmarshal(chartRaw, &chart); err != nil {
		t.Fatalf("parse Helm Chart.yaml: %v", err)
	}
	if chart.APIVersion != "v2" || chart.Name != "liveforge" || chart.Version == "" || chart.AppVersion == "" {
		t.Errorf("Helm Chart.yaml = %+v, want apiVersion v2 with name, version, and appVersion", chart)
	}
	for _, template := range []string{
		"_helpers.tpl", "configmap.yaml", "deployment.yaml", "ingress.yaml", "pvc.yaml",
		"secret.yaml", "service.yaml", "serviceaccount.yaml", "servicemonitor.yaml", "NOTES.txt",
	} {
		if _, err := os.Stat(filepath.Join(chartDir, "templates", template)); err != nil {
			t.Errorf("Helm chart is missing template %s: %v", template, err)
		}
	}
	for _, key := range []string{"image", "service", "ingress", "persistence", "secrets", "config"} {
		if _, ok := values[key]; !ok {
			t.Errorf("Helm values.yaml is missing %q", key)
		}
	}
}

func TestReleaseWorkflowSignsAndPublishesSBOMs(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"id-token: write",
		"sigstore/cosign-installer@",
		"cosign sign --yes",
		"cosign sign-blob --yes --bundle",
		"anchore/sbom-action@",
		"ghcr.io/im-pingo/liveforge-realtime-bot:${{ steps.tag.outputs.version }}",
		"liveforge-image.spdx.json",
		"liveforge-source.spdx.json",
		"SHA256SUMS",
		"softprops/action-gh-release@",
		"files: dist/*",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release workflow is missing %q", want)
		}
	}

	var workflow struct {
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			Steps []struct {
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	if workflow.Permissions["id-token"] != "write" {
		t.Errorf("release workflow permissions.id-token = %q, want write", workflow.Permissions["id-token"])
	}
	allowed := map[string]bool{
		"actions/checkout@v7":            true,
		"actions/setup-go@v7":            true,
		"docker/setup-buildx-action@v4":  true,
		"docker/login-action@v4":         true,
		"docker/build-push-action@v7":    true,
		"sigstore/cosign-installer@v4":   true,
		"anchore/sbom-action@v0":         true,
		"softprops/action-gh-release@v3": true,
	}
	usesRe := regexp.MustCompile(`^([^@]+@v\d+)`)
	seen := 0
	for jobName, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Uses == "" {
				continue
			}
			seen++
			major := usesRe.FindString(step.Uses)
			if major == "" || !allowed[major] {
				t.Errorf("release workflow job %s uses %q, which is not an allowed Node 24-compatible action major", jobName, step.Uses)
			}
		}
	}
	if seen == 0 {
		t.Fatal("release workflow has no action steps")
	}
}
