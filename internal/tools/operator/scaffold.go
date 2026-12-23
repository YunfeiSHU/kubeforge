package operator

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"unicode"
)

type ScaffoldSpec struct {
	ProjectName string `json:"project_name"`
	Group       string `json:"group"`
	Version     string `json:"version"`
	Kind        string `json:"kind"`
	Image       string `json:"default_image"`
	Port        int32  `json:"default_port"`
	Mode        string `json:"mode"` // "lightweight" (default, zero-dep offline) | "controller-runtime" (production Kubebuilder v4)
}

type ScaffoldResult struct {
	ProjectDir   string   `json:"project_dir"`
	FilesCreated []string `json:"files_created"`
	CRDYAML      string   `json:"crd_yaml"`
}

type tplData struct {
	ProjectName  string
	ModulePath   string
	Group        string
	Version      string
	Kind         string
	KindLower    string
	Plural       string
	DefaultImage string
	DefaultPort  int32
	Finalizer    string
}

func ScaffoldProject(workspaceRoot string, spec ScaffoldSpec) (*ScaffoldResult, error) {
	if strings.TrimSpace(spec.Kind) == "" {
		spec.Kind = "AppCluster"
	}
	spec.Kind = toPascalCase(spec.Kind)
	kindLower := strings.ToLower(spec.Kind)

	if strings.TrimSpace(spec.ProjectName) == "" {
		spec.ProjectName = kindLower + "-operator"
	}
	spec.ProjectName = sanitizeSlug(spec.ProjectName)
	if strings.TrimSpace(spec.Group) == "" {
		spec.Group = "apps.kubeforge.io"
	}
	if strings.TrimSpace(spec.Version) == "" {
		spec.Version = "v1alpha1"
	}
	if strings.TrimSpace(spec.Image) == "" {
		spec.Image = "nginx:1.27.3-alpine"
		if strings.Contains(kindLower, "redis") {
			spec.Image = "redis:7.4.1-alpine"
		}
	}
	if spec.Port <= 0 {
		spec.Port = 8080
		if strings.Contains(kindLower, "redis") {
			spec.Port = 6379
		}
	}

	plural := kindLower + "s"
	if strings.HasSuffix(kindLower, "s") {
		plural = kindLower + "es"
	}

	data := tplData{
		ProjectName:  spec.ProjectName,
		ModulePath:   "github.com/kubeforge/" + spec.ProjectName,
		Group:        spec.Group,
		Version:      spec.Version,
		Kind:         spec.Kind,
		KindLower:    kindLower,
		Plural:       plural,
		DefaultImage: spec.Image,
		DefaultPort:  spec.Port,
		Finalizer:    fmt.Sprintf("%s/finalizer", spec.Group),
	}

	rootAbs, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, err
	}
	projDir := filepath.Join(rootAbs, spec.ProjectName)

	mode := strings.ToLower(strings.TrimSpace(spec.Mode))
	fileSpecs := []struct {
		rel string
		tpl string
	}{
		{"go.mod", goModTpl},
		{fmt.Sprintf("api/%s/%s_types.go", data.Version, data.KindLower), typesGoTpl},
		{fmt.Sprintf("internal/controller/%s_controller.go", data.KindLower), controllerGoTpl},
		{fmt.Sprintf("internal/webhook/%s/%s_webhook.go", data.Version, data.KindLower), webhookGoTpl},
		{fmt.Sprintf("internal/controller/%s_controller_test.go", data.KindLower), controllerTestGoTpl},
		{fmt.Sprintf("config/crd/%s_%s.yaml", data.Group, data.Plural), crdYamlTpl},
		{fmt.Sprintf("config/samples/%s_%s_%s.yaml", data.Group, data.Version, data.KindLower), sampleYamlTpl},
		{"config/rbac/role.yaml", rbacYamlTpl},
	}
	if mode == "controller-runtime" || mode == "kubebuilder" || mode == "production" {
		fileSpecs = []struct {
			rel string
			tpl string
		}{
			{"go.mod", crGoModTpl},
			{"Makefile", crMakefileTpl},
			{"Dockerfile", crDockerfileTpl},
			{"cmd/main.go", crMainGoTpl},
			{fmt.Sprintf("api/%s/groupversion_info.go", data.Version), crGroupVersionInfoTpl},
			{fmt.Sprintf("api/%s/%s_types.go", data.Version, data.KindLower), crTypesGoTpl},
			{fmt.Sprintf("api/%s/zz_generated.deepcopy.go", data.Version), crDeepCopyGoTpl},
			{fmt.Sprintf("internal/controller/%s_controller.go", data.KindLower), crControllerGoTpl},
			{fmt.Sprintf("internal/webhook/%s/%s_webhook.go", data.Version, data.KindLower), crWebhookGoTpl},
			{fmt.Sprintf("internal/controller/%s_controller_test.go", data.KindLower), crControllerTestGoTpl},
			{fmt.Sprintf("config/crd/%s_%s.yaml", data.Group, data.Plural), crdYamlTpl},
			{fmt.Sprintf("config/samples/%s_%s_%s.yaml", data.Group, data.Version, data.KindLower), sampleYamlTpl},
			{"config/rbac/role.yaml", rbacYamlTpl},
		}
	}

	var created []string
	var crdYAML string

	for _, fs := range fileSpecs {
		content, err := renderTemplate(fs.rel, fs.tpl, data)
		if err != nil {
			return nil, fmt.Errorf("render %s: %w", fs.rel, err)
		}
		fullPath := filepath.Join(projDir, filepath.FromSlash(fs.rel))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
			return nil, err
		}
		relFromWorkspace := filepath.ToSlash(filepath.Join(spec.ProjectName, fs.rel))
		created = append(created, relFromWorkspace)
		if strings.HasPrefix(fs.rel, "config/crd/") {
			crdYAML = content
		}
	}

	return &ScaffoldResult{
		ProjectDir:   spec.ProjectName,
		FilesCreated: created,
		CRDYAML:      crdYAML,
	}, nil
}

