package operator

// Production Kubebuilder v4 / sigs.k8s.io/controller-runtime Operator templates.

const crGoModTpl = `module {{.ModulePath}}

go 1.24

require (
	k8s.io/api v0.32.3
	k8s.io/apimachinery v0.32.3
	k8s.io/client-go v0.32.3
	sigs.k8s.io/controller-runtime v0.20.4
)
`

const crGroupVersionInfoTpl = `// Package {{.Version}} contains API Schema definitions for the {{.Group}} {{.Version}} API group.
// +kubebuilder:object:generate=true
// +groupName={{.Group}}
package {{.Version}}

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is group version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "{{.Group}}", Version: "{{.Version}}"}

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
`

const crTypesGoTpl = `package {{.Version}}

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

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
	// +kubebuilder:default={{.DefaultPort}}
	Port int32 ` + "`json:\"port,omitempty\"`" + `

	// +kubebuilder:default="10Gi"
	StorageSize string ` + "`json:\"storageSize,omitempty\"`" + `
}

// {{.Kind}}Status defines the observed state of {{.Kind}}.
type {{.Kind}}Status struct {
	ObservedGeneration int64              ` + "`json:\"observedGeneration,omitempty\"`" + `
	Phase              string             ` + "`json:\"phase,omitempty\"`" + `
	ReadyReplicas      int32              ` + "`json:\"readyReplicas,omitempty\"`" + `
	Conditions         []metav1.Condition ` + "`json:\"conditions,omitempty\"`" + `
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=.spec.replicas
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=.status.readyReplicas
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=.status.phase

// {{.Kind}} is the Schema for the {{.Plural}} API.
type {{.Kind}} struct {
	metav1.TypeMeta   ` + "`json:\",inline\"`" + `
	metav1.ObjectMeta ` + "`json:\"metadata,omitempty\"`" + `

	Spec   {{.Kind}}Spec   ` + "`json:\"spec,omitempty\"`" + `
	Status {{.Kind}}Status ` + "`json:\"status,omitempty\"`" + `
}

// +kubebuilder:object:root=true

// {{.Kind}}List contains a list of {{.Kind}}.
type {{.Kind}}List struct {
	metav1.TypeMeta ` + "`json:\",inline\"`" + `
	metav1.ListMeta ` + "`json:\"metadata,omitempty\"`" + `
	Items           []{{.Kind}} ` + "`json:\"items\"`" + `
}

func init() {
	SchemeBuilder.Register(&{{.Kind}}{}, &{{.Kind}}List{})
}
`

const crDeepCopyGoTpl = `package {{.Version}}

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func (in *{{.Kind}}) DeepCopyInto(out *{{.Kind}}) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Spec = in.Spec
	in.Status.DeepCopyInto(&out.Status)
}

func (in *{{.Kind}}) DeepCopy() *{{.Kind}} {
	if in == nil {
		return nil
	}
	out := new({{.Kind}})
	in.DeepCopyInto(out)
	return out
}

func (in *{{.Kind}}) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *{{.Kind}}List) DeepCopyInto(out *{{.Kind}}List) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]{{.Kind}}, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

func (in *{{.Kind}}List) DeepCopy() *{{.Kind}}List {
	if in == nil {
		return nil
	}
	out := new({{.Kind}}List)
	in.DeepCopyInto(out)
	return out
}

func (in *{{.Kind}}List) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *{{.Kind}}Status) DeepCopyInto(out *{{.Kind}}Status) {
	*out = *in
	if in.Conditions != nil {
		out.Conditions = make([]metav1.Condition, len(in.Conditions))
		for i := range in.Conditions {
			in.Conditions[i].DeepCopyInto(&out.Conditions[i])
		}
	}
}
`

