package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

const evalClusterID = "eval-kind-cluster"

type cliOptions struct {
	scenariosDir string
	scenario     string
	repeat       int
	kubeconfig   string
	kubeContext  string
	outputMD     string
	outputJSON   string
	fromHost     bool
	dryRun       bool
	configPath   string
}

var errTrialFailed = errors.New("one or more evaluation trials failed")

func main() {
	var opts cliOptions
	flag.StringVar(&opts.scenariosDir, "scenarios-dir", "evals/scenarios", "directory containing declarative Kind fault scenarios")
	flag.StringVar(&opts.scenario, "scenario", "all", "scenario id to run, comma-separated ids, or 'all'")
	flag.IntVar(&opts.repeat, "repeat", 1, "number of repeated trials per scenario (use 3 for Pass@1 / Pass^3)")
	flag.StringVar(&opts.kubeconfig, "kubeconfig", "", "explicit kubeconfig for local Kind identity verification")
	flag.StringVar(&opts.kubeContext, "context", "", "kubeconfig context to use")
	flag.StringVar(&opts.outputMD, "output-md", "", "optional path to write Markdown benchmark report")
	flag.StringVar(&opts.outputJSON, "output-json", "", "optional path to write JSON benchmark report")
	flag.BoolVar(&opts.dryRun, "dry-run", false, "validate scenarios and print the execution plan without connecting to a cluster")
	flag.StringVar(&opts.configPath, "config", "", "path to config.yaml")
	flag.BoolVar(&opts.fromHost, "kind-export-stdin", false, "read local kind get kubeconfig output from stdin and verify control plane identity")
	flag.Parse()

	if opts.repeat <= 0 {
		fmt.Fprintln(os.Stderr, "repeat must be positive")
		os.Exit(2)
	}
	if err := run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "eval failed: %v\n", err)
		if errors.Is(err, errTrialFailed) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

func run(opts cliOptions) error {
	allScenarios, err := evals.LoadScenarios(opts.scenariosDir)
	if err != nil {
		return err
	}
	selected, err := selectScenarios(allScenarios, opts.scenario)
	if err != nil {
		return err
	}
	if opts.dryRun {
		printExecutionPlan(os.Stdout, selected, opts)
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runtime, err := buildEvalRuntime(ctx, opts)
	if err != nil {
		return err
	}

	runner, err := evals.NewKindRunner(evals.KindRunnerConfig{
		Runner:       runtime.incidentRunner,
		Cluster:      runtime.clusterOps,
		Approvals:    runtime.approvalRepo,
		Judge:        evals.NewJudgeEvaluator(runtime.judgeProvider),
		ClusterID:    evalClusterID,
		PrepareAgent: runtime.prepareAgent,
	})
	if err != nil {
		return err
	}

	report := runner.Run(ctx, selected, opts.repeat)
	return writeReport(opts, report, len(selected)*opts.repeat)
}

func writeReport(opts cliOptions, report *evals.BenchmarkReport, expected int) error {
	report.ScenariosDir = opts.scenariosDir
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				report.Revision = s.Value
			case "vcs.modified":
				report.Dirty = s.Value == "true"
			}
		}
	}
	if opts.outputMD != "" && strings.EqualFold(filepath.Clean(opts.outputMD), filepath.Clean(opts.outputJSON)) {
		return fmt.Errorf("reports must have distinct paths")
	}
	md := report.Markdown()
	fmt.Fprint(os.Stdout, md)

	if opts.outputMD != "" {
		if err := writeOutputFile(opts.outputMD, []byte(md)); err != nil {
			return err
		}
	}
	if opts.outputJSON != "" {
		raw, err := report.ToJSON()
		if err != nil {
			return err
		}
		if err := writeOutputFile(opts.outputJSON, raw); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, r := range report.Results {
		key := fmt.Sprintf("%s/%d", r.ScenarioID, r.Attempt)
		if !r.Passed || r.Error != "" || seen[key] {
			return errTrialFailed
		}
		seen[key] = true
	}
	if expected <= 0 || len(report.Results) != expected || report.Stats.PassedTrials != len(report.Results) {
		return errTrialFailed
	}
	return nil
}

