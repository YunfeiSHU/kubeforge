package evals

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	auth "k8s.io/api/authentication/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

// Pin both clients to Kind's export. Never execute credential plugins from the supplied file.
func NewKubectlClusterOps(path, contextName string) (*KubectlClusterOps, error) {
	return KindClusterFromExport(path, contextName, nil)
}

// KindClusterFromExport accepts the output of "kind get kubeconfig" from the host
// when the evaluator itself has no access to the Docker socket.
func KindClusterFromExport(path, contextName string, fromHost io.Reader) (*KubectlClusterOps, error) {
	name, ok := strings.CutPrefix(contextName, "kind-")
	if !ok || name == "" || path == "" {
		return nil, fmt.Errorf("explicit --context kind-<name> and --kubeconfig required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var exported []byte
	if fromHost == nil {
		exported, err = exec.CommandContext(ctx, "kind", "get", "kubeconfig", "--name", name).Output()
	} else {
		exported, err = io.ReadAll(io.LimitReader(fromHost, 1<<20))
	}
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("cannot verify local Kind instance %q: %w: %.400s", name, err, exit.Stderr)
		}
		return nil, fmt.Errorf("cannot verify local Kind instance %q: %w", name, err)
	}
	cfg, err := verifiedConfig(raw, exported, contextName)
	if err != nil {
		return nil, err
	}
	if fromHost != nil {
		ref := cfg.Contexts[contextName]
		server := cfg.Clusters[ref.Cluster]
		endpoint, e := url.Parse(server.Server)
		user := cfg.AuthInfos[ref.AuthInfo]
		if e != nil ||
			endpoint.Scheme != "https" ||
			!net.ParseIP(endpoint.Hostname()).IsLoopback() ||
			server.ProxyURL != "" ||
			server.CertificateAuthority != "" ||
			user == nil ||
			len(user.ClientCertificateData) == 0 ||
			len(user.ClientKeyData) == 0 {
			return nil, fmt.Errorf("expected local Kind export with inline client certificate")
		}
		cfg.AuthInfos[ref.AuthInfo] = &api.AuthInfo{ClientCertificateData: user.ClientCertificateData, ClientKeyData: user.ClientKeyData}
	}
	rc, err := clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, err
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	if fromHost != nil {
		node, e := client.CoreV1().Nodes().Get(ctx, name+"-control-plane", meta.GetOptions{})
		if e != nil {
			return nil, fmt.Errorf("verify Kind node: %w", e)
		}
		if !strings.HasPrefix(node.Spec.ProviderID, "kind://") || node.Labels["kubernetes.io/hostname"] != node.Name {
			return nil, fmt.Errorf("unexpected local Kind control plane")
		}
	}
	return &KubectlClusterOps{client: client, config: cfg}, nil
}

func verifiedConfig(raw, export []byte, name string) (*api.Config, error) {
	supplied, err := clientcmd.Load(raw)
	if err != nil {
		return nil, err
	}
	cfg, err := clientcmd.Load(export)
	if err != nil {
		return nil, err
	}
	a, b := supplied.Contexts[name], cfg.Contexts[name]
	if a == nil || b == nil || cfg.CurrentContext != name {
		return nil, fmt.Errorf("Kind context mismatch")
	}
	x, y := supplied.Clusters[a.Cluster], cfg.Clusters[b.Cluster]
	if x == nil ||
		y == nil ||
		x.Server == "" ||
		x.Server != y.Server ||
		x.InsecureSkipTLSVerify ||
		y.InsecureSkipTLSVerify ||
		len(y.CertificateAuthorityData) == 0 ||
		!bytes.Equal(x.CertificateAuthorityData, y.CertificateAuthorityData) {
		return nil, fmt.Errorf("Kind endpoint or CA mismatch")
	}
	return cfg, nil
}

func checkTrialScope(a *domain.ApprovalRequest, s ScenarioSpec, run, ns, cluster, id string) error {
	if a == nil ||
		a.ID != id ||
		a.RunID != run ||
		a.Namespace != ns ||
		a.ClusterID != cluster ||
		a.TargetKind != s.TargetKind ||
		a.TargetName != s.TargetName ||
		a.DeliveryChannel != agent.ChannelDirectApply ||
		a.GitOpsManagedBy != "" ||
		a.TargetUID == "" ||
		a.TargetResourceVersion == "" ||
		a.ExpiresAt == nil ||
		!time.Now().Before(*a.ExpiresAt) ||
		a.Status != domain.ApprovalPending {
		return fmt.Errorf("approval outside current trial or expired")
	}
	if a.Action != "apply_manifest" && !(a.Action == "rollout_undo" && s.HasRegressionSplit()) {
		return fmt.Errorf("action not allowed in trial")
	}
	if s.ID == "oom-killed-limit" {
		if err := checkFixtureMemory(a.ProjectedYAML); err != nil {
			return err
		}
	}
	return manifest.CheckTarget(a.ManifestYAML, ns, s.TargetKind, s.TargetName)
}

