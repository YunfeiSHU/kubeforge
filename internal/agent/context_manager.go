package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/cloudwego/eino/schema"

	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
)

const (
	defaultMaxToolOutputBytes   = 4 * 1024
	defaultLogHeadLines         = 30
	defaultLogTailLines         = 60
	defaultToolClearThreshold   = 600
	defaultKeepRecentRounds     = 2
	defaultMaxContextTokens     = 32000
	defaultCompactTriggerRatio  = 0.60
	compactedSummaryMarker      = "[Compacted Evidence Summary]"
	clearedToolOutputPrefix     = "[Cleared tool output:"
	offloadedBlobIDPrefix       = "blob_"
	tier1TrimHeader             = "[TIER1_TRIMMED"
)

var criticalLogLinePattern = regexp.MustCompile(`(?i)ERROR|FATAL|panic|Exception|OOM|BackOff|Forbidden|refused|Unhealthy`)

// ContextBudgetConfig configures the three-tier context compaction ladder and KV-cache prefix guard.
type ContextBudgetConfig struct {
	// MaxToolOutputBytes is the Tier 1 threshold (default 4KB) above which logs/tool text are smart-trimmed.
	MaxToolOutputBytes int `json:"max_tool_output_bytes"`
	// HeadLines / TailLines control Tier 1 retention of log head and tail.
	HeadLines int `json:"head_lines"`
	TailLines int `json:"tail_lines"`
	// ClearThresholdChars is the Tier 2 minimum tool message length that gets replaced by a placeholder.
	ClearThresholdChars int `json:"clear_threshold_chars"`
	// KeepRecentRounds is the number of most recent inference rounds kept verbatim by Tier 2/3.
	KeepRecentRounds int `json:"keep_recent_rounds"`
	// MaxContextTokens is the default token budget (default 32000).
	MaxContextTokens int `json:"max_context_tokens"`
	// CompactTriggerRatio triggers Tier 3 when estimated tokens exceed budget * ratio (default 0.60).
	CompactTriggerRatio float64 `json:"compact_trigger_ratio"`
	// CompactTokenThreshold optionally overrides the absolute trigger threshold (default 19200).
	CompactTokenThreshold int `json:"compact_token_threshold,omitempty"`
}

// DefaultContextBudgetConfig returns the V2 design defaults.
func DefaultContextBudgetConfig() ContextBudgetConfig {
	return ContextBudgetConfig{
		MaxToolOutputBytes:    defaultMaxToolOutputBytes,
		HeadLines:             defaultLogHeadLines,
		TailLines:             defaultLogTailLines,
		ClearThresholdChars:   defaultToolClearThreshold,
		KeepRecentRounds:      defaultKeepRecentRounds,
		MaxContextTokens:      defaultMaxContextTokens,
		CompactTriggerRatio:   defaultCompactTriggerRatio,
		CompactTokenThreshold: int(float64(defaultMaxContextTokens) * defaultCompactTriggerRatio),
	}
}

func (c ContextBudgetConfig) withDefaults() ContextBudgetConfig {
	d := DefaultContextBudgetConfig()
	if c.MaxToolOutputBytes <= 0 {
		c.MaxToolOutputBytes = d.MaxToolOutputBytes
	}
	if c.HeadLines <= 0 {
		c.HeadLines = d.HeadLines
	}
	if c.TailLines <= 0 {
		c.TailLines = d.TailLines
	}
	if c.ClearThresholdChars <= 0 {
		c.ClearThresholdChars = d.ClearThresholdChars
	}
	if c.KeepRecentRounds <= 0 {
		c.KeepRecentRounds = d.KeepRecentRounds
	}
	if c.MaxContextTokens <= 0 {
		c.MaxContextTokens = d.MaxContextTokens
	}
	if c.CompactTriggerRatio <= 0 || c.CompactTriggerRatio > 1 {
		c.CompactTriggerRatio = d.CompactTriggerRatio
	}
	if c.CompactTokenThreshold <= 0 {
		c.CompactTokenThreshold = int(float64(c.MaxContextTokens) * c.CompactTriggerRatio)
		if c.CompactTokenThreshold <= 0 {
			c.CompactTokenThreshold = 1
		}
	}
	return c
}