func renderTemplate(name, raw string, data tplData) (string, error) {
	t, err := template.New(name).Parse(raw)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func toPascalCase(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		runes := []rune(p)
		runes[0] = unicode.ToUpper(runes[0])
		b.WriteString(string(runes))
	}
	if b.Len() == 0 {
		return "AppCluster"
	}
	return b.String()
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "k8s-operator"
	}
	return out
}

const goModTpl = `module {{.ModulePath}}

go 1.24
`

const typesGoTpl = `package {{.Version}}

import "time"

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=.spec.replicas
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=.status.readyReplicas
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=.status.phase

// {{.Kind}} is the Schema for the {{.Plural}} API ({{.Group}}/{{.Version}}).
type {{.Kind}} struct {
	APIVersion string           ` + "`json:\"apiVersion,omitempty\"`" + `
	Kind       string           ` + "`json:\"kind,omitempty\"`" + `
	Metadata   ObjectMeta       ` + "`json:\"metadata,omitempty\"`" + `
	Spec       {{.Kind}}Spec    ` + "`json:\"spec,omitempty\"`" + `
	Status     {{.Kind}}Status  ` + "`json:\"status,omitempty\"`" + `
}

type ObjectMeta struct {
	Name              string            ` + "`json:\"name\"`" + `
	Namespace         string            ` + "`json:\"namespace\"`" + `
	UID               string            ` + "`json:\"uid,omitempty\"`" + `
	Generation        int64             ` + "`json:\"generation,omitempty\"`" + `
	Labels            map[string]string ` + "`json:\"labels,omitempty\"`" + `
	Finalizers        []string          ` + "`json:\"finalizers,omitempty\"`" + `
	DeletionTimestamp *time.Time        ` + "`json:\"deletionTimestamp,omitempty\"`" + `
}

// {{.Kind}}Spec defines the desired state of {{.Kind}}.
type {{.Kind}}Spec struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=20
	// +kubebuilder:default=2
	Replicas int32 ` + "`json:\"replicas\"`" + `

	// +kubebuilder:validation:Required
	Image string ` + "`json:\"image\"`" + `

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 ` + "`json:\"port,omitempty\"`" + `

	// +kubebuilder:default="10Gi"
	StorageSize string ` + "`json:\"storageSize,omitempty\"`" + `
}

type Condition struct {
	Type               string    ` + "`json:\"type\"`" + `
	Status             string    ` + "`json:\"status\"`" + `
	Reason             string    ` + "`json:\"reason\"`" + `
	Message            string    ` + "`json:\"message\"`" + `
	LastTransitionTime time.Time ` + "`json:\"lastTransitionTime\"`" + `
}

// {{.Kind}}Status defines the observed state of {{.Kind}}.
type {{.Kind}}Status struct {
	ObservedGeneration int64       ` + "`json:\"observedGeneration,omitempty\"`" + `
	Phase              string      ` + "`json:\"phase,omitempty\"`" + `
	ReadyReplicas      int32       ` + "`json:\"readyReplicas,omitempty\"`" + `
	Conditions         []Condition ` + "`json:\"conditions,omitempty\"`" + `
}

func (in *{{.Kind}}) DeepCopy() *{{.Kind}} {
	if in == nil {
		return nil
	}
	out := *in
	if in.Metadata.Finalizers != nil {
		out.Metadata.Finalizers = append([]string(nil), in.Metadata.Finalizers...)
	}
	if in.Metadata.Labels != nil {
		out.Metadata.Labels = make(map[string]string, len(in.Metadata.Labels))
		for k, v := range in.Metadata.Labels {
			out.Metadata.Labels[k] = v
		}
	}
	if in.Status.Conditions != nil {
		out.Status.Conditions = append([]Condition(nil), in.Status.Conditions...)
	}
	return &out
}
`

