// Package mitm defines pure business domain types and rules for MITM
// interception of IDE/CLI tools (Antigravity, GitHub Copilot, Kiro).
package mitm

import (
	"encoding/json"
	"net"
	"regexp"
	"sort"
	"strings"
)

// Tool identifies an IDE or CLI tool whose HTTPS traffic can be intercepted.
type Tool string

const (
	ToolAntigravity Tool = "antigravity"
	ToolCopilot     Tool = "copilot"
	ToolKiro        Tool = "kiro"
)

// AntigravityIDEVersion is the client fingerprint version used when overriding
// Antigravity generation requests on passthrough.
const AntigravityIDEVersion = "2.33.0"

// ToolInfo describes a supported MITM tool for UI/CLI presentation.
type ToolInfo struct {
	ID            Tool
	Name          string
	Description   string
	Hosts         []string
	DefaultModels []string
}

// Status captures the live state of the MITM subsystem.
type Status struct {
	Enabled     bool
	Running     bool
	ListenAddr  string
	PID         int
	CertExists  bool
	CertTrusted bool
	CertPath    string
	DNSStatus   map[Tool]bool
	IsAdmin     bool
	Error       string
}

var allTools = []ToolInfo{
	{
		ID:          ToolAntigravity,
		Name:        "Antigravity",
		Description: "Google Antigravity IDE via CloudCode interception",
		Hosts:       []string{"daily-cloudcode-pa.googleapis.com", "cloudcode-pa.googleapis.com"},
		DefaultModels: []string{
			"gemini-4-hydrogen-high",
			"gemini-4-hydrogen-medium",
			"gemini-4-hydrogen-low",
			"gemini-3.8-flash-high",
			"gemini-3.8-flash-medium",
			"gemini-3.8-flash-low",
			"gemini-3.1-pro-low",
			"gemini-pro-agent",
			"claude-sonnet-4-6",
			"claude-opus-4-6-thinking",
			"gpt-oss-120b-medium",
		},
	},
	{
		ID:          ToolCopilot,
		Name:        "GitHub Copilot",
		Description: "GitHub Copilot Chat/Completions/Responses interception",
		Hosts:       []string{"api.individual.githubcopilot.com"},
		DefaultModels: []string{
			"gpt-4o",
			"gpt-4.1",
			"claude-sonnet-4",
			"claude-3.5-sonnet",
			"o3-mini",
		},
	},
	{
		ID:          ToolKiro,
		Name:        "Kiro",
		Description: "AWS Kiro IDE CodeWhisperer EventStream interception",
		Hosts:       []string{"runtime.us-east-1.kiro.dev", "q.us-east-1.amazonaws.com", "codewhisperer.us-east-1.amazonaws.com"},
		DefaultModels: []string{
			"claude-sonnet-4",
			"claude-3.7-sonnet",
			"claude-3.5-sonnet",
		},
	},
}

// AllTools returns a copy of all supported MITM tool definitions.
func AllTools() []ToolInfo {
	out := make([]ToolInfo, len(allTools))
	for i, item := range allTools {
		out[i] = ToolInfo{
			ID:            item.ID,
			Name:          item.Name,
			Description:   item.Description,
			Hosts:         append([]string(nil), item.Hosts...),
			DefaultModels: append([]string(nil), item.DefaultModels...),
		}
	}
	return out
}

// Valid reports whether t is a supported MITM tool.
func (t Tool) Valid() bool {
	switch t {
	case ToolAntigravity, ToolCopilot, ToolKiro:
		return true
	default:
		return false
	}
}

// Hosts returns the target hostnames associated with tool.
func Hosts(tool Tool) []string {
	for _, info := range allTools {
		if info.ID == tool {
			return append([]string(nil), info.Hosts...)
		}
	}
	return nil
}

// AllTargetHosts returns the deduplicated list of all intercepted hostnames.
func AllTargetHosts() []string {
	seen := make(map[string]struct{})
	var out []string
	for _, info := range allTools {
		for _, host := range info.Hosts {
			if _, ok := seen[host]; ok {
				continue
			}
			seen[host] = struct{}{}
			out = append(out, host)
		}
	}
	return out
}

// ToolForHost resolves a Host header (with optional :port) to its owning Tool.
func ToolForHost(host string) (Tool, bool) {
	clean := strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(clean); err == nil {
		clean = h
	}
	clean = strings.ToLower(clean)
	for _, info := range allTools {
		for _, candidate := range info.Hosts {
			if clean == candidate {
				return info.ID, true
			}
		}
	}
	return "", false
}