// OffloadedBlobMeta is the compact index stored in IncidentState.OffloadedBlobs[blobID].
type OffloadedBlobMeta struct {
	BlobID        string `json:"blob_id"`
	ToolName      string `json:"tool_name,omitempty"`
	OriginalBytes int    `json:"original_bytes"`
	OriginalLines int    `json:"original_lines,omitempty"`
	SHA256        string `json:"sha256"`
	KeyFinding    string `json:"key_finding,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	Cleared       bool   `json:"cleared,omitempty"`
}

// ComputeStaticPrefixHash hashes the frozen KV-cache prefix: sorted Tool Schema JSON + System Prompt.
// Tools are sorted lexicographically by name so callers can pass tools in any order.
func ComputeStaticPrefixHash(systemPrompt string, tools []*schema.ToolInfo) string {
	sorted := make([]*schema.ToolInfo, len(tools))
	copy(sorted, tools)
	sort.SliceStable(sorted, func(i, j int) bool {
		ni, nj := "", ""
		if sorted[i] != nil {
			ni = sorted[i].Name
		}
		if sorted[j] != nil {
			nj = sorted[j].Name
		}
		return ni < nj
	})
	rawTools, err := json.Marshal(sorted)
	if err != nil {
		rawTools = []byte(fmt.Sprintf("%v", sorted))
	}
	h := sha256.New()
	h.Write([]byte(systemPrompt))
	h.Write([]byte("\x00"))
	h.Write(rawTools)
	return hex.EncodeToString(h.Sum(nil))
}

// ContextAssembler records the frozen static prefix hash and verifies it stays byte-identical
// across all inference rounds. The only permitted mutation is removing all tools when the
// L1 step circuit breaker forces a graceful wrap-up.
type ContextAssembler struct {
	systemPrompt     string
	toolInfos        []*schema.ToolInfo
	expectedHash     string
	allowToolRemoval bool
}

// NewContextAssembler creates an assembler and records the initial static prefix hash.
func NewContextAssembler(systemPrompt string, tools []*schema.ToolInfo) *ContextAssembler {
	sorted := sortToolInfos(tools)
	a := &ContextAssembler{
		systemPrompt: systemPrompt,
		toolInfos:    sorted,
	}
	a.expectedHash = ComputeStaticPrefixHash(systemPrompt, sorted)
	return a
}

// ExpectedHash returns the recorded static prefix SHA-256 digest.
func (a *ContextAssembler) ExpectedHash() string {
	if a == nil {
		return ""
	}
	return a.expectedHash
}

// AllowToolRemoval permits the next verification to observe an empty tool binding (L1 wrap-up only).
func (a *ContextAssembler) AllowToolRemoval(allow bool) {
	if a == nil {
		return
	}
	a.allowToolRemoval = allow
}

// VerifyPrefix recomputes the prefix hash and fails if it drifted from the frozen prefix.
// An empty tool list is accepted only after AllowToolRemoval(true) (L1 graceful wrap-up).
func (a *ContextAssembler) VerifyPrefix(systemPrompt string, tools []*schema.ToolInfo) (string, error) {
	if a == nil {
		return ComputeStaticPrefixHash(systemPrompt, tools), nil
	}
	if len(tools) == 0 && a.allowToolRemoval {
		return ComputeStaticPrefixHash(systemPrompt, tools), nil
	}
	current := ComputeStaticPrefixHash(systemPrompt, tools)
	if a.expectedHash == "" {
		a.systemPrompt = systemPrompt
		a.toolInfos = sortToolInfos(tools)
		a.expectedHash = current
		return current, nil
	}
	if current != a.expectedHash {
		return current, fmt.Errorf("KV_CACHE_PREFIX_DRIFT: static prefix hash changed from %s to %s (system prompt or sorted tool schema mutated mid-run)", a.expectedHash, current)
	}
	return current, nil
}

func sortToolInfos(tools []*schema.ToolInfo) []*schema.ToolInfo {
	sorted := make([]*schema.ToolInfo, len(tools))
	copy(sorted, tools)
	sort.SliceStable(sorted, func(i, j int) bool {
		ni, nj := "", ""
		if sorted[i] != nil {
			ni = sorted[i].Name
		}
		if sorted[j] != nil {
			nj = sorted[j].Name
		}
		return ni < nj
	})
	return sorted
}

// ContextManager implements Tier 1 (pre-window slimming), Tier 2 (tool result clearing) and
// Tier 3 (epoch fallback summary) context compaction with zero LLM cost.
type ContextManager struct {
	cfg          ContextBudgetConfig
	assembler    *ContextAssembler
	systemPrompt string
}

// NewContextManager creates a ContextManager with normalized budget defaults.
func NewContextManager(cfg ContextBudgetConfig) *ContextManager {
	return NewContextManagerWithPrompt(cfg, "")
}

// NewContextManagerWithPrompt creates a ContextManager that includes systemPrompt in token estimation
// and prefix verification.
func NewContextManagerWithPrompt(cfg ContextBudgetConfig, systemPrompt string) *ContextManager {
	normalized := cfg.withDefaults()
	return &ContextManager{
		cfg:          normalized,
		systemPrompt: systemPrompt,
	}
}

// Config returns the normalized context budget config.
func (m *ContextManager) Config() ContextBudgetConfig {
	if m == nil {
		return DefaultContextBudgetConfig()
	}
	return m.cfg
}

// Assembler returns the KV-cache prefix assembler, lazily creating one if needed.
func (m *ContextManager) Assembler() *ContextAssembler {
	if m.assembler == nil {
		m.assembler = NewContextAssembler(m.systemPrompt, nil)
	}
	return m.assembler
}

// SetStaticPrefix records the frozen system prompt and tool schema for later verification.
func (m *ContextManager) SetStaticPrefix(systemPrompt string, tools []*schema.ToolInfo) string {
	m.systemPrompt = systemPrompt
	m.assembler = NewContextAssembler(systemPrompt, tools)
	return m.assembler.ExpectedHash()
}

// VerifyStaticPrefix validates that the current system prompt + tool schema still match the frozen prefix.
func (m *ContextManager) VerifyStaticPrefix(systemPrompt string, tools []*schema.ToolInfo, allowToolRemoval bool) (string, error) {
	if m.assembler == nil {
		m.systemPrompt = systemPrompt
		m.assembler = NewContextAssembler(systemPrompt, tools)
		return m.assembler.ExpectedHash(), nil
	}
	if allowToolRemoval {
		m.assembler.AllowToolRemoval(true)
		defer m.assembler.AllowToolRemoval(false)
	}
	return m.assembler.VerifyPrefix(systemPrompt, tools)
}

// SanitizeToolResult executes Tier 1 slimming before a tool result enters the LLM context:
//  1. K8s YAML tool results are stripped of managedFields / last-applied-configuration noise.
//  2. Outputs larger than MaxToolOutputBytes keep the first 30 lines, critical error lines and
//     the last 60 lines, while full truncation metadata is indexed in state.OffloadedBlobs.
func (m *ContextManager) SanitizeToolResult(state *IncidentState, toolName, raw string) (string, string) {
	if m == nil {
		m = NewContextManager(ContextBudgetConfig{})
	}
	if state == nil {
		return raw, ""
	}
	original := raw
	content := raw
	if shouldStripManifestNoise(toolName, content) {
		content = k8sclient.StripNoisyManifestFields(content)
	}
	if len(content) <= m.cfg.MaxToolOutputBytes {
		return content, ""
	}

	trimmed, matchedCritical, retainedLines, totalLines := smartTrimLog(content, m.cfg.HeadLines, m.cfg.TailLines)
	keyFinding := extractKeyFinding(original)
	blobID := m.indexBlob(state, toolName, original, OffloadedBlobMeta{
		ToolName:      toolName,
		OriginalBytes: len(original),
		OriginalLines: totalLines,
		KeyFinding:    keyFinding,
		Reason:        "tier1_trim",
		Truncated:     true,
	})
	header := fmt.Sprintf("%s tool=%q original_bytes=%d original_lines=%d retained_lines=%d critical_matches=%d blob_id=%s]",
		tier1TrimHeader, toolName, len(original), totalLines, retainedLines, matchedCritical, blobID)
	footer := fmt.Sprintf("[END_TIER1_TRIMMED blob_id=%s]", blobID)
	return header + "\n" + trimmed + "\n" + footer, blobID
}

// ClearOldToolResults executes Tier 2: keeps the latest KeepRecentRounds inference rounds intact
// and replaces tool messages older than that with lightweight placeholders when length exceeds
// ClearThresholdChars. Assistant reasoning skeletons are always preserved.
func (m *ContextManager) ClearOldToolResults(state *IncidentState) int {
	if m == nil || state == nil || len(state.Messages) == 0 {
		return 0
	}
	cfg := m.cfg
	if m == nil {
		cfg = DefaultContextBudgetConfig()
	}
	starts := assistantRoundStarts(state.Messages)
	if len(starts) <= cfg.KeepRecentRounds {
		return 0
	}
	cutoff := starts[len(starts)-cfg.KeepRecentRounds]
	cleared := 0
	for i := 0; i < cutoff; i++ {
		msg := state.Messages[i]
		if msg == nil || msg.Role != schema.Tool {
			continue
		}
		if strings.HasPrefix(msg.Content, clearedToolOutputPrefix) {
			continue
		}
		if len([]rune(msg.Content)) <= cfg.ClearThresholdChars {
			continue
		}
		original := msg.Content
		keyFinding := extractKeyFinding(original)
		blobID := m.indexBlob(state, msg.ToolName, original, OffloadedBlobMeta{
			ToolName:      msg.ToolName,
			OriginalBytes: len(original),
			OriginalLines: countLines(original),
			KeyFinding:    keyFinding,
			Reason:        "tier2_clear",
			Cleared:       true,
		})
		msg.Content = fmt.Sprintf(`[Cleared tool output: %s, %dB, key_finding="%s", blob_id=%s]`,
			msg.ToolName, len(original), sanitizeKeyFinding(keyFinding), blobID)
		cleared++
	}
	return cleared
}

// PrepareContext runs Tier 2 clearing followed by Tier 3 epoch compaction when the token budget
// exceeds the configured 60% trigger threshold.
func (m *ContextManager) PrepareContext(state *IncidentState) {
	if m == nil || state == nil {
		return
	}
	m.ClearOldToolResults(state)
	m.CompactIfNeeded(state)
}

// CompactIfNeeded executes Tier 3: when estimated tokens exceed the trigger threshold, older
// inference rounds are folded into a structured evidence summary in state.CompactedSummary and
// replaced in Messages, while the most recent KeepRecentRounds full rounds are kept verbatim.
func (m *ContextManager) CompactIfNeeded(state *IncidentState) bool {
	if m == nil || state == nil {
		return false
	}
	cfg := m.cfg
	if m.EstimatedTokens(state) <= cfg.CompactTokenThreshold {
		return false
	}
	starts := assistantRoundStarts(state.Messages)
	if len(starts) <= cfg.KeepRecentRounds {
		return false
	}
	cutoff := starts[len(starts)-cfg.KeepRecentRounds]

	// Preamble is everything before the first assistant round (typically the initial user turn),
	// excluding any previously injected compacted summary message which will be regenerated.
	preamble := make([]*schema.Message, 0, starts[0])
	var priorSummaryParts []string
	for i := 0; i < starts[0]; i++ {
		msg := state.Messages[i]
		if msg == nil {
			continue
		}
		if msg.Role == schema.User && strings.HasPrefix(msg.Content, compactedSummaryMarker) {
			priorSummaryParts = append(priorSummaryParts, msg.Content)
			continue
		}
		preamble = append(preamble, msg)
	}
	if strings.TrimSpace(state.CompactedSummary) != "" {
		priorSummaryParts = append(priorSummaryParts, state.CompactedSummary)
	}

	oldRounds := state.Messages[starts[0]:cutoff]
	recent := state.Messages[cutoff:]
	if len(oldRounds) == 0 {
		return false
	}

	summary := buildEpochSummary(oldRounds, len(recentRounds(oldRounds)), cfg.KeepRecentRounds, priorSummaryParts, state.OffloadedBlobs)
	state.CompactedSummary = summary

	newMessages := make([]*schema.Message, 0, len(preamble)+1+len(recent))
	newMessages = append(newMessages, preamble...)
	newMessages = append(newMessages, &schema.Message{
		Role:    schema.User,
		Content: summary,
	})
	newMessages = append(newMessages, recent...)
	state.Messages = newMessages
	return true
}

// EstimatedTokens estimates the assembled LLM prompt token count (system prompt + messages).
func (m *ContextManager) EstimatedTokens(state *IncidentState) int {
	if state == nil {
		return 0
	}
	total := 0
	if m != nil && strings.TrimSpace(m.systemPrompt) != "" {
		total += EstimateTokens(m.systemPrompt)
	}
	total += EstimateMessageTokens(state.Messages)
	return total
}

// EstimateTokens approximates tokens: CJK runes count ~1 token, ASCII ~4 chars per token.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	tokens := 0.0
	for _, r := range text {
		if r <= unicode.MaxASCII {
			tokens += 0.25
		} else {
			tokens += 1.0
		}
	}
	return int(math.Ceil(tokens))
}

// EstimateMessageTokens estimates tokens across message content, reasoning and tool call arguments.
func EstimateMessageTokens(msgs []*schema.Message) int {
	total := 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		total += EstimateTokens(m.Content)
		total += EstimateTokens(m.ReasoningContent)
		for _, tc := range m.ToolCalls {
			total += EstimateTokens(tc.Function.Name)
			total += EstimateTokens(tc.Function.Arguments)
		}
		total += 4 // per-message framing overhead
	}
	return total
}

func shouldStripManifestNoise(toolName, content string) bool {
	switch strings.TrimSpace(toolName) {
	case "k8s_get_resource", "k8s_rollout_history", "manifest_dry_run_diff":
		return true
	}
	return strings.Contains(content, "managedFields") || strings.Contains(content, "last-applied-configuration")
}

func smartTrimLog(content string, headLines, tailLines int) (trimmed string, criticalMatches int, retained int, totalLines int) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.TrimRight(normalized, "\n")
	if normalized == "" {
		return "", 0, 0, 0
	}
	lines := strings.Split(normalized, "\n")
	totalLines = len(lines)
	headEnd := headLines
	if headEnd > totalLines {
		headEnd = totalLines
	}
	tailStart := totalLines - tailLines
	if tailStart < headEnd {
		tailStart = headEnd
	}
	var out []string
	lastEmitted := -1
	for i, line := range lines {
		critical := criticalLogLinePattern.MatchString(line)
		if critical {
			criticalMatches++
		}
		selected := i < headEnd || i >= tailStart || critical
		if !selected {
			continue
		}
		if lastEmitted >= 0 && i > lastEmitted+1 {
			out = append(out, fmt.Sprintf("... [%d lines omitted] ...", i-lastEmitted-1))
		}
		out = append(out, line)
		lastEmitted = i
	}
	if lastEmitted >= 0 && lastEmitted < totalLines-1 {
		out = append(out, fmt.Sprintf("... [%d lines omitted] ...", totalLines-1-lastEmitted))
	}
	retained = len(out)
	return strings.Join(out, "\n"), criticalMatches, retained, totalLines
}

func (m *ContextManager) indexBlob(state *IncidentState, toolName, original string, meta OffloadedBlobMeta) string {
	blobID := computeBlobID(toolName, original)
	meta.BlobID = blobID
	sum := sha256.Sum256([]byte(original))
	meta.SHA256 = hex.EncodeToString(sum[:])
	if meta.OriginalBytes == 0 {
		meta.OriginalBytes = len(original)
	}
	if meta.OriginalLines == 0 {
		meta.OriginalLines = countLines(original)
	}
	if meta.KeyFinding == "" {
		meta.KeyFinding = extractKeyFinding(original)
	}
	if state.OffloadedBlobs == nil {
		state.OffloadedBlobs = map[string]string{}
	}
	if _, exists := state.OffloadedBlobs[blobID]; !exists {
		if raw, err := json.Marshal(meta); err == nil {
			state.OffloadedBlobs[blobID] = string(raw)
		} else {
			state.OffloadedBlobs[blobID] = fmt.Sprintf("tool=%s bytes=%d key_finding=%q", toolName, len(original), meta.KeyFinding)
		}
	}
	return blobID
}

func computeBlobID(toolName, content string) string {
	h := sha256.New()
	h.Write([]byte(toolName))
	h.Write([]byte("\x00"))
	h.Write([]byte(content))
	return offloadedBlobIDPrefix + hex.EncodeToString(h.Sum(nil))[:12]
}

func assistantRoundStarts(msgs []*schema.Message) []int {
	var starts []int
	for i, msg := range msgs {
		if msg != nil && msg.Role == schema.Assistant {
			starts = append(starts, i)
		}
	}
	return starts
}

func recentRounds(msgs []*schema.Message) [][]*schema.Message {
	starts := assistantRoundStarts(msgs)
	if len(starts) == 0 {
		return nil
	}
	rounds := make([][]*schema.Message, 0, len(starts))
	for i, start := range starts {
		end := len(msgs)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		rounds = append(rounds, msgs[start:end])
	}
	return rounds
}

func buildEpochSummary(oldRounds []*schema.Message, oldRoundCount int, keepRecent int, prior []string, blobs map[string]string) string {
	var b strings.Builder
	b.WriteString(compactedSummaryMarker + "\n")
	b.WriteString("## Epoch Evidence Summary\n")
	fmt.Fprintf(&b, "- Epoch: compacted %d earlier inference round(s) to stay within the context budget; the latest %d round(s) are kept verbatim.\n", oldRoundCount, keepRecent)

	var findings []string
	seen := map[string]struct{}{}
	addFinding := func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		if _, dup := seen[line]; dup {
			return
		}
		seen[line] = struct{}{}
		findings = append(findings, line)
	}
	for _, msg := range oldRounds {
		if msg == nil {
			continue
		}
		switch msg.Role {
		case schema.Tool:
			body := msg.Content
			if strings.HasPrefix(body, clearedToolOutputPrefix) {
				addFinding(fmt.Sprintf("- [tool:%s] %s", msg.ToolName, body))
			} else {
				addFinding(fmt.Sprintf("- [tool:%s] key_finding=%q", msg.ToolName, extractKeyFinding(body)))
			}
		case schema.Assistant:
			if strings.TrimSpace(msg.Content) != "" {
				addFinding(fmt.Sprintf("- [assistant] %s", truncateRunes(collapseWhitespace(msg.Content), 240)))
			}
			for _, tc := range msg.ToolCalls {
				addFinding(fmt.Sprintf("- [tool_call] %s", tc.Function.Name))
			}
		}
	}
	b.WriteString("- Confirmed evidence & key findings:\n")
	if len(findings) == 0 {
		b.WriteString("  - (no concrete tool findings recorded in compacted rounds)\n")
	} else {
		limit := len(findings)
		if limit > 40 {
			limit = 40
		}
		for _, f := range findings[:limit] {
			b.WriteString("  " + f + "\n")
		}
		if len(findings) > limit {
			fmt.Fprintf(&b, "  - ... and %d more compacted findings\n", len(findings)-limit)
		}
	}
	b.WriteString("- Excluded/cleared hypotheses: rely on the remaining recent rounds and the confirmed evidence above; older verbose tool payloads were cleared.\n")
	if len(blobs) > 0 {
		fmt.Fprintf(&b, "- Offloaded blobs indexed: %d (see state.OffloadedBlobs for original size/sha256 metadata).\n", len(blobs))
	}
	if len(prior) > 0 {
		b.WriteString("- Previously compacted summary:\n")
		for _, p := range prior {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			for _, line := range strings.Split(p, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, compactedSummaryMarker) {
					continue
				}
				b.WriteString("  " + truncateRunes(line, 240) + "\n")
			}
		}
	}
	return b.String()
}

func extractKeyFinding(text string) string {
	if strings.TrimSpace(text) == "" {
		return "(empty)"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || isLogWrapperLine(t) {
			continue
		}
		if criticalLogLinePattern.MatchString(t) {
			return truncateRunes(t, 140)
		}
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || isLogWrapperLine(t) {
			continue
		}
		return truncateRunes(t, 140)
	}
	return "(empty)"
}

func isLogWrapperLine(line string) bool {
	return strings.HasPrefix(line, "<UNTRUSTED_POD_LOGS") || strings.HasPrefix(line, "</UNTRUSTED_POD_LOGS>")
}

func sanitizeKeyFinding(s string) string {
	s = strings.ReplaceAll(s, `"`, `'`)
	s = strings.ReplaceAll(s, "\n", " ")
	return truncateRunes(strings.TrimSpace(s), 140)
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-3]) + "..."
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func countLines(text string) int {
	if text == "" {
		return 0
	}
	normalized := strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if normalized == "" {
		return 0
	}
	return strings.Count(normalized, "\n") + 1
}

// ensure schema import remains used if future edits remove direct message helpers
var _ = schema.System