const controllerGoTpl = `package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	api "{{.ModulePath}}/api/{{.Version}}"
)

const {{.Kind}}Finalizer = "{{.Finalizer}}"

var ErrNotFound = errors.New("resource not found")

type Request struct {
	Namespace string
	Name      string
}

type Result struct {
	Requeue      bool
	RequeueAfter time.Duration
}

type OwnedWorkload struct {
	Name      string
	Namespace string
	OwnerUID  string
	Replicas  int32
	Image     string
	Port      int32
}

// KubeClient abstracts controller-runtime client operations for clean unit/envtest execution.
type KubeClient interface {
	Get(ctx context.Context, key Request) (*api.{{.Kind}}, error)
	Update(ctx context.Context, obj *api.{{.Kind}}) error
	UpdateStatus(ctx context.Context, obj *api.{{.Kind}}) error
	EnsureWorkload(ctx context.Context, w OwnedWorkload) (readyReplicas int32, err error)
	DeleteWorkload(ctx context.Context, namespace, name string) error
	RecordEvent(obj *api.{{.Kind}}, eventType, reason, message string)
}

// {{.Kind}}Reconciler reconciles a {{.Kind}} object.
type {{.Kind}}Reconciler struct {
	Client KubeClient
}

// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}},verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}}/status,verbs=get;update;patch
// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}}/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=statefulsets;deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services;events,verbs=get;list;watch;create;update;patch

// Reconcile drives the actual cluster state toward the desired {{.Kind}}Spec idempotently.
func (r *{{.Kind}}Reconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	cr, err := r.Client.Get(ctx, req)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Result{}, nil
		}
		return Result{}, fmt.Errorf("fetch {{.Kind}} %s/%s: %w", req.Namespace, req.Name, err)
	}

	// 1. Handle deletion lifecycle with Finalizer cleanup
	if cr.Metadata.DeletionTimestamp != nil {
		if slices.Contains(cr.Metadata.Finalizers, {{.Kind}}Finalizer) {
			if err := r.Client.DeleteWorkload(ctx, cr.Metadata.Namespace, cr.Metadata.Name); err != nil {
				return Result{}, fmt.Errorf("cleanup owned workload: %w", err)
			}
			r.Client.RecordEvent(cr, "Normal", "CleanedUp", "Removed owned workload resources")

			cr.Metadata.Finalizers = removeString(cr.Metadata.Finalizers, {{.Kind}}Finalizer)
			if err := r.Client.Update(ctx, cr); err != nil {
				return Result{}, fmt.Errorf("remove finalizer: %w", err)
			}
		}
		return Result{}, nil
	}

	// 2. Ensure Finalizer is registered before creating external/owned resources
	if !slices.Contains(cr.Metadata.Finalizers, {{.Kind}}Finalizer) {
		cr.Metadata.Finalizers = append(cr.Metadata.Finalizers, {{.Kind}}Finalizer)
		if err := r.Client.Update(ctx, cr); err != nil {
			return Result{}, fmt.Errorf("add finalizer: %w", err)
		}
	}

	// 3. Reconcile owned workload with OwnerReference semantics
	workload := OwnedWorkload{
		Name:      cr.Metadata.Name,
		Namespace: cr.Metadata.Namespace,
		OwnerUID:  cr.Metadata.UID,
		Replicas:  cr.Spec.Replicas,
		Image:     cr.Spec.Image,
		Port:      cr.Spec.Port,
	}
	readyReplicas, err := r.Client.EnsureWorkload(ctx, workload)
	if err != nil {
		r.setCondition(cr, "Ready", "False", "ReconcileError", err.Error())
		cr.Status.Phase = "Degraded"
		_ = r.Client.UpdateStatus(ctx, cr)
		r.Client.RecordEvent(cr, "Warning", "ReconcileFailed", err.Error())
		return Result{RequeueAfter: 10 * time.Second}, err
	}

	// 4. Update Status & Conditions
	cr.Status.ObservedGeneration = cr.Metadata.Generation
	cr.Status.ReadyReplicas = readyReplicas
	if readyReplicas >= cr.Spec.Replicas {
		cr.Status.Phase = "Running"
		r.setCondition(cr, "Ready", "True", "WorkloadReady", "All desired replicas are ready")
	} else {
		cr.Status.Phase = "Progressing"
		r.setCondition(cr, "Ready", "False", "Scaling", fmt.Sprintf("Waiting for replicas (%d/%d)", readyReplicas, cr.Spec.Replicas))
	}

	if err := r.Client.UpdateStatus(ctx, cr); err != nil {
		return Result{}, fmt.Errorf("update status: %w", err)
	}

	if readyReplicas < cr.Spec.Replicas {
		return Result{RequeueAfter: 5 * time.Second}, nil
	}
	return Result{}, nil
}

func (r *{{.Kind}}Reconciler) setCondition(cr *api.{{.Kind}}, condType, status, reason, msg string) {
	now := time.Now()
	for i := range cr.Status.Conditions {
		if cr.Status.Conditions[i].Type == condType {
			cr.Status.Conditions[i].Status = status
			cr.Status.Conditions[i].Reason = reason
			cr.Status.Conditions[i].Message = msg
			cr.Status.Conditions[i].LastTransitionTime = now
			return
		}
	}
	cr.Status.Conditions = append(cr.Status.Conditions, api.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		LastTransitionTime: now,
	})
}

func removeString(items []string, target string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}
`