func selectScenarios(all []evals.ScenarioSpec, selector string) ([]evals.ScenarioSpec, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" || strings.EqualFold(selector, "all") {
		return all, nil
	}
	wanted := make(map[string]bool)
	for _, part := range strings.Split(selector, ",") {
		id := strings.TrimSpace(part)
		if id != "" {
			wanted[id] = true
		}
	}
	if len(wanted) == 0 {
		return all, nil
	}
	selected := make([]evals.ScenarioSpec, 0, len(wanted))
	for _, sc := range all {
		if wanted[sc.ID] {
			selected = append(selected, sc)
			delete(wanted, sc.ID)
		}
	}
	if len(wanted) > 0 {
		missing := make([]string, 0, len(wanted))
		for id := range wanted {
			missing = append(missing, id)
		}
		return nil, fmt.Errorf("unknown scenario id(s): %s", strings.Join(missing, ", "))
	}
	return selected, nil
}

func printExecutionPlan(w *os.File, scenarios []evals.ScenarioSpec, opts cliOptions) {
	fmt.Fprintln(w, "KubeForge Kind Eval Execution Plan (dry-run)")
	fmt.Fprintf(w, "Scenarios dir: %s\n", opts.scenariosDir)
	fmt.Fprintf(w, "Selected scenarios: %d | Repeat per scenario: %d | Pass metric k: %d\n", len(scenarios), opts.repeat, opts.repeat)
	fmt.Fprintln(w, strings.Repeat("-", 78))
	for idx, sc := range scenarios {
		fmt.Fprintf(w, "%d. %s — %s\n", idx+1, sc.ID, sc.Title)
		fmt.Fprintf(w, "   category=%s target=%s/%s namespace_template=eval-%s-<rand>\n",
			sc.Category, sc.TargetKind, sc.TargetName, sc.ID)
		fmt.Fprintf(w, "   setup_files=%s require_approval=%v repeat=%d\n",
			strings.Join(sc.SetupFiles, ","), sc.RequireApproval, opts.repeat)
		if sc.HasRegressionSplit() {
			fmt.Fprintln(w, "   injection_sequence=apply setup_v1.yaml (healthy) -> wait ready -> apply setup_v2.yaml (regression) -> wait fault")
		} else {
			fmt.Fprintln(w, "   injection_sequence=apply setup.yaml -> wait fault visible")
		}
		ruleParts := make([]string, 0, len(sc.VerifyRules))
		for _, rule := range sc.VerifyRules {
			detail := rule.Type
			if rule.Name != "" {
				detail += "(" + rule.Name + ")"
			} else if len(rule.Selector) > 0 {
				detail += fmt.Sprintf("(%v)", rule.Selector)
			}
			ruleParts = append(ruleParts, detail)
		}
		fmt.Fprintf(w, "   verify_rules=%s\n", strings.Join(ruleParts, ", "))
		fmt.Fprintf(w, "   expected_root_cause_keywords=%s\n", strings.Join(sc.ExpectedRootCauseKeywords, ", "))
		fmt.Fprintf(w, "   prompt=%s\n", strings.TrimSpace(sc.Prompt))
	}
	fmt.Fprintln(w, strings.Repeat("-", 78))
	fmt.Fprintln(w, "dry-run complete: no Kubernetes cluster connection was attempted.")
}

type evalRuntime struct {
	prepareAgent   func(context.Context, string, evals.ScenarioSpec) (string, error)
	incidentRunner evals.IncidentRunner
	clusterOps     evals.ClusterOps
	approvalRepo   *persistence.ApprovalRepo
	judgeProvider  llm.Provider
}

