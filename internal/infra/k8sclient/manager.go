package k8sclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/homedir"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
	"github.com/kubeforge/k8s-dev-agent/pkg/k8sdiff"
)

// FieldManager is shared by the incident writer and self-managed Kind fixtures.
const FieldManager = "kubeforge-agent"

type clusterBundle struct {
	clientset *kubernetes.Clientset
	dynamic   dynamic.Interface
	discovery discovery.CachedDiscoveryInterface
	mapper    meta.RESTMapper
}

// Manager caches Kubernetes client bundles per cluster ID and executes L0/L2 operations safely.
type Manager struct {
	cipher         *crypto.Cipher
	allowProdWrite bool

	mu      sync.RWMutex
	bundles map[string]*clusterBundle
}

func NewManager(cipher *crypto.Cipher, allowProdWrite bool) *Manager {
	return &Manager{
		cipher:         cipher,
		allowProdWrite: allowProdWrite,
		bundles:        make(map[string]*clusterBundle),
	}
}

func (m *Manager) Invalidate(clusterID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.bundles, clusterID)
}

func (m *Manager) getBundle(c *domain.Cluster) (*clusterBundle, error) {
	m.mu.RLock()
	if b, ok := m.bundles[c.ID]; ok {
		m.mu.RUnlock()
		return b, nil
	}
	m.mu.RUnlock()

	restCfg, err := m.buildRESTConfig(c)
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create clientset: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	disc := memory.NewMemCacheClient(clientset.Discovery())
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(disc)

	b := &clusterBundle{
		clientset: clientset,
		dynamic:   dyn,
		discovery: disc,
		mapper:    mapper,
	}

	m.mu.Lock()
	m.bundles[c.ID] = b
	m.mu.Unlock()
	return b, nil
}

type LocalContextInfo struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	Server    string `json:"server"`
	Namespace string `json:"namespace"`
	IsCurrent bool   `json:"is_current"`
}

// ListLocalContexts discovers all concrete contexts from ~/.kube/config so the UI can let users pick explicitly.
func (m *Manager) ListLocalContexts() ([]LocalContextInfo, error) {
	kubePath := filepath.Join(homedir.HomeDir(), ".kube", "config")
	rawCfg, err := clientcmd.LoadFromFile(kubePath)
	if err != nil {
		return nil, fmt.Errorf("load local kubeconfig (%s): %w", kubePath, err)
	}
	names := make([]string, 0, len(rawCfg.Contexts))
	for name := range rawCfg.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]LocalContextInfo, 0, len(names))
	for _, name := range names {
		ctxObj := rawCfg.Contexts[name]
		server := ""
		if cl, ok := rawCfg.Clusters[ctxObj.Cluster]; ok && cl != nil {
			server = cl.Server
		}
		ns := ctxObj.Namespace
		if ns == "" {
			ns = "default"
		}
		out = append(out, LocalContextInfo{
			Name:      name,
			Cluster:   ctxObj.Cluster,
			Server:    server,
			Namespace: ns,
			IsCurrent: name == rawCfg.CurrentContext,
		})
	}
	return out, nil
}

// ResolveClusterIdentity validates and freezes a concrete context name and API server URL
// to prevent silent context drift from external `kubectl config use-context` commands.
func (m *Manager) ResolveClusterIdentity(source, contextName, rawKubeconfig string) (resolvedCtx, serverURL, defaultNS string, err error) {
	switch source {
	case "in_cluster":
		return "in-cluster", "https://kubernetes.default.svc", "default", nil

	case "local_default":
		if strings.TrimSpace(contextName) == "" {
			return "", "", "", fmt.Errorf("%w: must select an explicit kubeconfig context to prevent context drift", domain.ErrInvalidInput)
		}
		contexts, err := m.ListLocalContexts()
		if err != nil {
			return "", "", "", err
		}
		for _, c := range contexts {
			if c.Name == contextName {
				return c.Name, c.Server, c.Namespace, nil
			}
		}
		return "", "", "", fmt.Errorf("%w: context %q not found in local ~/.kube/config", domain.ErrInvalidInput, contextName)

	case "kubeconfig", "":
		if strings.TrimSpace(rawKubeconfig) == "" {
			return "", "", "", fmt.Errorf("%w: kubeconfig YAML is required", domain.ErrInvalidInput)
		}
		rawCfg, err := clientcmd.Load([]byte(rawKubeconfig))
		if err != nil {
			return "", "", "", fmt.Errorf("%w: parse kubeconfig: %v", domain.ErrInvalidInput, err)
		}
		ctxName := strings.TrimSpace(contextName)
		if ctxName == "" {
			ctxName = rawCfg.CurrentContext
		}
		if ctxName == "" {
			for k := range rawCfg.Contexts {
				ctxName = k
				break
			}
		}
		ctxObj, ok := rawCfg.Contexts[ctxName]
		if !ok || ctxObj == nil {
			return "", "", "", fmt.Errorf("%w: context %q not found in pasted kubeconfig", domain.ErrInvalidInput, ctxName)
		}
		server := ""
		if cl, ok := rawCfg.Clusters[ctxObj.Cluster]; ok && cl != nil {
			server = cl.Server
		}
		ns := ctxObj.Namespace
		if ns == "" {
			ns = "default"
		}
		return ctxName, server, ns, nil

	default:
		return "", "", "", fmt.Errorf("%w: unsupported cluster source %q", domain.ErrInvalidInput, source)
	}
}

