package operator

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
)

type ASTFinding struct {
	Severity string `json:"severity"` // ERROR | WARNING | INFO
	File     string `json:"file"`
	Rule     string `json:"rule"`
	Message  string `json:"message"`
}

type ASTReport struct {
	Valid                bool         `json:"valid"`
	FilesScanned         int          `json:"files_scanned"`
	HasCRDMarkers        bool         `json:"has_crd_markers"`
	HasReconcileMethod   bool         `json:"has_reconcile_method"`
	HasFinalizerLogic    bool         `json:"has_finalizer_logic"`
	HasRBACMarkers       bool         `json:"has_rbac_markers"`
	HasWebhookLogic      bool         `json:"has_webhook_logic"`
	HasStatusSubresource bool         `json:"has_status_subresource"`
	HasNotFoundHandling  bool         `json:"has_not_found_handling"`
	HasOwnerReference    bool         `json:"has_owner_reference"`
	Findings             []ASTFinding `json:"findings"`
}

// InspectProjectAST statically parses all Go files in an Operator project using go/ast
// to check Kubernetes Operator engineering best practices and semantic reconcile invariants.
func InspectProjectAST(projectRoot string) (*ASTReport, error) {
	report := &ASTReport{
		Valid:    true,
		Findings: []ASTFinding{},
	}

	var hasRootMarker, hasStatusSubresourceMarker bool
	var hasDeletionTimestampCheck, hasFinalizerMutation bool

	fset := token.NewFileSet()
	err := filepath.WalkDir(projectRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		rel, _ := filepath.Rel(projectRoot, path)
		rel = filepath.ToSlash(rel)
		isTestFile := strings.HasSuffix(rel, "_test.go")
		report.FilesScanned++

		fileAST, parseErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if parseErr != nil {
			report.Valid = false
			report.Findings = append(report.Findings, ASTFinding{
				Severity: "ERROR",
				File:     rel,
				Rule:     "go-syntax",
				Message:  parseErr.Error(),
			})
			return nil
		}

		// Inspect comments for kubebuilder markers
		for _, cg := range fileAST.Comments {
			text := cg.Text()
			if strings.Contains(text, "+kubebuilder:object:root=true") {
				hasRootMarker = true
			}
			if strings.Contains(text, "+kubebuilder:subresource:status") {
				hasStatusSubresourceMarker = true
			}
			if strings.Contains(text, "+kubebuilder:rbac:") {
				report.HasRBACMarkers = true
				if strings.Contains(text, "resources=*") || strings.Contains(text, "verbs=*") {
					report.Findings = append(report.Findings, ASTFinding{
						Severity: "WARNING",
						File:     rel,
						Rule:     "rbac-least-privilege",
						Message:  "Avoid wildcard '*' in +kubebuilder:rbac markers; enumerate explicit resources and verbs",
					})
				}
			}
		}

		// Inspect AST declarations for Reconcile semantics, Finalizers, OwnerRefs, Webhooks, and anti-patterns
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				name := node.Name.Name
				if !isTestFile && name == "Reconcile" {
					report.HasReconcileMethod = true
					inspectReconcileBody(
						node.Body,
						&hasDeletionTimestampCheck,
						&hasFinalizerMutation,
						&report.HasStatusSubresource,
						&report.HasNotFoundHandling,
						&report.HasOwnerReference,
					)
				}
				if !isTestFile && (name == "Default" || name == "ValidateCreate" || name == "ValidateUpdate" || name == "ValidateDelete") {
					report.HasWebhookLogic = true
				}
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					// Warn on time.Sleep inside non-test controller code (should use RequeueAfter)
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "time" && sel.Sel.Name == "Sleep" && !isTestFile {
						report.Findings = append(report.Findings, ASTFinding{
							Severity: "WARNING",
							File:     rel,
							Rule:     "no-blocking-sleep-in-reconcile",
							Message:  "Avoid time.Sleep in controller code; return Result{RequeueAfter: ...} instead",
						})
					}
					if !isTestFile && (sel.Sel.Name == "SetControllerReference" || sel.Sel.Name == "SetOwnerReference") {
						report.HasOwnerReference = true
					}
				}
			}
			return true
		})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk operator project: %w", err)
	}

	report.HasCRDMarkers = hasRootMarker && hasStatusSubresourceMarker
	report.HasFinalizerLogic = hasDeletionTimestampCheck && hasFinalizerMutation

	if report.FilesScanned == 0 {
		report.Valid = false
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "ERROR",
			File:     ".",
			Rule:     "no-go-files",
			Message:  "No Go source files found in project directory",
		})
		return report, nil
	}

	if !hasRootMarker {
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "WARNING",
			File:     "api/",
			Rule:     "missing-kubebuilder-root-marker",
			Message:  "Missing +kubebuilder:object:root=true marker on primary CRD struct",
		})
	}
	if !hasStatusSubresourceMarker {
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "WARNING",
			File:     "api/",
			Rule:     "missing-kubebuilder-status-subresource",
			Message:  "Missing +kubebuilder:subresource:status marker so Status updates do not bump metadata.generation",
		})
	}
	if !report.HasReconcileMethod {
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "WARNING",
			File:     "internal/controller/",
			Rule:     "missing-reconcile",
			Message:  "No Reconcile method detected in Operator project",
		})
	} else {
		if !report.HasNotFoundHandling {
			report.Findings = append(report.Findings, ASTFinding{
				Severity: "WARNING",
				File:     "internal/controller/",
				Rule:     "missing-notfound-handling",
				Message:  "Reconcile should ignore NotFound errors (apierrors.IsNotFound / client.IgnoreNotFound) to avoid infinite requeue loops",
			})
		}
		if !report.HasStatusSubresource {
			report.Findings = append(report.Findings, ASTFinding{
				Severity: "WARNING",
				File:     "internal/controller/",
				Rule:     "missing-status-subresource-update",
				Message:  "Reconcile should update status via r.Status().Update / UpdateStatus instead of mutating the whole object",
			})
		}
		if !report.HasOwnerReference {
			report.Findings = append(report.Findings, ASTFinding{
				Severity: "INFO",
				File:     "internal/controller/",
				Rule:     "consider-owner-reference",
				Message:  "Consider calling ctrl.SetControllerReference when creating owned child workloads for automatic garbage collection",
			})
		}
	}
	if !report.HasFinalizerLogic {
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "INFO",
			File:     "internal/controller/",
			Rule:     "consider-finalizer-lifecycle",
			Message:  "Consider complete Finalizer handling (DeletionTimestamp check + Finalizer removal) if external/child cleanup is required",
		})
	}
	if !report.HasRBACMarkers {
		report.Findings = append(report.Findings, ASTFinding{
			Severity: "WARNING",
			File:     "internal/controller/",
			Rule:     "missing-rbac-markers",
			Message:  "Add explicit +kubebuilder:rbac markers above Reconcile for least-privilege RBAC generation",
		})
	}

	return report, nil
}

