package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type TestRef struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

type BenchBudget struct {
	Name      string  `json:"name"`
	MaxNS     float64 `json:"max_ns_per_op"`
	MaxAllocs float64 `json:"max_allocs_per_op"`
}

type Matrix struct {
	SchemaVersion int                  `json:"schema_version"`
	Capabilities  map[string][]TestRef `json:"capabilities"`
	Operations    map[string][]TestRef `json:"operations"`
	Benchmarks    []BenchBudget        `json:"benchmarks"`
}

type AnchorResult struct {
	TestRef
	Status string `json:"status"`
}

type AreaResult struct {
	Status  string         `json:"status"`
	Anchors []AnchorResult `json:"anchors"`
}

type TestResult struct {
	Status             string                `json:"status"`
	Capabilities       map[string]AreaResult `json:"capabilities"`
	Operations         map[string]AreaResult `json:"operations"`
	Skipped            []TestRef             `json:"skipped,omitempty"`
	Failed             []TestRef             `json:"failed,omitempty"`
	IncompletePackages []string              `json:"incomplete_packages,omitempty"`
}

type testState struct{ run, pass, fail, skip bool }

type Host struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPU  string `json:"cpu"`
	Go   string `json:"go"`
}

type BenchSample struct {
	NS     float64 `json:"ns_per_op"`
	Bytes  float64 `json:"bytes_per_op"`
	Allocs float64 `json:"allocs_per_op"`
}

type BenchResult struct {
	Name         string        `json:"name"`
	Status       string        `json:"status"`
	MaxNS        float64       `json:"max_ns_per_op"`
	MaxAllocs    float64       `json:"max_allocs_per_op"`
	MedianNS     float64       `json:"median_ns_per_op"`
	MedianAllocs float64       `json:"median_allocs_per_op"`
	Samples      []BenchSample `json:"samples"`
}

type PerfResult struct {
	Status     string        `json:"status"`
	Host       Host          `json:"host"`
	Benchmarks []BenchResult `json:"benchmarks"`
}

func validateMatrix(manifestBytes []byte, matrix Matrix) error {
	var manifest struct {
		Capabilities []struct {
			ID string `json:"id"`
		} `json:"capabilities"`
		Operations map[string]json.RawMessage `json:"operations"`
	}
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if matrix.SchemaVersion != 1 || len(matrix.Benchmarks) == 0 {
		return fmt.Errorf("unsupported or empty verification matrix")
	}
	capabilities := make(map[string]bool, len(manifest.Capabilities))
	for _, item := range manifest.Capabilities {
		if item.ID == "" || capabilities[item.ID] {
			return fmt.Errorf("duplicate or empty manifest capability %q", item.ID)
		}
		capabilities[item.ID] = true
	}
	if err := validateAreas("capability", capabilities, matrix.Capabilities); err != nil {
		return err
	}
	operations := make(map[string]bool, len(manifest.Operations))
	for name := range manifest.Operations {
		operations[name] = true
	}
	if err := validateAreas("operation", operations, matrix.Operations); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, bench := range matrix.Benchmarks {
		if bench.Name == "" || seen[bench.Name] || !finite(bench.MaxNS) || !finite(bench.MaxAllocs) || bench.MaxNS <= 0 || bench.MaxAllocs < 0 {
			return fmt.Errorf("invalid or duplicate benchmark budget %q", bench.Name)
		}
		seen[bench.Name] = true
	}
	return nil
}

func validateAreas(kind string, manifest map[string]bool, matrix map[string][]TestRef) error {
	for name := range manifest {
		refs, ok := matrix[name]
		if !ok || len(refs) == 0 {
			return fmt.Errorf("missing %s %q in verification matrix", kind, name)
		}
		seen := map[TestRef]bool{}
		for _, ref := range refs {
			if ref.Package == "" || !strings.HasPrefix(ref.Test, "Test") || seen[ref] {
				return fmt.Errorf("invalid or duplicate %s anchor %q/%q", kind, name, ref.Test)
			}
			seen[ref] = true
		}
	}
	for name := range matrix {
		if !manifest[name] {
			return fmt.Errorf("obsolete %s %q in verification matrix", kind, name)
		}
	}
	return nil
}