func (m *Manager) buildRESTConfig(c *domain.Cluster) (*rest.Config, error) {
	switch c.Source {
	case "in_cluster":
		return rest.InClusterConfig()
	case "local_default":
		if strings.TrimSpace(c.ContextName) == "" {
			return nil, fmt.Errorf("%w: cluster %q has no pinned context_name (blocked to prevent context drift)", domain.ErrForbidden, c.Name)
		}
		kubePath := filepath.Join(homedir.HomeDir(), ".kube", "config")
		loadingRules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubePath}
		overrides := &clientcmd.ConfigOverrides{
			CurrentContext: c.ContextName,
		}
		return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	case "kubeconfig", "":
		rawYAML, err := m.cipher.Decrypt(c.KubeconfigEnc)
		if err != nil {
			return nil, fmt.Errorf("decrypt kubeconfig: %w", err)
		}
		if strings.TrimSpace(rawYAML) == "" {
			return nil, fmt.Errorf("kubeconfig content is empty")
		}
		rawCfg, err := clientcmd.Load([]byte(rawYAML))
		if err != nil {
			return nil, fmt.Errorf("parse kubeconfig: %w", err)
		}
		overrides := &clientcmd.ConfigOverrides{}
		if c.ContextName != "" {
			overrides.CurrentContext = c.ContextName
		}
		return clientcmd.NewDefaultClientConfig(*rawCfg, overrides).ClientConfig()
	default:
		return nil, fmt.Errorf("unsupported cluster source: %s", c.Source)
	}
}

type ConnectionStatus struct {
	Connected     bool     `json:"connected"`
	ServerVersion string   `json:"server_version,omitempty"`
	NodeCount     int      `json:"node_count,omitempty"`
	Namespaces    []string `json:"namespaces,omitempty"`
	Error         string   `json:"error,omitempty"`
}

func (m *Manager) TestConnection(ctx context.Context, c *domain.Cluster) *ConnectionStatus {
	b, err := m.getBundle(c)
	if err != nil {
		return &ConnectionStatus{Connected: false, Error: err.Error()}
	}
	ver, err := b.clientset.Discovery().ServerVersion()
	if err != nil {
		return &ConnectionStatus{Connected: false, Error: err.Error()}
	}
	nsList, err := b.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 30})
	var namespaces []string
	if err == nil {
		for _, n := range nsList.Items {
			namespaces = append(namespaces, n.Name)
		}
	}
	nodes, err := b.clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 50})
	nodeCount := 0
	if err == nil {
		nodeCount = len(nodes.Items)
	}
	return &ConnectionStatus{
		Connected:     true,
		ServerVersion: ver.GitVersion,
		NodeCount:     nodeCount,
		Namespaces:    namespaces,
	}
}

type ClusterOverview struct {
	ClusterName    string   `json:"cluster_name"`
	ServerVersion  string   `json:"server_version"`
	Namespace      string   `json:"namespace"`
	Namespaces     []string `json:"namespaces"`
	StorageClasses []string `json:"storage_classes"`
	IngressClasses []string `json:"ingress_classes"`
	InstalledCRDs  []string `json:"installed_crds,omitempty"`
	Deployments    []string `json:"deployments"`
	Services       []string `json:"services"`
	Pods           []string `json:"pods"`
	RecentEvents   []string `json:"recent_events"`
}