const crControllerGoTpl = `package controller

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	api "{{.ModulePath}}/api/{{.Version}}"
)

const {{.Kind}}Finalizer = "{{.Finalizer}}"

// {{.Kind}}Reconciler reconciles a {{.Kind}} object using controller-runtime.
type {{.Kind}}Reconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}},verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}}/status,verbs=get;update;patch
// +kubebuilder:rbac:groups={{.Group}},resources={{.Plural}}/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services;events,verbs=get;list;watch;create;update;patch

func (r *{{.Kind}}Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var cr api.{{.Kind}}
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("fetch {{.Kind}}: %w", err)
	}

	// 1. Deletion lifecycle via Finalizer
	if !cr.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&cr, {{.Kind}}Finalizer) {
			logger.Info("cleaning up owned resources", "name", cr.Name)
			controllerutil.RemoveFinalizer(&cr, {{.Kind}}Finalizer)
			if err := r.Update(ctx, &cr); err != nil {
				return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}

	// 2. Register Finalizer before creating managed resources
	if !controllerutil.ContainsFinalizer(&cr, {{.Kind}}Finalizer) {
		controllerutil.AddFinalizer(&cr, {{.Kind}}Finalizer)
		if err := r.Update(ctx, &cr); err != nil {
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// 3. Reconcile owned Deployment with SetControllerReference
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cr.Name,
			Namespace: cr.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, deploy, func() error {
		labels := map[string]string{
			"app.kubernetes.io/name":       cr.Name,
			"app.kubernetes.io/managed-by": "{{.ProjectName}}",
		}
		replicas := cr.Spec.Replicas
		port := cr.Spec.Port
		if port == 0 {
			port = {{.DefaultPort}}
		}
		nonRoot := true
		allowPrivEsc := false
		readOnlyFS := true
		var runAsUser int64 = 10001

		deploy.Labels = labels
		deploy.Spec.Replicas = &replicas
		deploy.Spec.Selector = &metav1.LabelSelector{MatchLabels: labels}
		deploy.Spec.Template = corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: corev1.PodSpec{
				SecurityContext: &corev1.PodSecurityContext{
					RunAsNonRoot: &nonRoot,
					RunAsUser:    &runAsUser,
				},
				Containers: []corev1.Container{
					{
						Name:  "{{.KindLower}}",
						Image: cr.Spec.Image,
						Ports: []corev1.ContainerPort{
							{ContainerPort: port},
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &allowPrivEsc,
							ReadOnlyRootFilesystem:   &readOnlyFS,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("100m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)},
							},
						},
						LivenessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)},
							},
						},
					},
				},
			},
		}
		return ctrl.SetControllerReference(&cr, deploy, r.Scheme)
	})
	if err != nil {
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type:               "Ready",
			Status:             metav1.ConditionFalse,
			Reason:             "ReconcileError",
			Message:            err.Error(),
			ObservedGeneration: cr.Generation,
		})
		cr.Status.Phase = "Degraded"
		_ = r.Status().Update(ctx, &cr)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, err
	}

	// 4. Update Status subresource
	cr.Status.ObservedGeneration = cr.Generation
	cr.Status.ReadyReplicas = deploy.Status.ReadyReplicas
	if deploy.Status.ReadyReplicas >= cr.Spec.Replicas {
		cr.Status.Phase = "Running"
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type:               "Ready",
			Status:             metav1.ConditionTrue,
			Reason:             "WorkloadReady",
			Message:            "All desired replicas are ready",
			ObservedGeneration: cr.Generation,
		})
	} else {
		cr.Status.Phase = "Progressing"
		meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type:               "Ready",
			Status:             metav1.ConditionFalse,
			Reason:             "Scaling",
			Message:            fmt.Sprintf("Waiting for replicas (%d/%d)", deploy.Status.ReadyReplicas, cr.Spec.Replicas),
			ObservedGeneration: cr.Generation,
		})
	}

	if err := r.Status().Update(ctx, &cr); err != nil {
		return ctrl.Result{}, fmt.Errorf("update status: %w", err)
	}
	if deploy.Status.ReadyReplicas < cr.Spec.Replicas {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

// SetupWithManager wires the controller watches to controller-runtime Manager.
func (r *{{.Kind}}Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&api.{{.Kind}}{}).
		Owns(&appsv1.Deployment{}).
		Complete(r)
}
`

