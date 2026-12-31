package config

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestModuleDevelopmentDocumentContract(t *testing.T) {
	text := readEditionDoc(t, "docs", "recipes", "module-development.md")
	requireEditionPhrases(t, "docs/recipes/module-development.md",
		text,
		"core.Module",
		"Name() string",
		"Init(s *core.Server) error",
		"Hooks() []core.HookRegistration",
		"Close() error",
		"RegisterModule",
		"HookSync",
		"HookAsync",
		"Priority",
		"Consumer",
		"Reloadable",
		"ReloadPreparer",
		"ConfigApplied",
		"EndpointProvider",
		"RegisterAPIHandler",
		"WithAPIPermission",
		"WithSelfAuthentication",
		"examples/modules/logpublisher",
		"no out-of-tree plugin loading",
		"go test ./examples/modules/...",
	)
}

func TestShowcaseDocumentContract(t *testing.T) {
	text := readEditionDoc(t, "docs", "showcase.md")
	requireEditionPhrases(t, "docs/showcase.md",
		text,
		"Reference patterns",
		"not customer deployments",
		"Live commerce",
		"GB28181",
		"AI content pipeline",
		"Agent operations",
		"Multi-tenant",
		"Restream and playout",
		"examples/demo-site/README.md",
		"docs/recipes/mcp-gateway.md",
		"docs/recipes/ai-participant.md",
		"docs/recipes/alarm-enrichment.md",
		"docs/recipes/restream.md",
		"docs/recipes/billing.md",
	)
}

func TestDemoSiteContract(t *testing.T) {
	html := readEditionDoc(t, "examples", "demo-site", "index.html")
	requireEditionPhrases(t, "examples/demo-site/index.html",
		html,
		"liveforge-player.js",
		"hls.min.js",
		"mpegts.min.js",
		"LiveForgePlayer.create",
		"httpBase",
		"webrtcBase",
		"streamKey",
		"127.0.0.1",
	)
	if strings.Contains(html, "https://") {
		t.Error("examples/demo-site/index.html must not reference hosted or remote URLs")
	}
	urlPattern := regexp.MustCompile(`http://[^"'\s<]+`)
	for _, raw := range urlPattern.FindAllString(html, -1) {
		if !strings.HasPrefix(raw, "http://127.0.0.1") && !strings.HasPrefix(raw, "http://localhost") {
			t.Errorf("examples/demo-site/index.html references a non-local URL %q", raw)
		}
	}
	readme := readEditionDoc(t, "examples", "demo-site", "README.md")
	requireEditionPhrases(t, "examples/demo-site/README.md",
		readme,
		"python3 -m http.server",
		"examples/demo-site",
		"docs/showcase.md",
		"local development",
		"not a hosted demo",
	)
}

func TestExampleModuleContract(t *testing.T) {
	module := readEditionDoc(t, "examples", "modules", "logpublisher", "module.go")
	requireEditionPhrases(t, "examples/modules/logpublisher/module.go",
		module,
		"func (m *Module) Name() string",
		"func (m *Module) Init(s *core.Server) error",
		"func (m *Module) Hooks() []core.HookRegistration",
		"func (m *Module) Close() error",
		"s.RegisterAPIHandler(",
		`core.WithAPIPermission("server:read"`,
		"core.EventPublish",
		"core.EventPublishStop",
		"core.HookSync",
		"core.HookAsync",
		"Consumer:",
	)
	testFile := readEditionDoc(t, "examples", "modules", "logpublisher", "module_test.go")
	requireEditionPhrases(t, "examples/modules/logpublisher/module_test.go",
		testFile,
		"core.NewServer(",
		"RegisterModule(",
		".Init()",
		".Emit(",
	)
	readme := readEditionDoc(t, "examples", "modules", "logpublisher", "README.md")
	requireEditionPhrases(t, "examples/modules/logpublisher/README.md",
		readme,
		"examples/modules/logpublisher",
		"docs/recipes/module-development.md",
	)
	index := readEditionDoc(t, "examples", "modules", "README.md")
	requireEditionPhrases(t, "examples/modules/README.md",
		index,
		"logpublisher",
		"docs/recipes/module-development.md",
	)
}

