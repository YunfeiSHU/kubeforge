package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/evals"
)

func TestWriteReportBeforeFailure(t *testing.T) {
	dir := t.TempDir()
	opts := cliOptions{outputMD: filepath.Join(dir, "report.md"), outputJSON: filepath.Join(dir, "report.json")}
	r := &evals.BenchmarkReport{Results: []evals.TrialResult{{ScenarioID: "test", Passed: false}}}
	if !errors.Is(writeReport(opts, r, 1), errTrialFailed) {
		t.Fatal("failed trial was accepted")
	}
	for _, file := range []string{opts.outputMD, opts.outputJSON} {
		if info, err := os.Stat(file); err != nil || info.Size() == 0 {
			t.Fatalf("missing report %s", file)
		}
	}
	r.Stats.PassedTrials = 1
	r.Results[0].Passed = true
	if !errors.Is(writeReport(opts, r, 2), errTrialFailed) {
		t.Fatal("incomplete trial set was accepted")
	}
	if err := writeReport(opts, r, 1); err != nil {
		t.Fatal(err)
	}
	r.Results = append(r.Results, r.Results[0])
	r.Stats.PassedTrials = 2
	if !errors.Is(writeReport(opts, r, 2), errTrialFailed) {
		t.Fatal("duplicate accepted")
	}
	opts.outputMD = opts.outputJSON
	if writeReport(opts, r, 2) == nil {
		t.Fatal("overlapping paths accepted")
	}
}