func (m *Manager) GetClusterOverview(ctx context.Context, c *domain.Cluster, namespace string) (*ClusterOverview, error) {
	b, err := m.getBundle(c)
	if err != nil {
		return nil, err
	}
	if namespace == "" {
		namespace = c.Namespace
	}
	if namespace == "" {
		namespace = "default"
	}

	ver, err := b.clientset.Discovery().ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("server version: %w", err)
	}

	overview := &ClusterOverview{
		ClusterName:   c.Name,
		ServerVersion: ver.GitVersion,
		Namespace:     namespace,
	}

	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		if nsList, err := b.clientset.CoreV1().Namespaces().List(gctx, metav1.ListOptions{Limit: 30}); err == nil {
			out := make([]string, 0, len(nsList.Items))
			for _, n := range nsList.Items {
				out = append(out, n.Name)
			}
			mu.Lock()
			overview.Namespaces = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if scList, err := b.clientset.StorageV1().StorageClasses().List(gctx, metav1.ListOptions{Limit: 20}); err == nil {
			out := make([]string, 0, len(scList.Items))
			for _, sc := range scList.Items {
				out = append(out, sc.Name)
			}
			mu.Lock()
			overview.StorageClasses = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if icList, err := b.clientset.NetworkingV1().IngressClasses().List(gctx, metav1.ListOptions{Limit: 20}); err == nil {
			out := make([]string, 0, len(icList.Items))
			for _, ic := range icList.Items {
				out = append(out, ic.Name)
			}
			mu.Lock()
			overview.IngressClasses = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
		if crdList, err := b.dynamic.Resource(crdGVR).List(gctx, metav1.ListOptions{Limit: 30}); err == nil {
			out := make([]string, 0, len(crdList.Items))
			for _, item := range crdList.Items {
				out = append(out, item.GetName())
			}
			mu.Lock()
			overview.InstalledCRDs = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if deps, err := b.clientset.AppsV1().Deployments(namespace).List(gctx, metav1.ListOptions{Limit: 30}); err == nil {
			out := make([]string, 0, len(deps.Items))
			for _, d := range deps.Items {
				out = append(out, fmt.Sprintf("%s (%d/%d ready)", d.Name, d.Status.ReadyReplicas, d.Status.Replicas))
			}
			mu.Lock()
			overview.Deployments = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if svcs, err := b.clientset.CoreV1().Services(namespace).List(gctx, metav1.ListOptions{Limit: 30}); err == nil {
			out := make([]string, 0, len(svcs.Items))
			for _, s := range svcs.Items {
				out = append(out, fmt.Sprintf("%s (%s)", s.Name, s.Spec.Type))
			}
			mu.Lock()
			overview.Services = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if pods, err := b.clientset.CoreV1().Pods(namespace).List(gctx, metav1.ListOptions{Limit: 30}); err == nil {
			out := make([]string, 0, len(pods.Items))
			for _, p := range pods.Items {
				out = append(out, fmt.Sprintf("%s [%s]", p.Name, p.Status.Phase))
			}
			mu.Lock()
			overview.Pods = out
			mu.Unlock()
		}
		return nil
	})
	g.Go(func() error {
		if evs, err := b.clientset.CoreV1().Events(namespace).List(gctx, metav1.ListOptions{Limit: 20}); err == nil {
			var out []string
			for _, e := range evs.Items {
				if e.Type == corev1.EventTypeWarning {
					out = append(out, fmt.Sprintf("[%s] %s/%s: %s", e.Reason, e.InvolvedObject.Kind, e.InvolvedObject.Name, e.Message))
				}
			}
			mu.Lock()
			overview.RecentEvents = out
			mu.Unlock()
		}
		return nil
	})
	_ = g.Wait()

	return overview, nil
}

// resolveDynamicMapping maps friendly resource names (pods, sts, ingress, pvc, crd, or group/version/kind) to RESTMapping.
func (m *Manager) resolveDynamicMapping(b *clusterBundle, kindOrResource string) (*meta.RESTMapping, error) {
	raw := strings.TrimSpace(kindOrResource)
	if raw == "" {
		return nil, fmt.Errorf("%w: resource kind is required", domain.ErrInvalidInput)
	}

	// Support explicit "group/version/Kind" (e.g., "cache.kubeforge.io/v1alpha1/RedisCluster")
	if parts := strings.Split(raw, "/"); len(parts) == 3 {
		gk := schema.GroupKind{Group: parts[0], Kind: parts[2]}
		mapping, err := b.mapper.RESTMapping(gk, parts[1])
		if err != nil {
			b.discovery.Invalidate()
			mapping, err = b.mapper.RESTMapping(gk, parts[1])
		}
		return mapping, err
	}

	aliasMap := map[string]schema.GroupVersionResource{
		"pod": {Group: "", Version: "v1", Resource: "pods"}, "pods": {Group: "", Version: "v1", Resource: "pods"}, "po": {Group: "", Version: "v1", Resource: "pods"},
		"service": {Group: "", Version: "v1", Resource: "services"}, "services": {Group: "", Version: "v1", Resource: "services"}, "svc": {Group: "", Version: "v1", Resource: "services"},
		"event": {Group: "", Version: "v1", Resource: "events"}, "events": {Group: "", Version: "v1", Resource: "events"}, "ev": {Group: "", Version: "v1", Resource: "events"},
		"configmap": {Group: "", Version: "v1", Resource: "configmaps"}, "configmaps": {Group: "", Version: "v1", Resource: "configmaps"}, "cm": {Group: "", Version: "v1", Resource: "configmaps"},
		"secret": {Group: "", Version: "v1", Resource: "secrets"}, "secrets": {Group: "", Version: "v1", Resource: "secrets"},
		"pvc": {Group: "", Version: "v1", Resource: "persistentvolumeclaims"}, "persistentvolumeclaim": {Group: "", Version: "v1", Resource: "persistentvolumeclaims"}, "persistentvolumeclaims": {Group: "", Version: "v1", Resource: "persistentvolumeclaims"},
		"pv": {Group: "", Version: "v1", Resource: "persistentvolumes"}, "persistentvolume": {Group: "", Version: "v1", Resource: "persistentvolumes"}, "persistentvolumes": {Group: "", Version: "v1", Resource: "persistentvolumes"},
		"serviceaccount": {Group: "", Version: "v1", Resource: "serviceaccounts"}, "serviceaccounts": {Group: "", Version: "v1", Resource: "serviceaccounts"}, "sa": {Group: "", Version: "v1", Resource: "serviceaccounts"},
		"namespace": {Group: "", Version: "v1", Resource: "namespaces"}, "namespaces": {Group: "", Version: "v1", Resource: "namespaces"}, "ns": {Group: "", Version: "v1", Resource: "namespaces"},
		"node": {Group: "", Version: "v1", Resource: "nodes"}, "nodes": {Group: "", Version: "v1", Resource: "nodes"},
		"deployment": {Group: "apps", Version: "v1", Resource: "deployments"}, "deployments": {Group: "apps", Version: "v1", Resource: "deployments"}, "deploy": {Group: "apps", Version: "v1", Resource: "deployments"},
		"statefulset": {Group: "apps", Version: "v1", Resource: "statefulsets"}, "statefulsets": {Group: "apps", Version: "v1", Resource: "statefulsets"}, "sts": {Group: "apps", Version: "v1", Resource: "statefulsets"},
		"daemonset": {Group: "apps", Version: "v1", Resource: "daemonsets"}, "daemonsets": {Group: "apps", Version: "v1", Resource: "daemonsets"}, "ds": {Group: "apps", Version: "v1", Resource: "daemonsets"},
		"job": {Group: "batch", Version: "v1", Resource: "jobs"}, "jobs": {Group: "batch", Version: "v1", Resource: "jobs"},
		"cronjob": {Group: "batch", Version: "v1", Resource: "cronjobs"}, "cronjobs": {Group: "batch", Version: "v1", Resource: "cronjobs"}, "cj": {Group: "batch", Version: "v1", Resource: "cronjobs"},
		"ingress": {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, "ingresses": {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, "ing": {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
		"networkpolicy": {Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}, "networkpolicies": {Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}, "netpol": {Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},
		"hpa": {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"}, "horizontalpodautoscaler": {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"}, "horizontalpodautoscalers": {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},
		"pdb": {Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"}, "poddisruptionbudget": {Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"}, "poddisruptionbudgets": {Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"},
		"crd": {Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}, "crds": {Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}, "customresourcedefinition": {Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}, "customresourcedefinitions": {Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"},
	}

	lower := strings.ToLower(raw)
	if gvr, ok := aliasMap[lower]; ok {
		gvk, err := b.mapper.KindFor(gvr)
		if err == nil {
			return b.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		}
	}

	// Fallback: ask discovery RESTMapper by resource name or Kind (supports arbitrary CRDs/CRs)
	gvr, err := b.mapper.ResourceFor(schema.GroupVersionResource{Resource: lower})
	if err != nil {
		b.discovery.Invalidate()
		gvr, err = b.mapper.ResourceFor(schema.GroupVersionResource{Resource: lower})
	}
	if err == nil {
		if gvk, kErr := b.mapper.KindFor(gvr); kErr == nil {
			return b.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		}
	}
	return b.mapper.RESTMapping(schema.GroupKind{Kind: raw})
}

func (m *Manager) ListResources(ctx context.Context, c *domain.Cluster, kind, namespace string) (string, error) {
	b, err := m.getBundle(c)
	if err != nil {
		return "", err
	}
	if namespace == "" {
		namespace = c.Namespace
	}
	if namespace == "" {
		namespace = "default"
	}

	// Fast typed summaries for core high-frequency troubleshooting kinds
	var lines []string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "pod", "pods", "po":
		list, err := b.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{Limit: 50})
		if err != nil {
			return "", err
		}
		for _, p := range list.Items {
			restarts := int32(0)
			for _, cs := range p.Status.ContainerStatuses {
				restarts += cs.RestartCount
			}
			lines = append(lines, fmt.Sprintf("%s | phase=%s | restarts=%d | node=%s", p.Name, p.Status.Phase, restarts, p.Spec.NodeName))
		}
	case "deployment", "deployments", "deploy":
		list, err := b.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{Limit: 50})
		if err != nil {
			return "", err
		}
		for _, d := range list.Items {
			lines = append(lines, fmt.Sprintf("%s | ready=%d/%d | updated=%d", d.Name, d.Status.ReadyReplicas, d.Status.Replicas, d.Status.UpdatedReplicas))
		}
	case "service", "services", "svc":
		list, err := b.clientset.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{Limit: 50})
		if err != nil {
			return "", err
		}
		for _, s := range list.Items {
			lines = append(lines, fmt.Sprintf("%s | type=%s | clusterIP=%s", s.Name, s.Spec.Type, s.Spec.ClusterIP))
		}
	case "event", "events", "ev":
		list, err := b.clientset.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{Limit: 30})
		if err != nil {
			return "", err
		}
		for _, e := range list.Items {
			lines = append(lines, fmt.Sprintf("[%s/%s] %s/%s: %s", e.Type, e.Reason, e.InvolvedObject.Kind, e.InvolvedObject.Name, e.Message))
		}
	default:
		// Generic dynamic client listing (StatefulSet, DaemonSet, Ingress, PVC, HPA, CRD, arbitrary CRs)
		mapping, err := m.resolveDynamicMapping(b, kind)
		if err != nil {
			return "", fmt.Errorf("resolve resource %q: %w", kind, err)
		}
		var dr dynamic.ResourceInterface
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			dr = b.dynamic.Resource(mapping.Resource).Namespace(namespace)
		} else {
			dr = b.dynamic.Resource(mapping.Resource)
		}
		uList, err := dr.List(ctx, metav1.ListOptions{Limit: 50})
		if err != nil {
			return "", err
		}
		for _, item := range uList.Items {
			summary := summarizeUnstructured(&item)
			lines = append(lines, summary)
		}
	}

	if len(lines) == 0 {
		return fmt.Sprintf("No %s found in namespace %q", kind, namespace), nil
	}
	return strings.Join(lines, "\n"), nil
}

// GetResourceYAML fetches a single K8s resource (built-in or CR) as clean YAML, redacting Secret data.
func (m *Manager) GetResourceYAML(ctx context.Context, c *domain.Cluster, kind, name, namespace string) (string, error) {
	obj, err := m.resourceObject(ctx, c, kind, name, namespace)
	if err != nil {
		return "", err
	}
	return sanitizeResourceForInspection(obj), nil
}

// MatchesProjection uses the complete object, independent of LLM context limits.
func (m *Manager) MatchesProjection(ctx context.Context, c *domain.Cluster, a *domain.ApprovalRequest) (bool, error) {
	obj, err := m.resourceObject(ctx, c, a.TargetKind, a.TargetName, a.Namespace)
	if err != nil {
		return false, err
	}
	if a.TargetUID == "" || string(obj.GetUID()) != a.TargetUID {
		return false, domain.ErrConflict
	}
	var expected unstructured.Unstructured
	raw, err := sigsyaml.YAMLToJSON([]byte(a.ProjectedYAML))
	if err != nil {
		return false, err
	}
	if err := expected.UnmarshalJSON(raw); err != nil {
		return false, err
	}
	spec, found, err := unstructured.NestedMap(expected.Object, "spec")
	if err != nil || !found || len(spec) == 0 {
		return false, domain.ErrInvalidInput
	}
	return reflect.DeepEqual(spec, obj.Object["spec"]), nil
}
func (m *Manager) resourceObject(ctx context.Context, c *domain.Cluster, kind, name, namespace string) (*unstructured.Unstructured, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: resource name is required", domain.ErrInvalidInput)
	}
	b, err := m.getBundle(c)
	if err != nil {
		return nil, err
	}
	if namespace == "" {
		namespace = c.Namespace
	}
	if namespace == "" {
		namespace = "default"
	}

	mapping, err := m.resolveDynamicMapping(b, kind)
	if err != nil {
		return nil, fmt.Errorf("resolve resource %q: %w", kind, err)
	}
	var dr dynamic.ResourceInterface
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		dr = b.dynamic.Resource(mapping.Resource).Namespace(namespace)
	} else {
		dr = b.dynamic.Resource(mapping.Resource)
	}

	obj, err := dr.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return obj, nil
}

