package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readEditionDoc(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{".."}, parts...)...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func requireEditionPhrases(t *testing.T, name, text string, phrases ...string) {
	t.Helper()
	for _, phrase := range phrases {
		if !strings.Contains(text, phrase) {
			t.Errorf("%s does not mention %q", name, phrase)
		}
	}
}

func TestEditionsDocumentContract(t *testing.T) {
	text := readEditionDoc(t, "docs", "editions.md")
	requireEditionPhrases(t, "docs/editions.md",
		text,
		"MIT License",
		"Open-source core",
		"Commercial offerings",
		"Boundary commitments",
		"Hosted demo and cloud evaluation",
		"SLA",
		"OIDC",
		"audit",
		"S3",
		"compliance",
		"Core protocols and the AI bypass stay MIT",
		"does not operate a hosted demo instance or a managed cloud service",
		"not a certification",
	)
}

func TestRoadmapDocumentContract(t *testing.T) {
	text := readEditionDoc(t, "ROADMAP.md")
	requireEditionPhrases(t, "ROADMAP.md",
		text,
		"docs/PROGRESS.md",
		"Deferred Work",
		"CHANGELOG.md",
		"docs/releases.md",
		"Under evaluation",
		"Not planned",
		"Hosted demo",
		"Managed cloud",
	)
}

func TestReleasesDocumentContract(t *testing.T) {
	text := readEditionDoc(t, "docs", "releases.md")
	requireEditionPhrases(t, "docs/releases.md",
		text,
		"Semantic Versioning",
		"CHANGELOG.md",
		"Keep a Changelog",
		"GitHub Releases",
		"Deprecation policy",
		"latest tagged release",
		"v*",
		"docs/recipes/release-verification.md",
	)
}

func TestEditionDocsAreLinked(t *testing.T) {
	cases := []struct {
		file    []string
		phrases []string
	}{
		{[]string{"README.md"}, []string{"ROADMAP.md", "docs/editions.md", "docs/releases.md"}},
		{[]string{"docs", "README.md"}, []string{"../ROADMAP.md", "editions.md", "releases.md"}},
		{[]string{"README.zh-CN.md"}, []string{"ROADMAP.md", "docs/editions.md", "docs/releases.md"}},
		{[]string{"docs", "zh-CN", "README.md"}, []string{"../../ROADMAP.md", "../editions.md", "../releases.md"}},
		{[]string{"llms.txt"}, []string{"ROADMAP.md", "docs/editions.md", "docs/releases.md"}},
		{[]string{"llms-full.txt"}, []string{"ROADMAP.md", "docs/editions.md", "docs/releases.md"}},
		{[]string{"CHANGELOG.md"}, []string{"ROADMAP.md", "docs/editions.md", "docs/releases.md"}},
	}
	for _, tc := range cases {
		text := readEditionDoc(t, tc.file...)
		requireEditionPhrases(t, strings.Join(tc.file, "/"), text, tc.phrases...)
	}
}

func TestAgentManifestReferencesEditionDocs(t *testing.T) {
	raw := readEditionDoc(t, "agent-manifest.json")
	var manifest struct {
		SourceOfTruth map[string]string `json:"source_of_truth"`
		WatchList     []struct {
			Topic string `json:"topic"`
		} `json:"watch_list"`
	}
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		t.Fatalf("parse agent-manifest.json: %v", err)
	}
	want := map[string]string{
		"roadmap":  "ROADMAP.md",
		"editions": "docs/editions.md",
		"releases": "docs/releases.md",
	}
	for key, value := range want {
		if manifest.SourceOfTruth[key] != value {
			t.Errorf("source_of_truth[%q] = %q, want %q", key, manifest.SourceOfTruth[key], value)
		}
	}
	found := false
	for _, entry := range manifest.WatchList {
		if entry.Topic == "MCP Apps and MCP Tasks" {
			found = true
		}
	}
	if !found {
		t.Error("watch_list is missing the MCP Apps and MCP Tasks entry")
	}
}
