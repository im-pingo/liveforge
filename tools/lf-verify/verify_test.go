package main

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
)

func sampleMatrix() Matrix {
	return Matrix{
		SchemaVersion: 1,
		Capabilities:  map[string][]TestRef{"rtmp": {{Package: "example/rtmp", Test: "TestRTMP"}}},
		Operations:    map[string][]TestRef{"console": {{Package: "example/api", Test: "TestConsole"}}},
		Benchmarks:    []BenchBudget{{Name: "BenchmarkIngress", MaxNS: 100, MaxAllocs: 2}},
	}
}

func TestValidateMatrixRejectsManifestDrift(t *testing.T) {
	manifest := []byte(`{"capabilities":[{"id":"rtmp"},{"id":"rtsp"}],"operations":{"console":{}}}`)
	if err := validateMatrix(manifest, sampleMatrix()); err == nil || !strings.Contains(err.Error(), "rtsp") {
		t.Fatalf("missing capability was accepted: %v", err)
	}
	manifest = []byte(`{"capabilities":[{"id":"rtmp"}],"operations":{"console":{}}}`)
	if err := validateMatrix(manifest, sampleMatrix()); err != nil {
		t.Fatalf("matching matrix rejected: %v", err)
	}
}

// TestCheckedInMatrixMatchesManifest keeps the embedded matrix in step with
// agent-manifest.json, so a new capability or operation without an anchor fails
// here instead of only when lf-verify runs.
func TestCheckedInMatrixMatchesManifest(t *testing.T) {
	manifest, err := os.ReadFile("../../agent-manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var matrix Matrix
	if err := json.Unmarshal(matrixBytes, &matrix); err != nil {
		t.Fatalf("embedded matrix: %v", err)
	}
	if err := validateMatrix(manifest, matrix); err != nil {
		t.Fatalf("embedded matrix does not match agent-manifest.json: %v", err)
	}
}

func TestEvaluateTestsRequiresObservedPass(t *testing.T) {
	const events = `{"Action":"run","Package":"example/rtmp","Test":"TestRTMP"}
{"Action":"skip","Package":"example/rtmp","Test":"TestRTMP"}
{"Action":"run","Package":"example/api","Test":"TestConsole"}
`
	result, err := evaluateTests(strings.NewReader(events), sampleMatrix())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "failed" || result.Capabilities["rtmp"].Status != "skipped" || result.Operations["console"].Status != "unfinished" {
		t.Fatalf("skipped or unfinished anchors accepted: %+v", result)
	}
	const passed = `{"Action":"run","Package":"example/rtmp","Test":"TestRTMP"}
{"Action":"pass","Package":"example/rtmp","Test":"TestRTMP"}
{"Action":"pass","Package":"example/rtmp"}
{"Action":"run","Package":"example/api","Test":"TestConsole"}
{"Action":"pass","Package":"example/api","Test":"TestConsole"}
{"Action":"pass","Package":"example/api"}
`
	result, err = evaluateTests(strings.NewReader(passed), sampleMatrix())
	if err != nil || result.Status != "passed" {
		t.Fatalf("passing anchors rejected: %+v, %v", result, err)
	}
	result, err = evaluateTests(strings.NewReader(strings.Replace(passed, "{\"Action\":\"pass\",\"Package\":\"example/api\"}\n", "", 1)), sampleMatrix())
	if err != nil || result.Status != "failed" {
		t.Fatalf("missing package completion accepted: %+v, %v", result, err)
	}
}

func TestEvaluateTestsRejectsMissingAndMalformedEvidence(t *testing.T) {
	result, err := evaluateTests(strings.NewReader(`{"Action":"pass","Package":"example/rtmp","Test":"TestRTMP"}`), sampleMatrix())
	if err != nil || result.Status != "failed" || result.Operations["console"].Status != "missing" {
		t.Fatalf("missing anchor accepted: %+v, %v", result, err)
	}
	if _, err := evaluateTests(strings.NewReader("broken\n"), sampleMatrix()); err == nil {
		t.Fatal("malformed JSON evidence accepted")
	}
}

func TestEvaluateBenchmarksUsesMedianAndRejectsMissingSamples(t *testing.T) {
	matrix := sampleMatrix()
	good := strings.Join([]string{
		"BenchmarkIngress-10 1000 90 ns/op 8 B/op 1 allocs/op",
		"BenchmarkIngress-10 1000 95 ns/op 8 B/op 1 allocs/op",
		"BenchmarkIngress-10 1000 100 ns/op 8 B/op 1 allocs/op",
		"BenchmarkIngress-10 1000 102 ns/op 8 B/op 1 allocs/op",
		"BenchmarkIngress-10 1000 110 ns/op 8 B/op 1 allocs/op",
	}, "\n")
	host := Host{OS: "darwin", Arch: "arm64", CPU: "Apple M1 Pro", Go: "go1.26.0"}
	result, err := evaluateBenchmarks(strings.NewReader(good), matrix, host)
	if err != nil || result.Status != "passed_local" || result.Benchmarks[0].MedianNS != 100 {
		t.Fatalf("median evaluation wrong: %+v, %v", result, err)
	}
	result, err = evaluateBenchmarks(strings.NewReader(strings.Replace(good, "100 ns/op", "101 ns/op", 1)), matrix, host)
	if err != nil || result.Status != "failed" {
		t.Fatalf("slow median accepted: %+v, %v", result, err)
	}
	result, err = evaluateBenchmarks(strings.NewReader(strings.Replace(good, "1 allocs/op", "3 allocs/op", 5)), matrix, host)
	if err != nil || result.Status != "failed" {
		t.Fatalf("allocation regression accepted: %+v, %v", result, err)
	}
	result, err = evaluateBenchmarks(strings.NewReader(strings.TrimSuffix(good, "BenchmarkIngress-10 1000 110 ns/op 8 B/op 1 allocs/op")), matrix, host)
	if err != nil || result.Status != "failed" {
		t.Fatalf("missing sample accepted: %+v, %v", result, err)
	}
	result, err = evaluateBenchmarks(strings.NewReader(good), matrix, Host{OS: "linux", Arch: "amd64", CPU: "Other", Go: "go1.26.0"})
	if err != nil || result.Status != "uncalibrated" {
		t.Fatalf("foreign host was calibrated: %+v, %v", result, err)
	}
}

func TestEvaluateBenchmarksRejectsMalformedSelectedLine(t *testing.T) {
	_, err := evaluateBenchmarks(strings.NewReader("BenchmarkIngress-10 1000 invalid ns/op\n"), sampleMatrix(), Host{})
	if err == nil {
		t.Fatal("malformed selected benchmark was accepted")
	}
	_, err = evaluateBenchmarks(strings.NewReader("BenchmarkIngress-10 1000 NaN ns/op 8 B/op 1 allocs/op\n"), sampleMatrix(), Host{})
	if err == nil {
		t.Fatal("non-finite benchmark was accepted")
	}
}

func TestValidateMatrixRejectsNonFiniteBudget(t *testing.T) {
	matrix := sampleMatrix()
	// JSON cannot encode NaN, but a programmatic caller still must reject it.
	matrix.Benchmarks[0].MaxNS = math.NaN()
	manifest := []byte(`{"capabilities":[{"id":"rtmp"}],"operations":{"console":{}}}`)
	if err := validateMatrix(manifest, matrix); err == nil {
		t.Fatal("non-finite budget accepted")
	}
}

func TestEvaluateAreaPreservesFailurePriority(t *testing.T) {
	refs := []TestRef{{Package: "example/a", Test: "TestA"}, {Package: "example/b", Test: "TestB"}}
	states := map[TestRef]testState{refs[0]: {run: true, fail: true}}
	if got := evaluateArea(refs, states); got.Status != "failed" {
		t.Fatalf("failure hidden by missing anchor: %+v", got)
	}
}