const webhookGoTpl = `package {{.Version}}

import (
	"fmt"
	"strings"

	api "{{.ModulePath}}/api/{{.Version}}"
)

// {{.Kind}}Webhook implements Defaulting (Mutating) and Validating Admission Webhook rules.
type {{.Kind}}Webhook struct{}

// Default injects production-safe default values when fields are omitted.
func (w *{{.Kind}}Webhook) Default(obj *api.{{.Kind}}) {
	if obj.Spec.Replicas == 0 {
		obj.Spec.Replicas = 2
	}
	if strings.TrimSpace(obj.Spec.Image) == "" {
		obj.Spec.Image = "{{.DefaultImage}}"
	}
	if obj.Spec.Port == 0 {
		obj.Spec.Port = {{.DefaultPort}}
	}
	if strings.TrimSpace(obj.Spec.StorageSize) == "" {
		obj.Spec.StorageSize = "10Gi"
	}
}

// ValidateCreate enforces schema and security invariants on creation.
func (w *{{.Kind}}Webhook) ValidateCreate(obj *api.{{.Kind}}) error {
	if obj.Spec.Replicas < 1 || obj.Spec.Replicas > 20 {
		return fmt.Errorf("spec.replicas must be between 1 and 20, got %d", obj.Spec.Replicas)
	}
	if strings.TrimSpace(obj.Spec.Image) == "" {
		return fmt.Errorf("spec.image is required")
	}
	if strings.HasSuffix(obj.Spec.Image, ":latest") || !strings.Contains(obj.Spec.Image, ":") {
		return fmt.Errorf("spec.image %q must pin an explicit immutable tag (no ':latest')", obj.Spec.Image)
	}
	if obj.Spec.Port < 1 || obj.Spec.Port > 65535 {
		return fmt.Errorf("spec.port must be within 1..65535, got %d", obj.Spec.Port)
	}
	return nil
}

// ValidateUpdate prevents unsafe mutations such as changing immutable storage settings or breaking invariants.
func (w *{{.Kind}}Webhook) ValidateUpdate(oldObj, newObj *api.{{.Kind}}) error {
	if err := w.ValidateCreate(newObj); err != nil {
		return err
	}
	if oldObj.Spec.StorageSize != "" && newObj.Spec.StorageSize != oldObj.Spec.StorageSize {
		return fmt.Errorf("spec.storageSize is immutable after creation (%s -> %s)", oldObj.Spec.StorageSize, newObj.Spec.StorageSize)
	}
	return nil
}

// ValidateDelete allows deletion unless guarded by custom policy.
func (w *{{.Kind}}Webhook) ValidateDelete(_ *api.{{.Kind}}) error {
	return nil
}
`