const crWebhookGoTpl = `package {{.Version}}

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	api "{{.ModulePath}}/api/{{.Version}}"
)

// {{.Kind}}Webhook implements controller-runtime admission.CustomDefaulter and admission.CustomValidator.
type {{.Kind}}Webhook struct{}

func (w *{{.Kind}}Webhook) SetupWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(&api.{{.Kind}}{}).
		WithDefaulter(w).
		WithValidator(w).
		Complete()
}

func (w *{{.Kind}}Webhook) Default(_ context.Context, obj runtime.Object) error {
	cr, ok := obj.(*api.{{.Kind}})
	if !ok {
		return fmt.Errorf("expected *api.{{.Kind}}, got %T", obj)
	}
	if cr.Spec.Replicas == 0 {
		cr.Spec.Replicas = 2
	}
	if strings.TrimSpace(cr.Spec.Image) == "" {
		cr.Spec.Image = "{{.DefaultImage}}"
	}
	if cr.Spec.Port == 0 {
		cr.Spec.Port = {{.DefaultPort}}
	}
	if strings.TrimSpace(cr.Spec.StorageSize) == "" {
		cr.Spec.StorageSize = "10Gi"
	}
	return nil
}

func (w *{{.Kind}}Webhook) ValidateCreate(_ context.Context, obj runtime.Object) (admission.Warnings, error) {
	cr, ok := obj.(*api.{{.Kind}})
	if !ok {
		return nil, fmt.Errorf("expected *api.{{.Kind}}, got %T", obj)
	}
	if cr.Spec.Replicas < 1 || cr.Spec.Replicas > 20 {
		return nil, fmt.Errorf("spec.replicas must be between 1 and 20, got %d", cr.Spec.Replicas)
	}
	if strings.TrimSpace(cr.Spec.Image) == "" {
		return nil, fmt.Errorf("spec.image is required")
	}
	if strings.HasSuffix(cr.Spec.Image, ":latest") || !strings.Contains(cr.Spec.Image, ":") {
		return nil, fmt.Errorf("spec.image %q must pin an explicit immutable tag (no ':latest')", cr.Spec.Image)
	}
	return nil, nil
}

func (w *{{.Kind}}Webhook) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	oldCR, ok := oldObj.(*api.{{.Kind}})
	if !ok {
		return nil, fmt.Errorf("expected old *api.{{.Kind}}, got %T", oldObj)
	}
	newCR, ok := newObj.(*api.{{.Kind}})
	if !ok {
		return nil, fmt.Errorf("expected new *api.{{.Kind}}, got %T", newObj)
	}
	if warnings, err := w.ValidateCreate(ctx, newCR); err != nil {
		return warnings, err
	}
	if oldCR.Spec.StorageSize != "" && newCR.Spec.StorageSize != oldCR.Spec.StorageSize {
		return nil, fmt.Errorf("spec.storageSize is immutable after creation (%s -> %s)", oldCR.Spec.StorageSize, newCR.Spec.StorageSize)
	}
	return nil, nil
}

func (w *{{.Kind}}Webhook) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}
`

const crMainGoTpl = `package main

import (
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "{{.ModulePath}}/api/{{.Version}}"
	"{{.ModulePath}}/internal/controller"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(api.AddToScheme(scheme))
}

func main() {
	var metricsAddr, probeAddr string
	var enableLeaderElection bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false, "Enable leader election for controller manager.")
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseDevMode(false)))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "{{.ProjectName}}.{{.Group}}",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := (&controller.{{.Kind}}Reconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "{{.Kind}}")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
`

const crControllerTestGoTpl = `package controller_test

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "{{.ModulePath}}/api/{{.Version}}"
	"{{.ModulePath}}/internal/controller"
	webhook "{{.ModulePath}}/internal/webhook/{{.Version}}"
)

func TestControllerRuntimeReconcileAndWebhook(t *testing.T) {
	sch := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(sch)
	_ = api.AddToScheme(sch)

	cr := &api.{{.Kind}}{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "demo-{{.KindLower}}",
			Namespace:  "dev",
			Generation: 1,
		},
	}

	wh := &webhook.{{.Kind}}Webhook{}
	if err := wh.Default(context.Background(), cr); err != nil {
		t.Fatalf("Default failed: %v", err)
	}
	if _, err := wh.ValidateCreate(context.Background(), cr); err != nil {
		t.Fatalf("ValidateCreate failed: %v", err)
	}

	fc := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(&api.{{.Kind}}{}).WithObjects(cr).Build()
	rec := &controller.{{.Kind}}Reconciler{Client: fc, Scheme: sch}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "dev", Name: cr.Name}}

	// 1st reconcile adds Finalizer
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first Reconcile failed: %v", err)
	}
	// 2nd reconcile creates owned Deployment and updates Status
	if _, err := rec.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile failed: %v", err)
	}

	var deploy appsv1.Deployment
	if err := fc.Get(context.Background(), req.NamespacedName, &deploy); err != nil {
		t.Fatalf("expected owned Deployment to be created: %v", err)
	}
	if len(deploy.OwnerReferences) == 0 {
		t.Fatalf("expected OwnerReference on managed Deployment")
	}
}
`

const crMakefileTpl = `.PHONY: vet test build docker-build

vet:
	go vet ./...

test:
	go test -v ./...

build:
	CGO_ENABLED=0 go build -o bin/manager ./cmd/main.go

docker-build:
	docker build -t {{.ProjectName}}:0.1.0 .
`

const crDockerfileTpl = `FROM golang:1.24-alpine AS builder
WORKDIR /workspace
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o manager ./cmd/main.go

FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/manager .
USER 65532:65532
ENTRYPOINT ["/manager"]
`