func summarizeUnstructured(obj *unstructured.Unstructured) string {
	parts := []string{obj.GetName()}
	if ns := obj.GetNamespace(); ns != "" {
		parts = append(parts, "ns="+ns)
	}
	if phase, found, _ := unstructured.NestedString(obj.Object, "status", "phase"); found && phase != "" {
		parts = append(parts, "phase="+phase)
	}
	if ready, found, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas"); found {
		desired, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
		parts = append(parts, fmt.Sprintf("ready=%d/%d", ready, desired))
	}
	if created := obj.GetCreationTimestamp(); !created.IsZero() {
		parts = append(parts, "created="+created.Format("2006-01-02T15:04Z"))
	}
	return strings.Join(parts, " | ")
}

func sanitizeResourceForInspection(obj *unstructured.Unstructured) string {
	cp := obj.DeepCopy()
	unstructured.RemoveNestedField(cp.Object, "metadata", "managedFields")
	// Never expose raw Secret values to LLM context or logs
	if strings.EqualFold(cp.GetKind(), "Secret") {
		if data, ok := cp.Object["data"].(map[string]any); ok {
			redacted := make(map[string]any, len(data))
			for k := range data {
				redacted[k] = "<REDACTED>"
			}
			cp.Object["data"] = redacted
		}
		if sdata, ok := cp.Object["stringData"].(map[string]any); ok {
			redacted := make(map[string]any, len(sdata))
			for k := range sdata {
				redacted[k] = "<REDACTED>"
			}
			cp.Object["stringData"] = redacted
		}
	}
	y, err := sigsyaml.Marshal(cp.Object)
	if err != nil {
		return ""
	}
	out := strings.TrimSpace(string(y))
	if len(out) > 16*1024 {
		return out[:16*1024] + "\n# ...(truncated)"
	}
	return out
}