const controllerTestGoTpl = `package controller_test

import (
	"context"
	"slices"
	"testing"
	"time"

	api "{{.ModulePath}}/api/{{.Version}}"
	"{{.ModulePath}}/internal/controller"
	webhook "{{.ModulePath}}/internal/webhook/{{.Version}}"
)

type fakeClient struct {
	objs      map[string]*api.{{.Kind}}
	workloads map[string]controller.OwnedWorkload
	events    []string
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		objs:      make(map[string]*api.{{.Kind}}),
		workloads: make(map[string]controller.OwnedWorkload),
	}
}

func keyStr(ns, name string) string { return ns + "/" + name }

func (f *fakeClient) Get(_ context.Context, req controller.Request) (*api.{{.Kind}}, error) {
	obj, ok := f.objs[keyStr(req.Namespace, req.Name)]
	if !ok {
		return nil, controller.ErrNotFound
	}
	return obj.DeepCopy(), nil
}

func (f *fakeClient) Update(_ context.Context, obj *api.{{.Kind}}) error {
	f.objs[keyStr(obj.Metadata.Namespace, obj.Metadata.Name)] = obj.DeepCopy()
	return nil
}

func (f *fakeClient) UpdateStatus(_ context.Context, obj *api.{{.Kind}}) error {
	f.objs[keyStr(obj.Metadata.Namespace, obj.Metadata.Name)] = obj.DeepCopy()
	return nil
}

func (f *fakeClient) EnsureWorkload(_ context.Context, w controller.OwnedWorkload) (int32, error) {
	f.workloads[keyStr(w.Namespace, w.Name)] = w
	return w.Replicas, nil
}

func (f *fakeClient) DeleteWorkload(_ context.Context, namespace, name string) error {
	delete(f.workloads, keyStr(namespace, name))
	return nil
}

func (f *fakeClient) RecordEvent(_ *api.{{.Kind}}, eventType, reason, message string) {
	f.events = append(f.events, eventType+"/"+reason+": "+message)
}

func TestReconcileLifecycleAndFinalizer(t *testing.T) {
	fc := newFakeClient()
	wh := &webhook.{{.Kind}}Webhook{}

	cr := &api.{{.Kind}}{
		Metadata: api.ObjectMeta{
			Name:       "demo-{{.KindLower}}",
			Namespace:  "dev",
			UID:        "uid-12345",
			Generation: 1,
		},
	}
	wh.Default(cr)
	if err := wh.ValidateCreate(cr); err != nil {
		t.Fatalf("expected defaulted CR to pass validation: %v", err)
	}
	fc.objs[keyStr("dev", "demo-{{.KindLower}}")] = cr

	rec := &controller.{{.Kind}}Reconciler{Client: fc}
	req := controller.Request{Namespace: "dev", Name: "demo-{{.KindLower}}"}

	// 1. First reconcile adds Finalizer, creates owned workload, and marks Running
	res, err := rec.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("first Reconcile failed: %v", err)
	}
	if res.Requeue || res.RequeueAfter != 0 {
		t.Fatalf("expected settled reconcile result, got %+v", res)
	}

	got := fc.objs[keyStr("dev", "demo-{{.KindLower}}")]
	if !slices.Contains(got.Metadata.Finalizers, controller.{{.Kind}}Finalizer) {
		t.Fatalf("expected finalizer %q to be added", controller.{{.Kind}}Finalizer)
	}
	if got.Status.Phase != "Running" || got.Status.ReadyReplicas != 2 {
		t.Fatalf("unexpected status after reconcile: %+v", got.Status)
	}
	w, ok := fc.workloads[keyStr("dev", "demo-{{.KindLower}}")]
	if !ok || w.OwnerUID != "uid-12345" {
		t.Fatalf("expected owned workload with OwnerUID, got %+v", w)
	}

	// 2. Deletion triggers Finalizer cleanup and removes owned workload
	now := time.Now()
	got.Metadata.DeletionTimestamp = &now
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("deletion Reconcile failed: %v", err)
	}
	afterDel := fc.objs[keyStr("dev", "demo-{{.KindLower}}")]
	if slices.Contains(afterDel.Metadata.Finalizers, controller.{{.Kind}}Finalizer) {
		t.Fatalf("expected finalizer to be removed after deletion cleanup")
	}
	if _, exists := fc.workloads[keyStr("dev", "demo-{{.KindLower}}")]; exists {
		t.Fatalf("expected owned workload to be deleted during finalization")
	}
}

func TestWebhookRejectsUnsafeSpec(t *testing.T) {
	wh := &webhook.{{.Kind}}Webhook{}
	bad := &api.{{.Kind}}{
		Spec: api.{{.Kind}}Spec{
			Replicas: 2,
			Image:    "redis:latest",
			Port:     6379,
		},
	}
	if err := wh.ValidateCreate(bad); err == nil {
		t.Fatalf("expected webhook to reject ':latest' image tag")
	}
}
`

