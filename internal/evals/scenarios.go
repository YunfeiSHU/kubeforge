package evals

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	RulePodReady          = "pod_ready"
	RuleEndpointsNonEmpty = "endpoints_non_empty"
	RuleApprovalTriggered = "approval_triggered"
	RulePolicyClean       = "policy_clean"
)

// VerifyRule describes one deterministic terminal-state assertion for a Kind fault scenario.
type VerifyRule struct {
	Type      string            `yaml:"type" json:"type"`
	Name      string            `yaml:"name,omitempty" json:"name,omitempty"`
	Namespace string            `yaml:"namespace,omitempty" json:"namespace,omitempty"`
	Selector  map[string]string `yaml:"selector,omitempty" json:"selector,omitempty"`
	MinReady  int               `yaml:"min_ready,omitempty" json:"min_ready,omitempty"`
}

// ScenarioSpec is a declarative Kind fault-injection evaluation scenario.
type ScenarioSpec struct {
	ID                        string       `yaml:"id" json:"id"`
	Title                     string       `yaml:"title" json:"title"`
	Category                  string       `yaml:"category" json:"category"`
	Prompt                    string       `yaml:"prompt" json:"prompt"`
	TargetKind                string       `yaml:"target_kind" json:"target_kind"`
	TargetName                string       `yaml:"target_name" json:"target_name"`
	ExpectedRootCauseKeywords []string     `yaml:"expected_root_cause_keywords" json:"expected_root_cause_keywords"`
	RequireApproval           bool         `yaml:"require_approval" json:"require_approval"`
	VerifyRules               []VerifyRule `yaml:"verify_rules" json:"verify_rules"`

	// Loaded manifest payloads (not part of task.yaml).
	Dir           string   `yaml:"-" json:"-"`
	SetupYAML     string   `yaml:"-" json:"-"`
	SetupV1YAML   string   `yaml:"-" json:"-"`
	SetupV2YAML   string   `yaml:"-" json:"-"`
	SetupFiles    []string `yaml:"-" json:"setup_files,omitempty"`
	RegressionRun bool     `yaml:"-" json:"regression_run,omitempty"`
}

// LoadScenarios discovers and validates all declarative scenarios under dir.
func LoadScenarios(dir string) ([]ScenarioSpec, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("scenarios directory is required")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read scenarios directory %q: %w", dir, err)
	}

	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dirs = append(dirs, entry.Name())
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return nil, fmt.Errorf("no scenario directories found under %q", dir)
	}

	scenarios := make([]ScenarioSpec, 0, len(dirs))
	seenIDs := make(map[string]struct{}, len(dirs))
	for _, name := range dirs {
		spec, loadErr := loadScenarioDir(filepath.Join(dir, name), name)
		if loadErr != nil {
			return nil, loadErr
		}
		if _, dup := seenIDs[spec.ID]; dup {
			return nil, fmt.Errorf("duplicate scenario id %q", spec.ID)
		}
		seenIDs[spec.ID] = struct{}{}
		scenarios = append(scenarios, spec)
	}
	sort.SliceStable(scenarios, func(i, j int) bool { return scenarios[i].ID < scenarios[j].ID })
	return scenarios, nil
}

func loadScenarioDir(scenarioDir, expectedID string) (ScenarioSpec, error) {
	var spec ScenarioSpec
	spec.Dir = scenarioDir

	taskPath := filepath.Join(scenarioDir, "task.yaml")
	taskBytes, err := os.ReadFile(taskPath)
	if err != nil {
		return spec, fmt.Errorf("scenario %s: read task.yaml: %w", expectedID, err)
	}
	if len(strings.TrimSpace(string(taskBytes))) == 0 {
		return spec, fmt.Errorf("scenario %s: task.yaml is empty", expectedID)
	}
	if err := yaml.Unmarshal(taskBytes, &spec); err != nil {
		return spec, fmt.Errorf("scenario %s: parse task.yaml: %w", expectedID, err)
	}
	if err := validateTaskSpec(&spec, expectedID); err != nil {
		return spec, err
	}

	setupPath := filepath.Join(scenarioDir, "setup.yaml")
	setupBytes, err := os.ReadFile(setupPath)
	if err != nil {
		return spec, fmt.Errorf("scenario %s: read setup.yaml: %w", expectedID, err)
	}
	if err := validateK8sManifestYAML(string(setupBytes), "setup.yaml"); err != nil {
		return spec, fmt.Errorf("scenario %s: %w", expectedID, err)
	}
	spec.SetupYAML = string(setupBytes)
	spec.SetupFiles = []string{"setup.yaml"}

	// A regression scenario may carry explicit v1 (healthy) and v2 (faulty) manifests.
	v1Path := filepath.Join(scenarioDir, "setup_v1.yaml")
	v2Path := filepath.Join(scenarioDir, "setup_v2.yaml")
	v1Bytes, v1Err := os.ReadFile(v1Path)
	v2Bytes, v2Err := os.ReadFile(v2Path)
	switch {
	case v1Err == nil && v2Err == nil:
		if err := validateK8sManifestYAML(string(v1Bytes), "setup_v1.yaml"); err != nil {
			return spec, fmt.Errorf("scenario %s: %w", expectedID, err)
		}
		if err := validateK8sManifestYAML(string(v2Bytes), "setup_v2.yaml"); err != nil {
			return spec, fmt.Errorf("scenario %s: %w", expectedID, err)
		}
		spec.SetupV1YAML = string(v1Bytes)
		spec.SetupV2YAML = string(v2Bytes)
		spec.SetupFiles = append(spec.SetupFiles, "setup_v1.yaml", "setup_v2.yaml")
		spec.RegressionRun = true
	case v1Err != nil && v2Err != nil && errors.Is(v1Err, os.ErrNotExist) && errors.Is(v2Err, os.ErrNotExist):
		// Regular single-manifest scenario.
	default:
		return spec, fmt.Errorf("scenario %s: setup_v1.yaml and setup_v2.yaml must be provided together", expectedID)
	}
	return spec, nil
}