func (m *Manager) GetPodLogs(ctx context.Context, c *domain.Cluster, namespace, podName, container string, tailLines int64, previous bool, sinceSeconds int64) (string, error) {
	b, err := m.getBundle(c)
	if err != nil {
		return "", err
	}
	if namespace == "" {
		namespace = c.Namespace
	}
	if tailLines <= 0 || tailLines > 200 {
		tailLines = 80
	}
	opts := &corev1.PodLogOptions{
		Container: container,
		TailLines: &tailLines,
		Previous:  previous,
	}
	if sinceSeconds > 0 {
		opts.SinceSeconds = &sinceSeconds
	}
	stream, err := b.clientset.CoreV1().Pods(namespace).GetLogs(podName, opts).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = stream.Close() }()

	var buf bytes.Buffer
	_, err = io.Copy(&buf, io.LimitReader(stream, 16*1024))
	if err != nil {
		return "", err
	}
	// Wrap logs clearly to mitigate prompt injection from untrusted pod output.
	return fmt.Sprintf("<UNTRUSTED_POD_LOGS pod=%q namespace=%q previous=%v>\n%s\n</UNTRUSTED_POD_LOGS>", podName, namespace, previous, buf.String()), nil
}

type DryRunResult struct {
	Success               bool     `json:"success"`
	PreviousYAML          string   `json:"previous_yaml"`
	ProjectedYAML         string   `json:"projected_yaml"`
	UnifiedDiff           string   `json:"unified_diff"`
	Messages              []string `json:"messages"`
	TargetKind            string   `json:"target_kind,omitempty"`
	TargetName            string   `json:"target_name,omitempty"`
	TargetNamespace       string   `json:"target_namespace,omitempty"`
	TargetUID             string   `json:"target_uid,omitempty"`
	TargetResourceVersion string   `json:"target_resource_version,omitempty"`
	GitOpsManagedBy       string   `json:"gitops_managed_by,omitempty"`
}