func evaluateTests(reader io.Reader, matrix Matrix) (TestResult, error) {
	type event struct {
		Action  string `json:"Action"`
		Package string `json:"Package"`
		Test    string `json:"Test"`
	}
	states := map[TestRef]testState{}
	packagePassed := map[string]bool{}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var item event
		if err := json.Unmarshal(scanner.Bytes(), &item); err != nil {
			return TestResult{}, fmt.Errorf("invalid Go test JSON: %w", err)
		}
		if item.Package == "" || item.Action == "" {
			return TestResult{}, fmt.Errorf("incomplete Go test JSON event")
		}
		if item.Test == "" {
			if item.Action == "pass" {
				packagePassed[item.Package] = true
			}
			continue
		}
		ref := TestRef{Package: item.Package, Test: item.Test}
		current := states[ref]
		switch item.Action {
		case "run":
			current.run = true
		case "pass":
			current.pass = true
		case "fail":
			current.fail = true
		case "skip":
			current.skip = true
		}
		states[ref] = current
	}
	if err := scanner.Err(); err != nil {
		return TestResult{}, err
	}
	result := TestResult{Status: "passed", Capabilities: map[string]AreaResult{}, Operations: map[string]AreaResult{}}
	for ref, state := range states {
		if state.skip {
			result.Skipped = append(result.Skipped, ref)
		}
		if state.fail {
			result.Failed = append(result.Failed, ref)
			result.Status = "failed"
		}
	}
	sortRefs := func(refs []TestRef) {
		slices.SortFunc(refs, func(a, b TestRef) int { return strings.Compare(a.Package+"/"+a.Test, b.Package+"/"+b.Test) })
	}
	sortRefs(result.Skipped)
	sortRefs(result.Failed)
	for name, refs := range matrix.Capabilities {
		area := evaluateArea(refs, states)
		result.Capabilities[name] = area
		if area.Status != "passed" {
			result.Status = "failed"
		}
	}
	for name, refs := range matrix.Operations {
		area := evaluateArea(refs, states)
		result.Operations[name] = area
		if area.Status != "passed" {
			result.Status = "failed"
		}
	}
	neededPackages := map[string]bool{}
	for _, group := range []map[string][]TestRef{matrix.Capabilities, matrix.Operations} {
		for _, refs := range group {
			for _, ref := range refs {
				neededPackages[ref.Package] = true
			}
		}
	}
	for name := range neededPackages {
		if !packagePassed[name] {
			result.IncompletePackages = append(result.IncompletePackages, name)
			result.Status = "failed"
		}
	}
	slices.Sort(result.IncompletePackages)
	return result, nil
}

func evaluateArea(refs []TestRef, states map[TestRef]testState) AreaResult {
	area := AreaResult{Status: "passed"}
	for _, ref := range refs {
		state := states[ref]
		status := "missing"
		switch {
		case state.fail:
			status = "failed"
		case state.skip:
			status = "skipped"
		case state.run && state.pass:
			status = "passed"
		case state.run:
			status = "unfinished"
		}
		if status != "passed" && statusPriority(status) > statusPriority(area.Status) {
			area.Status = status
		}
		area.Anchors = append(area.Anchors, AnchorResult{TestRef: ref, Status: status})
	}
	return area
}

func statusPriority(status string) int {
	switch status {
	case "failed":
		return 4
	case "skipped":
		return 3
	case "unfinished":
		return 2
	case "missing":
		return 1
	default:
		return 0
	}
}

func finite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

var benchCPU = regexp.MustCompile(`-\d+$`)

func evaluateBenchmarks(reader io.Reader, matrix Matrix, host Host) (PerfResult, error) {
	selected := make(map[string]BenchBudget, len(matrix.Benchmarks))
	for _, budget := range matrix.Benchmarks {
		selected[budget.Name] = budget
	}
	samples := make(map[string][]BenchSample, len(selected))
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "Benchmark") {
			continue
		}
		name := benchCPU.ReplaceAllString(fields[0], "")
		if _, ok := selected[name]; !ok {
			continue
		}
		if len(fields) < 8 || fields[3] != "ns/op" || fields[5] != "B/op" || fields[7] != "allocs/op" {
			return PerfResult{}, fmt.Errorf("malformed selected benchmark %q", name)
		}
		ns, errNS := strconv.ParseFloat(fields[2], 64)
		bytes, errBytes := strconv.ParseFloat(fields[4], 64)
		allocs, errAllocs := strconv.ParseFloat(fields[6], 64)
		if errNS != nil || errBytes != nil || errAllocs != nil || !finite(ns) || !finite(bytes) || !finite(allocs) || ns <= 0 || bytes < 0 || allocs < 0 {
			return PerfResult{}, fmt.Errorf("invalid selected benchmark values for %q", name)
		}
		samples[name] = append(samples[name], BenchSample{NS: ns, Bytes: bytes, Allocs: allocs})
	}
	if err := scanner.Err(); err != nil {
		return PerfResult{}, err
	}
	calibrated := host.OS == "darwin" && host.Arch == "arm64" && host.CPU == "Apple M1 Pro" && host.Go == "go1.26.0"
	result := PerfResult{Status: "passed_local", Host: host}
	if !calibrated {
		result.Status = "uncalibrated"
	}
	for _, budget := range matrix.Benchmarks {
		values := samples[budget.Name]
		bench := BenchResult{Name: budget.Name, MaxNS: budget.MaxNS, MaxAllocs: budget.MaxAllocs, Samples: values, Status: "passed"}
		if len(values) != 5 {
			bench.Status = "missing_samples"
			result.Status = "failed"
		} else {
			ns := make([]float64, 5)
			allocs := make([]float64, 5)
			for i, value := range values {
				ns[i], allocs[i] = value.NS, value.Allocs
			}
			slices.Sort(ns)
			slices.Sort(allocs)
			bench.MedianNS, bench.MedianAllocs = ns[2], allocs[2]
			if calibrated && (bench.MedianNS > budget.MaxNS || bench.MedianAllocs > budget.MaxAllocs) {
				bench.Status = "over_budget"
				result.Status = "failed"
			} else if !calibrated {
				bench.Status = "uncalibrated"
			}
		}
		result.Benchmarks = append(result.Benchmarks, bench)
	}
	return result, nil
}