const crdYamlTpl = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: {{.Plural}}.{{.Group}}
  labels:
    app.kubernetes.io/managed-by: kubeforge-agent
spec:
  group: {{.Group}}
  names:
    kind: {{.Kind}}
    listKind: {{.Kind}}List
    plural: {{.Plural}}
    singular: {{.KindLower}}
  scope: Namespaced
  versions:
    - name: {{.Version}}
      served: true
      storage: true
      subresources:
        status: {}
      additionalPrinterColumns:
        - name: Replicas
          type: integer
          jsonPath: .spec.replicas
        - name: Ready
          type: integer
          jsonPath: .status.readyReplicas
        - name: Phase
          type: string
          jsonPath: .status.phase
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              required:
                - replicas
                - image
              properties:
                replicas:
                  type: integer
                  minimum: 1
                  maximum: 20
                image:
                  type: string
                port:
                  type: integer
                  minimum: 1
                  maximum: 65535
                storageSize:
                  type: string
            status:
              type: object
              properties:
                observedGeneration:
                  type: integer
                phase:
                  type: string
                readyReplicas:
                  type: integer
`

const sampleYamlTpl = `apiVersion: {{.Group}}/{{.Version}}
kind: {{.Kind}}
metadata:
  name: {{.KindLower}}-sample
  namespace: default
spec:
  replicas: 2
  image: {{.DefaultImage}}
  port: {{.DefaultPort}}
  storageSize: "10Gi"
`

const rbacYamlTpl = `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{.ProjectName}}-manager-role
  namespace: default
rules:
  - apiGroups:
      - {{.Group}}
    resources:
      - {{.Plural}}
    verbs:
      - get
      - list
      - watch
      - create
      - update
      - patch
      - delete
  - apiGroups:
      - {{.Group}}
    resources:
      - {{.Plural}}/status
    verbs:
      - get
      - update
      - patch
  - apiGroups:
      - {{.Group}}
    resources:
      - {{.Plural}}/finalizers
    verbs:
      - update
  - apiGroups:
      - apps
    resources:
      - deployments
      - statefulsets
    verbs:
      - get
      - list
      - watch
      - create
      - update
      - patch
      - delete
  - apiGroups:
      - ""
    resources:
      - services
      - events
    verbs:
      - get
      - list
      - watch
      - create
      - update
      - patch
`