// DryRunAndDiff runs Server-Side Apply Dry-Run against the target cluster and produces a unified diff.
func (m *Manager) DryRunAndDiff(ctx context.Context, c *domain.Cluster, defaultNamespace, rawYAML string) (*DryRunResult, error) {
	b, err := m.getBundle(c)
	if err != nil {
		return nil, err
	}
	return m.applyInternal(ctx, b, c, defaultNamespace, rawYAML, true, false, nil)
}

func claimed(a *domain.ApprovalRequest) bool {
	return a != nil && (a.Status == domain.ApprovalExecuting || a.Status == domain.ApprovalApproved || a.Status == domain.ApprovalExecuted && a.RollbackStatus == "rolling_back")
}

func (m *Manager) CheckPRTarget(ctx context.Context, c *domain.Cluster, a *domain.ApprovalRequest) error {
	if !claimed(a) ||
		c == nil ||
		c.ReadOnly ||
		c.Environment == domain.EnvProd && !m.allowProdWrite ||
		a.ClusterID != c.ID ||
		a.DeliveryChannel != "gitops_pr" ||
		a.TargetUID == "" ||
		a.TargetResourceVersion == "" {
		return domain.ErrForbidden
	}
	if err := manifest.CheckTarget(a.ManifestYAML, a.Namespace, a.TargetKind, a.TargetName); err != nil {
		return err
	}
	dry, err := m.DryRunDiffWithMetadata(ctx, c, a.Namespace, a.ManifestYAML)
	if err != nil {
		return err
	}
	if dry.TargetUID != a.TargetUID || dry.TargetNamespace != a.Namespace || dry.TargetResourceVersion != a.TargetResourceVersion {
		return domain.ErrConflict
	}
	return nil
}