func TestJapaneseDocumentationContract(t *testing.T) {
	readme := readEditionDoc(t, "README.ja.md")
	requireEditionPhrases(t, "README.ja.md",
		readme,
		"[README.md](README.md)",
		"[README.zh-CN.md](README.zh-CN.md)",
		"docs/ja/README.md",
		"docs/zh-CN/README.md",
		"ROADMAP.md",
		"docs/editions.md",
		"docs/releases.md",
		"CHANGELOG.md",
		"configs/liveforge.yaml",
		"admin",
		"MIT",
	)
	index := readEditionDoc(t, "docs", "ja", "README.md")
	requireEditionPhrases(t, "docs/ja/README.md",
		index,
		"../../README.ja.md",
		"../README.md",
		"quickstart.md",
		"../recipes/",
		"../zh-CN/README.md",
		"../showcase.md",
	)
	quickstart := readEditionDoc(t, "docs", "ja", "quickstart.md")
	requireEditionPhrases(t, "docs/ja/quickstart.md",
		quickstart,
		"http://localhost:8090/watch/live/demo",
		"http://localhost:8090/console",
		"ffmpeg",
		"admin",
		"configs/liveforge.yaml",
		"examples/ai-backends/",
		"../recipes/watch-embed-player.md",
	)
}

func TestEcosystemDocsAreLinked(t *testing.T) {
	cases := []struct {
		file    []string
		phrases []string
	}{
		{[]string{"README.md"}, []string{"README.ja.md", "docs/showcase.md", "docs/recipes/module-development.md", "examples/demo-site/README.md"}},
		{[]string{"docs", "README.md"}, []string{"ja/README.md", "showcase.md", "recipes/module-development.md"}},
		{[]string{"README.zh-CN.md"}, []string{"README.ja.md", "docs/showcase.md", "docs/recipes/module-development.md"}},
		{[]string{"docs", "zh-CN", "README.md"}, []string{"../ja/README.md", "../showcase.md", "../recipes/module-development.md"}},
		{[]string{"llms.txt"}, []string{"README.ja.md", "docs/showcase.md", "docs/recipes/module-development.md", "examples/demo-site/README.md"}},
		{[]string{"llms-full.txt"}, []string{"README.ja.md", "docs/showcase.md", "docs/recipes/module-development.md", "examples/demo-site/README.md"}},
		{[]string{"CHANGELOG.md"}, []string{"docs/recipes/module-development.md", "docs/showcase.md", "examples/demo-site/", "README.ja.md"}},
	}
	for _, tc := range cases {
		text := readEditionDoc(t, tc.file...)
		requireEditionPhrases(t, strings.Join(tc.file, "/"), text, tc.phrases...)
	}
}

func TestAgentManifestReferencesEcosystemDocs(t *testing.T) {
	raw := readEditionDoc(t, "agent-manifest.json")
	var manifest struct {
		SourceOfTruth map[string]string `json:"source_of_truth"`
		Recipes       []string          `json:"recipes"`
	}
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatalf("parse agent-manifest.json: %v", err)
	}
	want := map[string]string{
		"japanese_readme":    "README.ja.md",
		"japanese_docs":      "docs/ja/",
		"showcase":           "docs/showcase.md",
		"module_development": "docs/recipes/module-development.md",
		"demo_site":          "examples/demo-site/README.md",
	}
	for key, value := range want {
		if manifest.SourceOfTruth[key] != value {
			t.Errorf("source_of_truth[%q] = %q, want %q", key, manifest.SourceOfTruth[key], value)
		}
	}
	found := false
	for _, recipe := range manifest.Recipes {
		if recipe == "docs/recipes/module-development.md" {
			found = true
		}
	}
	if !found {
		t.Error("recipes is missing docs/recipes/module-development.md")
	}
}
