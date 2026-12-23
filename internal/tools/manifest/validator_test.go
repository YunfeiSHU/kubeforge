package manifest

import (
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

func TestValidateHardenedManifestPasses(t *testing.T) {
	yamlDoc := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web-api
  namespace: dev
spec:
  replicas: 2
  template:
    spec:
      securityContext:
        runAsNonRoot: true
      containers:
        - name: api
          image: ghcr.io/example/api:1.2.0
          resources:
            requests:
              cpu: 100m
              memory: 128Mi
            limits:
              cpu: 500m
              memory: 512Mi
          readinessProbe:
            httpGet:
              path: /healthz
              port: 8080
          livenessProbe:
            httpGet:
              path: /healthz
              port: 8080
`
	report := Validate(yamlDoc)
	if !report.Valid {
		t.Fatalf("expected hardened manifest to be valid, got findings: %+v", report.Findings)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("expected 0 findings for hardened manifest, got: %+v", report.Findings)
	}
}

func TestValidateBlocksPrivilegedContainer(t *testing.T) {
	yamlDoc := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: unsafe-app
spec:
  template:
    spec:
      containers:
        - name: app
          image: nginx:latest
          securityContext:
            privileged: true
`
	report := Validate(yamlDoc)
	if report.Valid {
		t.Fatalf("expected privileged container manifest to fail validation")
	}
	foundPriv := false
	for _, f := range report.Findings {
		if f.Rule == "security-no-privileged" && f.Severity == SeverityError {
			foundPriv = true
		}
	}
	if !foundPriv {
		t.Fatalf("expected security-no-privileged ERROR finding, got: %+v", report.Findings)
	}
}

func TestValidateBlocksPrivilegedInitContainerAndCronJob(t *testing.T) {
	yamlDoc := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: init-priv
spec:
  template:
    spec:
      securityContext:
        runAsNonRoot: true
      initContainers:
        - name: setup
          image: busybox:1.36.1
          securityContext:
            privileged: true
      containers:
        - name: app
          image: ghcr.io/org/app:1.0.0
          resources:
            requests: { cpu: 50m, memory: 64Mi }
            limits: { cpu: 100m, memory: 128Mi }
          readinessProbe: { tcpSocket: { port: 8080 } }
          livenessProbe: { tcpSocket: { port: 8080 } }
---
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly-sync
spec:
  schedule: "0 2 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: sync
              image: registry.internal:5000/sync-tool
              securityContext:
                privileged: true
`
	report := Validate(yamlDoc)
	if report.Valid {
		t.Fatalf("expected privileged initContainer and CronJob to fail validation")
	}
	privCount := 0
	unpinnedFound := false
	probeWarn := false
	for _, f := range report.Findings {
		if f.Rule == "security-no-privileged" && f.Severity == SeverityError {
			privCount++
		}
		if f.Rule == "image-tag-pinned" {
			unpinnedFound = true
		}
		if f.Rule == "missing-readiness-probe" || f.Rule == "missing-liveness-probe" {
			probeWarn = true
		}
	}
	if privCount != 2 {
		t.Fatalf("expected 2 security-no-privileged errors (initContainer + CronJob), got %d (%+v)", privCount, report.Findings)
	}
	if !unpinnedFound {
		t.Fatalf("expected registry.internal:5000/sync-tool without tag to be flagged as unpinned")
	}
	if probeWarn {
		t.Fatalf("CronJob should not trigger missing probe warnings, got: %+v", report.Findings)
	}
}

func TestHasPinnedImageVersion(t *testing.T) {
	cases := map[string]bool{
		"nginx":                                false,
		"nginx:latest":                         false,
		"registry.internal:5000/my-app":        false,
		"registry.internal:5000/my-app:latest": false,
		"registry.internal:5000/my-app:v1.2.3": true,
		"ghcr.io/org/app@sha256:1234567890":    true,
	}
	for img, want := range cases {
		if got := hasPinnedImageVersion(img); got != want {
			t.Fatalf("hasPinnedImageVersion(%q) = %v, want %v", img, got, want)
		}
	}
}

func TestPolicyRequirePDBAndNormalizedRegistry(t *testing.T) {
	deployOnly := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: prod
spec:
  replicas: 2
  template:
    metadata:
      labels:
        app: api
    spec:
      securityContext:
        runAsNonRoot: true
      containers:
        - name: api
          image: nginx:1.27.3
          resources:
            requests: { cpu: 100m, memory: 64Mi }
            limits: { cpu: 200m, memory: 128Mi }
          readinessProbe: { tcpSocket: { port: 80 } }
          livenessProbe: { tcpSocket: { port: 80 } }
`
	rules := []*domain.PolicyRule{
		{Name: "ha-pdb", RuleType: "require_pdb", Severity: "ERROR", ConfigValue: "2", Enabled: true},
		{Name: "docker-lib", RuleType: "allowed_registry", Severity: "ERROR", ConfigValue: "docker.io/library/", Enabled: true},
	}

	repMissing := ValidateWithPolicies(deployOnly, rules)
	if repMissing.Valid {
		t.Fatalf("expected missing PDB to fail require_pdb policy")
	}

	withPDB := deployOnly + `
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: api-pdb
  namespace: prod
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app: api
`
	repOK := ValidateWithPolicies(withPDB, rules)
	if !repOK.Valid {
		t.Fatalf("expected Deployment + matching PDB + normalized docker.io/library/ image to pass, got: %+v", repOK.Findings)
	}
}