func (m *Manager) ApplyApproved(ctx context.Context, c *domain.Cluster, a *domain.ApprovalRequest) (*DryRunResult, error) {
	if !claimed(a) ||
		c == nil ||
		c.ID != a.ClusterID ||
		a.TargetUID == "" ||
		a.TargetResourceVersion == "" ||
		a.DeliveryChannel != "direct_apply" ||
		a.GitOpsManagedBy != "" ||
		strings.EqualFold(c.DeliveryMode, "gitops_pr") {
		return nil, fmt.Errorf("%w: invalid direct apply binding", domain.ErrForbidden)
	}
	if err := manifest.CheckTarget(a.ManifestYAML, a.Namespace, a.TargetKind, a.TargetName); err != nil {
		return nil, err
	}
	return m.applyChecked(ctx, c, a.Namespace, a.ManifestYAML, false, a)
}
func (m *Manager) applyChecked(ctx context.Context, c *domain.Cluster, defaultNamespace, rawYAML string, forceConflicts bool, approved *domain.ApprovalRequest) (*DryRunResult, error) {
	if c.ReadOnly {
		return nil, fmt.Errorf("%w: cluster %q is configured as read-only", domain.ErrForbidden, c.Name)
	}
	if c.Environment == domain.EnvProd && !m.allowProdWrite {
		return nil, fmt.Errorf("%w: mutations to production cluster %q are disabled by security policy", domain.ErrForbidden, c.Name)
	}
	b, err := m.getBundle(c)
	if err != nil {
		return nil, err
	}
	return m.applyInternal(ctx, b, c, defaultNamespace, rawYAML, false, forceConflicts, approved)
}