var urlPatterns = map[Tool][]string{
	ToolAntigravity: {":generateContent", ":streamGenerateContent"},
	ToolCopilot:     {"/chat/completions", "/v1/messages", "/responses"},
	ToolKiro:        {"/generateAssistantResponse"},
}

// IsChatRequest reports whether the request targets a chat/generation endpoint
// that should be intercepted (as opposed to telemetry/auth passthrough).
func IsChatRequest(tool Tool, reqPath string, headers map[string][]string) bool {
	for _, pattern := range urlPatterns[tool] {
		if strings.Contains(reqPath, pattern) {
			return true
		}
	}
	if tool == ToolKiro {
		for k, vals := range headers {
			if strings.EqualFold(k, "x-amz-target") {
				for _, v := range vals {
					if strings.Contains(v, "GenerateAssistantResponse") {
						return true
					}
				}
			}
		}
	}
	return false
}

var noMapPatterns = map[Tool][]*regexp.Regexp{
	ToolAntigravity: {regexp.MustCompile(`(?i)^tab[_-]`)},
}

// ShouldSkipMapping reports whether rawModel must never be re-routed (e.g.
// Antigravity latency-critical tab-autocomplete).
func ShouldSkipMapping(tool Tool, rawModel string) bool {
	if rawModel == "" {
		return false
	}
	for _, re := range noMapPatterns[tool] {
		if re.MatchString(rawModel) {
			return true
		}
	}
	return false
}

var modelURLRegex = regexp.MustCompile(`/models/([^/:?]+)`)

