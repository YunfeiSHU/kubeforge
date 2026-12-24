package gitops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

type PRResult struct {
	Branch   string `json:"branch"`
	FilePath string `json:"file_path"`
	PRNumber int    `json:"pr_number"`
	PRURL    string `json:"pr_url"`
}

var errMissingFile = errors.New("repository file not found")

// Deliverer turns an approved L2 Kubernetes manifest into a GitOps Pull Request (GitHub REST API).
type Deliverer struct {
	cipher     *crypto.Cipher
	httpClient *http.Client
}

// PullState reads only the configured repository, never an arbitrary PR URL.
func (d *Deliverer) PullState(ctx context.Context, c *domain.Cluster, a *domain.ApprovalRequest) (string, error) {
	number, err := strconv.Atoi(path.Base(a.PRURL))
	if err != nil || number < 1 {
		return "", domain.ErrInvalidInput
	}
	token, err := d.cipher.Decrypt(c.GitTokenEnc)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(c.GitAPIBaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	var p struct {
		Merged     bool
		State      string
		Head, Base struct{ Ref string }
	}
	if err = d.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/pulls/%d", base, strings.Trim(c.GitRepo, "/"), number), token, nil, &p); err != nil {
		return "", err
	}
	branch := c.GitBranch
	if branch == "" {
		branch = "main"
	}
	if p.Head.Ref != "kubeforge/approval-"+a.ID[:min(8, len(a.ID))] || p.Base.Ref != branch {
		return "", domain.ErrConflict
	}
	if p.Merged {
		return "merged", nil
	}
	if p.State == "closed" {
		return "closed", nil
	}
	return "open", nil
}

func NewDeliverer(cipher *crypto.Cipher) *Deliverer {
	return &Deliverer{
		cipher:     cipher,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (d *Deliverer) CreateManifestPR(ctx context.Context, cluster *domain.Cluster, req *domain.ApprovalRequest) (*PRResult, error) {
	if cluster == nil {
		return nil, fmt.Errorf("%w: target cluster is required", domain.ErrInvalidInput)
	}
	repo := strings.Trim(strings.TrimSpace(cluster.GitRepo), "/")
	if !strings.Contains(repo, "/") {
		return nil, fmt.Errorf("%w: cluster git_repo must be in 'owner/repo' format", domain.ErrInvalidInput)
	}
	token, err := d.cipher.Decrypt(cluster.GitTokenEnc)
	if err != nil || strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%w: cluster git_token is required for gitops_pr delivery", domain.ErrInvalidInput)
	}

	apiBase := strings.TrimRight(strings.TrimSpace(cluster.GitAPIBaseURL), "/")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	baseBranch := strings.TrimSpace(cluster.GitBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}

	shortID := req.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	newBranch := "kubeforge/approval-" + shortID

	// 1. Fetch base branch HEAD SHA
	var refResp struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := d.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/git/ref/heads/%s", apiBase, repo, baseBranch), token, nil, &refResp); err != nil {
		return nil, fmt.Errorf("fetch base branch %q ref: %w", baseBranch, err)
	}
	if refResp.Object.SHA == "" {
		return nil, fmt.Errorf("empty HEAD sha for branch %q", baseBranch)
	}

	// 2. Create feature branch from base SHA
	if err := d.doJSON(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/git/refs", apiBase, repo), token, map[string]any{
		"ref": "refs/heads/" + newBranch,
		"sha": refResp.Object.SHA,
	}, nil); err != nil {
		return nil, fmt.Errorf("create branch %q: %w", newBranch, err)
	}

	// 3. Commit manifest file on new branch
	ns := req.Namespace
	if ns == "" {
		ns = "default"
	}
	prefix := strings.Trim(strings.TrimSpace(cluster.GitPathPrefix), "/")
	filePath := path.Join(prefix, ns, fmt.Sprintf("approval-%s.yaml", shortID))
	commitMsg := fmt.Sprintf("chore(k8s): %s [kubeforge:%s]", req.Summary, shortID)
	payload := map[string]any{
		"message": commitMsg,
		"content": base64.StdEncoding.EncodeToString([]byte(req.ManifestYAML)),
		"branch":  newBranch,
	}
	// Incident changes, including undo, must replace a single desired object.
	// Read the exact base commit used for this branch and use the blob SHA as CAS.
	if req.TargetName != "" || req.TargetKind != "" {
		if err := manifest.CheckTarget(req.ManifestYAML, ns, req.TargetKind, req.TargetName); err != nil {
			return nil, err
		}
		filePath = path.Join(prefix, ns, strings.ToLower(req.TargetKind)+"-"+req.TargetName+".yaml")
		var file struct {
			SHA     string
			Content []byte
		}
		endpoint := fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s", apiBase, repo, filePath, url.QueryEscape(refResp.Object.SHA))
		err := d.doJSON(ctx, http.MethodGet, endpoint, token, nil, &file)
		if err == nil {
			if file.SHA == "" || manifest.CheckTarget(string(file.Content), ns, req.TargetKind, req.TargetName) != nil {
				return nil, domain.ErrConflict
			}
			payload["sha"] = file.SHA
		} else if !errors.Is(err, errMissingFile) {
			return nil, err
		}
	}
	if err := d.doJSON(ctx, http.MethodPut, fmt.Sprintf("%s/repos/%s/contents/%s", apiBase, repo, filePath), token, payload, nil); err != nil {
		return nil, fmt.Errorf("commit manifest %q: %w", filePath, err)
	}

	// 4. Open Pull Request
	prBody := fmt.Sprintf("## KubeForge L2 Approved GitOps Change\n\n- **Approval ID**: `%s`\n- **Cluster**: `%s` (`%s`)\n- **Namespace**: `%s`\n- **Reviewer Comment**: %s\n\n### Validation Summary\n```\n%s\n```",
		req.ID, cluster.Name, cluster.Environment, ns, req.ReviewerComment, req.ValidationNotes,
	)
	var prResp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := d.doJSON(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/pulls", apiBase, repo), token, map[string]any{
		"title": fmt.Sprintf("[KubeForge] %s", req.Summary),
		"head":  newBranch,
		"base":  baseBranch,
		"body":  prBody,
	}, &prResp); err != nil {
		return nil, fmt.Errorf("create pull request: %w", err)
	}

	if prResp.Number < 1 || path.Base(prResp.HTMLURL) != strconv.Itoa(prResp.Number) {
		return nil, fmt.Errorf("invalid pull request response")
	}
	return &PRResult{
		Branch:   newBranch,
		FilePath: filePath,
		PRNumber: prResp.Number,
		PRURL:    prResp.HTMLURL,
	}, nil
}

func (d *Deliverer) doJSON(ctx context.Context, method, url, token string, payload any, out any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kubeforge-agent")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound && method == http.MethodGet && strings.Contains(req.URL.Path, "/contents/") {
		return errMissingFile
	}
	if resp.StatusCode >= 400 {
		errText, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("git api %s %s failed (%d): %s", method, url, resp.StatusCode, strings.TrimSpace(string(errText)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