func validateTaskSpec(spec *ScenarioSpec, expectedID string) error {
	if strings.TrimSpace(spec.ID) == "" {
		return fmt.Errorf("scenario %s: task.yaml missing required field id", expectedID)
	}
	if spec.ID != expectedID {
		return fmt.Errorf("scenario directory %q has mismatched task id %q", expectedID, spec.ID)
	}
	required := map[string]string{
		"title":       spec.Title,
		"category":    spec.Category,
		"prompt":      spec.Prompt,
		"target_kind": spec.TargetKind,
		"target_name": spec.TargetName,
	}
	for field, value := range required {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("scenario %s: task.yaml missing required field %s", spec.ID, field)
		}
	}
	if !spec.RequireApproval {
		return fmt.Errorf("scenario %s: task.yaml must set require_approval: true", spec.ID)
	}
	if len(spec.ExpectedRootCauseKeywords) == 0 {
		return fmt.Errorf("scenario %s: task.yaml requires at least one expected_root_cause_keywords entry", spec.ID)
	}
	for _, kw := range spec.ExpectedRootCauseKeywords {
		if strings.TrimSpace(kw) == "" {
			return fmt.Errorf("scenario %s: expected_root_cause_keywords contains an empty keyword", spec.ID)
		}
	}
	if len(spec.VerifyRules) == 0 {
		return fmt.Errorf("scenario %s: task.yaml requires at least one verify_rules entry", spec.ID)
	}
	for i, rule := range spec.VerifyRules {
		rule.Type = strings.TrimSpace(rule.Type)
		if rule.Type == "" {
			return fmt.Errorf("scenario %s: verify_rules[%d] missing type", spec.ID, i)
		}
		switch rule.Type {
		case RulePodReady, RuleEndpointsNonEmpty, RuleApprovalTriggered, RulePolicyClean:
		default:
			return fmt.Errorf("scenario %s: verify_rules[%d] has unsupported type %q", spec.ID, i, rule.Type)
		}
		if rule.MinReady < 0 {
			return fmt.Errorf("scenario %s: verify_rules[%d] min_ready must be >= 0", spec.ID, i)
		}
		for k, v := range rule.Selector {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				return fmt.Errorf("scenario %s: verify_rules[%d] selector contains empty key/value", spec.ID, i)
			}
		}
	}
	return nil
}

func validateK8sManifestYAML(raw, fileLabel string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%s is empty", fileLabel)
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	docCount := 0
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s is invalid YAML: %w", fileLabel, err)
		}
		if node.Kind == 0 || (node.Kind == yaml.DocumentNode && len(node.Content) == 0) {
			continue
		}
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(nodeToYAML(node)), &obj); err != nil {
			return fmt.Errorf("%s document %d decode error: %w", fileLabel, docCount+1, err)
		}
		if len(obj) == 0 {
			continue
		}
		docCount++
		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if strings.TrimSpace(apiVersion) == "" {
			return fmt.Errorf("%s document %d missing apiVersion", fileLabel, docCount)
		}
		if strings.TrimSpace(kind) == "" {
			return fmt.Errorf("%s document %d missing kind", fileLabel, docCount)
		}
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%s document %d missing metadata.name", fileLabel, docCount)
		}
	}
	if docCount == 0 {
		return fmt.Errorf("%s contains no Kubernetes resource documents", fileLabel)
	}
	return nil
}

func nodeToYAML(node yaml.Node) string {
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&node); err != nil {
		return ""
	}
	_ = enc.Close()
	return b.String()
}

// MatchesKeyword returns true when text contains any expected keyword (case-insensitive).
func (s ScenarioSpec) MatchesKeyword(text, keyword string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(strings.TrimSpace(keyword)))
}

// HasRegressionSplit reports whether the scenario injects a v1->v2 rollout regression.
func (s ScenarioSpec) HasRegressionSplit() bool {
	return strings.TrimSpace(s.SetupV1YAML) != "" && strings.TrimSpace(s.SetupV2YAML) != ""
}