func (m *Manager) applyInternal(ctx context.Context, b *clusterBundle, c *domain.Cluster, defaultNamespace, rawYAML string, dryRun, forceConflicts bool, approved *domain.ApprovalRequest) (*DryRunResult, error) {
	docs, err := manifest.SplitYAMLDocuments(rawYAML)
	if err != nil {
		return nil, err
	}
	if defaultNamespace == "" {
		defaultNamespace = c.Namespace
	}
	if defaultNamespace == "" {
		defaultNamespace = "default"
	}

	res := &DryRunResult{Success: true}
	var prevDocs, nextDocs []string

	for _, doc := range docs {
		jsonBytes, err := sigsyaml.YAMLToJSON([]byte(doc))
		if err != nil {
			return nil, fmt.Errorf("convert yaml to json: %w", err)
		}
		var obj unstructured.Unstructured
		if err := json.Unmarshal(jsonBytes, &obj); err != nil {
			return nil, fmt.Errorf("unmarshal unstructured: %w", err)
		}

		gvk := obj.GroupVersionKind()
		mapping, err := b.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			// Refresh discovery cache once in case a new CRD was installed.
			b.discovery.Invalidate()
			mapping, err = b.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
			if err != nil {
				return nil, fmt.Errorf("resolve REST mapping for %s: %w", gvk.String(), err)
			}
		}

		var dr dynamic.ResourceInterface
		targetNS := obj.GetNamespace()
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			if targetNS == "" {
				targetNS = defaultNamespace
				obj.SetNamespace(targetNS)
			}
			dr = b.dynamic.Resource(mapping.Resource).Namespace(targetNS)
		} else {
			dr = b.dynamic.Resource(mapping.Resource)
		}

		// Fetch existing resource for clean diffing.
		existing, getErr := dr.Get(ctx, obj.GetName(), metav1.GetOptions{})
		if getErr == nil && existing != nil {
			prevDocs = append(prevDocs, sanitizeForDiff(existing))
			res.TargetUID = string(existing.GetUID())
			res.TargetResourceVersion = existing.GetResourceVersion()
			if owner := DetectGitOpsOwner(existing); owner != "" {
				res.GitOpsManagedBy = owner
			}
		} else if getErr != nil && !apierrors.IsNotFound(getErr) {
			return nil, fmt.Errorf("get existing %s/%s: %w", gvk.Kind, obj.GetName(), getErr)
		} else if owner := DetectGitOpsOwner(&obj); owner != "" {
			res.GitOpsManagedBy = owner
		}
		res.TargetKind = gvk.Kind
		if res.TargetKind == "" {
			res.TargetKind = obj.GetKind()
		}
		res.TargetName = obj.GetName()
		res.TargetNamespace = targetNS

		if approved != nil {
			if targetNS != approved.Namespace ||
				mapping.Scope.Name() != meta.RESTScopeNameNamespace ||
				res.GitOpsManagedBy != "" ||
				DetectGitOpsOwner(&obj) != "" ||
				res.TargetUID != approved.TargetUID ||
				res.TargetResourceVersion != approved.TargetResourceVersion {
				return nil, fmt.Errorf("%w: target changed since approval", domain.ErrConflict)
			}
			obj.SetResourceVersion(approved.TargetResourceVersion)
			obj.SetUID(existing.GetUID())
		}
		patchBytes, err := json.Marshal(&obj)
		if err != nil {
			return nil, err
		}
		force := forceConflicts
		patchOpts := metav1.PatchOptions{
			FieldManager: FieldManager,
			Force:        &force,
		}
		if dryRun {
			patchOpts.DryRun = []string{metav1.DryRunAll}
		}

		applied, err := dr.Patch(ctx, obj.GetName(), types.ApplyPatchType, patchBytes, patchOpts)
		if err != nil {
			return nil, fmt.Errorf("server-side apply (%v) %s/%s: %w", gvk.Kind, obj.GetName(), dryRunLabel(dryRun), err)
		}
		nextDocs = append(nextDocs, sanitizeForDiff(applied))
		res.Messages = append(res.Messages, fmt.Sprintf("%s %s/%s (namespace=%s) %s succeeded",
			gvk.Kind, obj.GetName(), gvk.Version, targetNS, dryRunLabel(dryRun)))
	}

	res.PreviousYAML = strings.Join(prevDocs, "\n---\n")
	res.ProjectedYAML = strings.Join(nextDocs, "\n---\n")
	diff, err := k8sdiff.Unified("cluster/live.yaml", "proposed/manifest.yaml", res.PreviousYAML, res.ProjectedYAML)
	if err == nil {
		res.UnifiedDiff = diff
	}
	return res, nil
}

func dryRunLabel(dryRun bool) string {
	if dryRun {
		return "dry-run"
	}
	return "apply"
}

// sanitizeForDiff strips noisy server-managed metadata so Unified Diff stays crisp and readable.
func sanitizeForDiff(obj *unstructured.Unstructured) string {
	cp := obj.DeepCopy()
	unstructured.RemoveNestedField(cp.Object, "metadata", "managedFields")
	if annotations, found, _ := unstructured.NestedMap(cp.Object, "metadata", "annotations"); found && annotations != nil {
		delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
		if len(annotations) == 0 {
			unstructured.RemoveNestedField(cp.Object, "metadata", "annotations")
		} else {
			_ = unstructured.SetNestedMap(cp.Object, annotations, "metadata", "annotations")
		}
	}
	unstructured.RemoveNestedField(cp.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(cp.Object, "metadata", "uid")
	unstructured.RemoveNestedField(cp.Object, "metadata", "generation")
	unstructured.RemoveNestedField(cp.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(cp.Object, "status")
	// Keep schema GVK explicit
	_ = schema.GroupVersionKind{}
	y, err := sigsyaml.Marshal(cp.Object)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(y))
}