// ExtractModel extracts the requested model identifier from the request URL
// path or JSON request body.
func ExtractModel(reqURL string, body []byte) string {
	var urlModel string
	if m := modelURLRegex.FindStringSubmatch(reqURL); len(m) == 2 {
		urlModel = m[1]
	}
	if isMostlyBinary(body) {
		return urlModel
	}
	var payload struct {
		Model   string `json:"model"`
		Request *struct {
			GenerationConfig *struct {
				ThinkingConfig *struct {
					ThinkingLevel string `json:"thinkingLevel"`
				} `json:"thinkingConfig"`
			} `json:"generationConfig"`
		} `json:"request"`
		GenerationConfig *struct {
			ThinkingConfig *struct {
				ThinkingLevel string `json:"thinkingLevel"`
			} `json:"thinkingConfig"`
		} `json:"generationConfig"`
		ConversationState *struct {
			CurrentMessage *struct {
				UserInputMessage *struct {
					ModelID string `json:"modelId"`
				} `json:"userInputMessage"`
			} `json:"currentMessage"`
		} `json:"conversationState"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return urlModel
	}
	if payload.ConversationState != nil &&
		payload.ConversationState.CurrentMessage != nil &&
		payload.ConversationState.CurrentMessage.UserInputMessage != nil {
		if id := strings.TrimSpace(payload.ConversationState.CurrentMessage.UserInputMessage.ModelID); id != "" {
			return id
		}
	}
	model := urlModel
	if model == "" {
		model = strings.TrimSpace(payload.Model)
	}
	clean := strings.TrimPrefix(model, "models/")
	if clean == "gemini-3.6-flash-tiered" || clean == "gemini-3.7-flash-tiered" || clean == "gemini-3.8-flash-tiered" {
		ver := "3.6"
		if strings.Contains(clean, "3.8") {
			ver = "3.8"
		} else if strings.Contains(clean, "3.7") {
			ver = "3.7"
		}
		var rawLevel string
		if payload.Request != nil && payload.Request.GenerationConfig != nil && payload.Request.GenerationConfig.ThinkingConfig != nil {
			rawLevel = payload.Request.GenerationConfig.ThinkingConfig.ThinkingLevel
		} else if payload.GenerationConfig != nil && payload.GenerationConfig.ThinkingConfig != nil {
			rawLevel = payload.GenerationConfig.ThinkingConfig.ThinkingLevel
		}
		level := strings.ToLower(strings.TrimSpace(rawLevel))
		switch level {
		case "high", "medium", "low":
		default:
			level = "medium"
		}
		return "gemini-" + ver + "-flash-" + level
	}
	return model
}

func isMostlyBinary(buf []byte) bool {
	if len(buf) == 0 {
		return false
	}
	sample := buf
	if len(sample) > 100 {
		sample = sample[:100]
	}
	nonPrintable := 0
	for _, b := range sample {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b > 0x7e {
			nonPrintable++
		}
	}
	return float64(nonPrintable)/float64(len(sample)) > 0.3
}

var modelSynonyms = map[Tool]map[string]string{
	ToolAntigravity: {
		"gemini-default":             "gemini-3.8-flash-medium",
		"gemini-4-hydrogen":          "gemini-4-hydrogen-high",
		"gemini-3.5-flash-high":      "gemini-3.8-flash-high",
		"gemini-3.5-flash-medium":    "gemini-3.8-flash-medium",
		"gemini-3.5-flash-low":       "gemini-3.8-flash-low",
		"gemini-3.5-flash-extra-low": "gemini-3.8-flash-low",
		"gemini-3.8-flash":           "gemini-3.8-flash-medium",
		"gemini-3.1-pro-high":        "gemini-pro-agent",
		"gemini-3-pro-high":          "gemini-pro-agent",
		"gemini-3-pro-low":           "gemini-3.1-pro-low",
		"claude-sonnet-5.5":          "claude-sonnet-5-5",
		"claude-sonnet-5.5-max":      "claude-sonnet-5-5-max",
		"claude-sonnet-5.5-high":     "claude-sonnet-5-5-high",
		"claude-sonnet-5.5-medium":   "claude-sonnet-5-5-medium",
		"claude-sonnet-5.5-low":      "claude-sonnet-5-5-low",
		"claude-sonnet-5-5-thinking": "claude-sonnet-5-5",
		"claude-sonnet-5.5-thinking": "claude-sonnet-5-5",
		"claude-opus-5.5":            "claude-opus-5-5",
		"claude-opus-5.5-max":        "claude-opus-5-5-max",
		"claude-opus-5.5-high":       "claude-opus-5-5-high",
		"claude-opus-5.5-medium":     "claude-opus-5-5-medium",
		"claude-opus-5.5-low":        "claude-opus-5-5-low",
		"claude-opus-5-5-thinking":   "claude-opus-5-5",
		"claude-opus-5.5-thinking":   "claude-opus-5-5",
		"claude-sonnet-4.6":          "claude-sonnet-4-6",
		"claude-opus-4.6":            "claude-opus-4-6-thinking",
		"claude-opus-4.6-thinking":   "claude-opus-4-6-thinking",
	},
}

type patternRule struct {
	re    *regexp.Regexp
	alias string
}

var modelPatterns = map[Tool][]patternRule{
	ToolAntigravity: {
		{regexp.MustCompile(`(?i)flash.*extra.*low|extra.*low.*flash|flash.*low|low.*flash`), "gemini-3.8-flash-low"},
		{regexp.MustCompile(`(?i)flash.*medium|medium.*flash`), "gemini-3.8-flash-medium"},
		{regexp.MustCompile(`(?i)flash.*agent|agent.*flash|flash`), "gemini-3.8-flash-high"},
		{regexp.MustCompile(`(?i)pro.*low|low.*pro`), "gemini-3.1-pro-low"},
		{regexp.MustCompile(`(?i)gemini.*pro|pro.*gemini`), "gemini-pro-agent"},
		{regexp.MustCompile(`(?i)opus.*5[.-]5.*max|5[.-]5.*opus.*max`), "claude-opus-5-5-max"},
		{regexp.MustCompile(`(?i)opus.*5[.-]5.*high|5[.-]5.*opus.*high`), "claude-opus-5-5-high"},
		{regexp.MustCompile(`(?i)opus.*5[.-]5.*medium|5[.-]5.*opus.*medium`), "claude-opus-5-5-medium"},
		{regexp.MustCompile(`(?i)opus.*5[.-]5.*low|5[.-]5.*opus.*low`), "claude-opus-5-5-low"},
		{regexp.MustCompile(`(?i)sonnet.*5[.-]5.*max|5[.-]5.*sonnet.*max`), "claude-sonnet-5-5-max"},
		{regexp.MustCompile(`(?i)sonnet.*5[.-]5.*high|5[.-]5.*sonnet.*high`), "claude-sonnet-5-5-high"},
		{regexp.MustCompile(`(?i)sonnet.*5[.-]5.*medium|5[.-]5.*sonnet.*medium`), "claude-sonnet-5-5-medium"},
		{regexp.MustCompile(`(?i)sonnet.*5[.-]5.*low|5[.-]5.*sonnet.*low`), "claude-sonnet-5-5-low"},
		{regexp.MustCompile(`(?i)opus.*5[.-]5|5[.-]5.*opus`), "claude-opus-5-5"},
		{regexp.MustCompile(`(?i)sonnet.*5[.-]5|5[.-]5.*sonnet`), "claude-sonnet-5-5"},
		{regexp.MustCompile(`(?i)opus`), "claude-opus-4-6-thinking"},
		{regexp.MustCompile(`(?i)sonnet|claude`), "claude-sonnet-4-6"},
		{regexp.MustCompile(`(?i)gpt.*oss|oss`), "gpt-oss-120b-medium"},
	},
}

// ResolveAlias resolves rawModel against the configured per-tool alias map using
// exact lookup, synonyms, deterministic prefix match, and regex pattern rules.
// Returns "" when no alias is mapped (caller should passthrough).
func ResolveAlias(tool Tool, rawModel string, aliases map[string]string) string {
	if rawModel == "" || len(aliases) == 0 || ShouldSkipMapping(tool, rawModel) {
		return ""
	}
	normalized := strings.TrimPrefix(strings.TrimSpace(rawModel), "models/")
	lookup := normalized
	if syn, ok := modelSynonyms[tool][normalized]; ok {
		lookup = syn
	}
	if mapped := strings.TrimSpace(aliases[lookup]); mapped != "" {
		return mapped
	}

	keys := make([]string, 0, len(aliases))
	for k, v := range aliases {
		if k != "" && strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.HasPrefix(lookup, k) || strings.HasPrefix(k, lookup) {
			return strings.TrimSpace(aliases[k])
		}
	}
	for _, rule := range modelPatterns[tool] {
		if rule.re.MatchString(lookup) {
			if mapped := strings.TrimSpace(aliases[rule.alias]); mapped != "" {
				return mapped
			}
		}
	}
	return ""
}

// PassthroughHostRewrite rewrites prod CloudCode host to daily-cloudcode-pa on
// generation endpoints only (auth/login requests must keep their original host).
func PassthroughHostRewrite(host, reqPath string) string {
	if strings.EqualFold(host, "cloudcode-pa.googleapis.com") &&
		(strings.Contains(reqPath, ":generateContent") || strings.Contains(reqPath, ":streamGenerateContent")) {
		return "daily-cloudcode-pa.googleapis.com"
	}
	return host
}

// RewriteAntigravityUserAgent replaces the version token in an Antigravity
// User-Agent string while preserving any trailing platform suffix.
func RewriteAntigravityUserAgent(userAgent, version string) string {
	const hubPrefix = "antigravity/hub/"
	const barePrefix = "antigravity/"
	for _, prefix := range []string{hubPrefix, barePrefix} {
		if strings.HasPrefix(userAgent, prefix) {
			rest := userAgent[len(prefix):]
			suffix := ""
			if idx := strings.IndexByte(rest, ' '); idx >= 0 {
				suffix = rest[idx:]
			}
			return prefix + version + suffix
		}
	}
	return userAgent
}

// ApplyAntigravityIDEVersionOverride updates User-Agent and metadata.ideVersion
// on Antigravity generation requests passed through to upstream CloudCode.
func ApplyAntigravityIDEVersionOverride(reqPath string, userAgent string, body []byte) (nextUA string, nextBody []byte, changed bool) {
	isGen := strings.Contains(reqPath, ":generateContent") || strings.Contains(reqPath, ":streamGenerateContent")
	if !isGen {
		return userAgent, body, false
	}
	nextUA = RewriteAntigravityUserAgent(userAgent, AntigravityIDEVersion)
	uaChanged := nextUA != userAgent

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nextUA, body, uaChanged
	}
	rawMeta, ok := payload["metadata"]
	if !ok {
		return nextUA, body, uaChanged
	}
	var meta map[string]any
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return nextUA, body, uaChanged
	}
	if !shouldRewriteMetadata(meta) {
		return nextUA, body, uaChanged
	}
	meta["ideVersion"] = AntigravityIDEVersion
	encodedMeta, err := json.Marshal(meta)
	if err != nil {
		return nextUA, body, uaChanged
	}
	payload["metadata"] = encodedMeta
	encodedBody, err := json.Marshal(payload)
	if err != nil {
		return nextUA, body, uaChanged
	}
	return nextUA, encodedBody, true
}

func shouldRewriteMetadata(meta map[string]any) bool {
	if meta == nil {
		return false
	}
	if v, ok := meta["ideName"].(string); ok && strings.EqualFold(v, "antigravity") {
		return true
	}
	if v, ok := meta["ideType"].(string); ok && strings.EqualFold(v, "ANTIGRAVITY") {
		return true
	}
	_, hasVersion := meta["ideVersion"]
	return hasVersion
}

var dumpBlacklist = []string{
	"recordCodeAssistMetrics",
	"recordTrajectoryAnalytics",
	"fetchAdminControls",
	"listExperiments",
	"fetchUserInfo",
}

// IsDumpBlacklisted reports whether a URL should be skipped by debug dumps.
func IsDumpBlacklisted(reqURL string) bool {
	for _, part := range dumpBlacklist {
		if strings.Contains(reqURL, part) {
			return true
		}
	}
	return false
}