func buildEvalRuntime(ctx context.Context, opts cliOptions) (*evalRuntime, error) {
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	var export io.Reader
	if opts.fromHost {
		export = os.Stdin
	}
	clusterOps, err := evals.KindClusterFromExport(opts.kubeconfig, opts.kubeContext, export)
	if err != nil {
		return nil, err
	}

	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		return nil, fmt.Errorf("open in-memory eval database: %w", err)
	}
	store := persistence.NewStore(db)
	clusterRepo := persistence.ClusterRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	traceRepo := persistence.TraceSpanRepo{Store: store}
	checkpointStore := persistence.NewSQLCheckPointStore(store)
	runEventRepo := persistence.RunEventRepo{Store: store}

	retriever := rag.NewRetriever(knowledgeRepo)
	if embedder := llm.NewEmbedderFromRAG(cfg.RAG, cfg.LLM); embedder != nil {
		retriever.SetEmbedder(embedder)
	}
	if reranker := llm.NewRerankerFromRAG(cfg.RAG, cfg.LLM); reranker != nil {
		retriever.SetReranker(reranker)
	}
	if err := retriever.SeedDefaults(ctx); err != nil {
		return nil, fmt.Errorf("seed runbooks: %w", err)
	}
	if err := manifest.SeedDefaultPolicies(ctx, policyRepo); err != nil {
		return nil, fmt.Errorf("seed policies: %w", err)
	}

	cipher := crypto.NewCipher(cfg.Security.EncryptionKey)
	prepareAgent := func(ctx context.Context, ns string, s evals.ScenarioSpec) (string, error) {
		raw, err := clusterOps.AgentConfig(ctx, ns, s)
		if err != nil {
			return "", err
		}
		encrypted, err := cipher.Encrypt(string(raw))
		if err != nil {
			return "", err
		}
		now := time.Now().UTC()
		c := &domain.Cluster{ID: ns, Name: ns, Environment: domain.EnvDev, Source: "kubeconfig", ContextName: opts.kubeContext, Namespace: ns, KubeconfigEnc: encrypted, DeliveryMode: agent.ChannelDirectApply, CreatedAt: now, UpdatedAt: now}
		return ns, clusterRepo.Create(ctx, c)
	}
	k8sMgr := k8sclient.NewManager(cipher, cfg.Security.AllowProdWrite)
	provider := llm.NewProvider(cfg.LLM)
	registry := tools.NewRegistry()
	tools.RegisterBuiltinsWithAllDeps(
		registry,
		k8sMgr,
		clusterRepo,
		approvalRepo,
		auditRepo,
		policyRepo,
		retriever,
		cfg.Workspace.Dir,
	)

	runHub := application.NewRunEventHub(runEventRepo)
	deliverer := gitops.NewDeliverer(cipher)
	adapter := application.NewIncidentRuntimeAdapter(
		k8sMgr,
		clusterRepo,
		policyRepo,
		approvalRepo,
		retriever,
		registry,
		deliverer,
	)
	incidentRunner, err := agent.NewIncidentRunner(agent.IncidentDeps{
		ChatModel:   llm.NewEinoChatModelAdapter(provider),
		Preflight:   adapter,
		Tools:       adapter,
		Policy:      adapter,
		Remediation: adapter,
		Approvals:   approvalRepo,
		Events:      runHub,
		Config:      agent.DefaultCircuitBreakerConfig(),
		ModelName:   cfg.LLM.Model,
		TraceSpans:  traceRepo,
	}, checkpointStore)
	if err != nil {
		return nil, fmt.Errorf("initialize incident runner: %w", err)
	}

	var judgeProvider llm.Provider = provider
	if provider == nil || provider.Name() == "demo-offline-provider" {
		judgeProvider = nil
	}
	return &evalRuntime{
		prepareAgent:   prepareAgent,
		incidentRunner: incidentRunner,
		clusterOps:     clusterOps,
		approvalRepo:   &approvalRepo,
		judgeProvider:  judgeProvider,
	}, nil
}

func writeOutputFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create output dir %q: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write output %q: %w", path, err)
	}
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		var check map[string]any
		if err := json.Unmarshal(data, &check); err != nil {
			return fmt.Errorf("output JSON %q is invalid: %w", path, err)
		}
	}
	return nil
}