func inspectReconcileBody(
	body *ast.BlockStmt,
	hasDeletionCheck *bool,
	hasFinalizerMutation *bool,
	hasStatusUpdate *bool,
	hasNotFound *bool,
	hasOwnerRef *bool,
) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			switch node.Sel.Name {
			case "DeletionTimestamp":
				*hasDeletionCheck = true
			case "RemoveFinalizer", "AddFinalizer", "Finalizers":
				*hasFinalizerMutation = true
			case "UpdateStatus":
				*hasStatusUpdate = true
			case "IsNotFound", "IgnoreNotFound":
				*hasNotFound = true
			case "SetControllerReference", "SetOwnerReference", "OwnerReferences", "OwnerUID":
				*hasOwnerRef = true
			}
		case *ast.CallExpr:
			// Detect r.Status().Update(...) or r.Status().Patch(...)
			if outerSel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if outerSel.Sel.Name == "Update" || outerSel.Sel.Name == "Patch" {
					if innerCall, ok := outerSel.X.(*ast.CallExpr); ok {
						if innerSel, ok := innerCall.Fun.(*ast.SelectorExpr); ok && innerSel.Sel.Name == "Status" {
							*hasStatusUpdate = true
						}
					}
				}
			}
		case *ast.Ident:
			switch node.Name {
			case "ErrNotFound":
				*hasNotFound = true
			case "OwnerUID", "OwnerReferences":
				*hasOwnerRef = true
			}
		}
		return true
	})
}