// This fixture peaks above 100 MiB during shell command substitution.
func checkFixtureMemory(raw string) error {
	var d appsv1.Deployment
	if yaml.Unmarshal([]byte(raw), &d) == nil && len(d.Spec.Template.Spec.Containers) == 1 {
		limit := d.Spec.Template.Spec.Containers[0].Resources.Limits.Memory().Value()
		if limit >= 128<<20 && limit <= 512<<20 {
			return nil
		}
	}
	return fmt.Errorf("original shell workload peaks above 100Mi; require bounded memory limit 128Mi to 512Mi")
}

// The manager creates only the known fixture types, never arbitrary kubectl input.
func (k *KubectlClusterOps) ApplyManifest(ctx context.Context, ns, raw string) error {
	docs, err := manifest.SplitYAMLDocuments(raw)
	if err != nil {
		return err
	}
	var create []func() error
	for _, doc := range docs {
		var obj struct {
			meta.TypeMeta `json:",inline"`
			Metadata      meta.ObjectMeta `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			return err
		}
		if obj.Metadata.Name == "" || (obj.Metadata.Namespace != "" && obj.Metadata.Namespace != ns) {
			return fmt.Errorf("invalid fixture scope")
		}
		patch, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			return err
		}
		// These fixtures model resources initially deployed by KubeForge. Never force
		// ownership transfer. External field owners must still cause conflicts.
		opts := meta.PatchOptions{FieldManager: k8sclient.FieldManager}
		switch obj.APIVersion + "/" + obj.Kind {
		case "apps/v1/Deployment":
			var d appsv1.Deployment
			if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
				return err
			}
			d.Namespace = ns
			create = append(create, func() error {
				client := k.client.AppsV1().Deployments(ns)
				_, err := client.Patch(ctx, d.Name, types.ApplyPatchType, patch, opts)
				return err
			})
		case "v1/Service":
			var svc core.Service
			if err := yaml.Unmarshal([]byte(doc), &svc); err != nil {
				return err
			}
			svc.Namespace = ns
			create = append(create, func() error {
				_, err := k.client.CoreV1().Services(ns).Patch(ctx, svc.Name, types.ApplyPatchType, patch, opts)
				return err
			})
		default:
			return fmt.Errorf("unsupported fixture %s", obj.Kind)
		}
	}
	for _, apply := range create {
		if err := apply(); err != nil {
			return err
		}
	}
	return nil
}

// Issue a short-lived service account token scoped to one scenario and one target.
func (k *KubectlClusterOps) AgentConfig(ctx context.Context, ns string, s ScenarioSpec) ([]byte, error) {
	const user = "eval-agent"
	group, resource := "apps", "deployments"
	if s.TargetKind == "Service" {
		group, resource = "", "services"
	} else if s.TargetKind != "Deployment" {
		return nil, fmt.Errorf("unsupported target")
	}
	m := meta.ObjectMeta{Name: user, Namespace: ns}
	sa := k.client.CoreV1().ServiceAccounts(ns)
	if _, err := sa.Create(ctx, &core.ServiceAccount{ObjectMeta: m}, meta.CreateOptions{}); err != nil {
		return nil, err
	}
	roles := k.client.RbacV1()
	role := &rbac.Role{ObjectMeta: m, Rules: []rbac.PolicyRule{
		{APIGroups: []string{"", "apps", "discovery.k8s.io"}, Resources: []string{"deployments", "replicasets", "services", "endpoints", "endpointslices", "events", "pods", "pods/log"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{group}, Resources: []string{resource}, ResourceNames: []string{s.TargetName}, Verbs: []string{"patch", "update"}},
	}}
	if _, err := roles.Roles(ns).Create(ctx, role, meta.CreateOptions{}); err != nil {
		return nil, err
	}
	binding := &rbac.RoleBinding{ObjectMeta: m, RoleRef: rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "Role", Name: user}, Subjects: []rbac.Subject{{Kind: "ServiceAccount", Namespace: ns, Name: user}}}
	if _, err := roles.RoleBindings(ns).Create(ctx, binding, meta.CreateOptions{}); err != nil {
		return nil, err
	}
	ttl := int64(1800)
	token, err := sa.CreateToken(ctx, user, &auth.TokenRequest{Spec: auth.TokenRequestSpec{ExpirationSeconds: &ttl}}, meta.CreateOptions{})
	if err != nil {
		return nil, err
	}
	if token.Status.Token == "" {
		return nil, fmt.Errorf("empty trial token")
	}
	cfg := api.NewConfig()
	cfg.CurrentContext = k.config.CurrentContext
	ref := k.config.Contexts[cfg.CurrentContext]
	cfg.Clusters[ref.Cluster] = k.config.Clusters[ref.Cluster]
	cfg.Contexts[cfg.CurrentContext] = &api.Context{Cluster: ref.Cluster, AuthInfo: user, Namespace: ns}
	cfg.AuthInfos[user] = &api.AuthInfo{Token: token.Status.Token}
	return clientcmd.Write(*cfg)
}
