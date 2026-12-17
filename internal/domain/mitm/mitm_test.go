package mitm

import "testing"

func TestToolForHost(t *testing.T) {
	cases := []struct {
		host string
		want Tool
		ok   bool
	}{
		{"daily-cloudcode-pa.googleapis.com", ToolAntigravity, true},
		{"cloudcode-pa.googleapis.com:443", ToolAntigravity, true},
		{"api.individual.githubcopilot.com", ToolCopilot, true},
		{"runtime.us-east-1.kiro.dev", ToolKiro, true},
		{"q.us-east-1.amazonaws.com", ToolKiro, true},
		{"codewhisperer.us-east-1.amazonaws.com", ToolKiro, true},
		{"example.com", "", false},
	}
	for _, tc := range cases {
		got, ok := ToolForHost(tc.host)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ToolForHost(%q) = (%q, %v), want (%q, %v)", tc.host, got, ok, tc.want, tc.ok)
		}
	}
}

func TestIsChatRequest(t *testing.T) {
	if !IsChatRequest(ToolAntigravity, "/v1internal:streamGenerateContent?alt=sse", nil) {
		t.Fatal("expected antigravity streamGenerateContent to match")
	}
	if IsChatRequest(ToolAntigravity, "/v1internal:fetchUserInfo", nil) {
		t.Fatal("did not expect fetchUserInfo to match")
	}
	if !IsChatRequest(ToolCopilot, "/v1/messages", nil) {
		t.Fatal("expected copilot /v1/messages to match")
	}
	if !IsChatRequest(ToolKiro, "/", map[string][]string{"X-Amz-Target": {"KiroRuntimeService.GenerateAssistantResponse"}}) {
		t.Fatal("expected kiro x-amz-target to match")
	}
	if IsChatRequest(ToolKiro, "/", map[string][]string{"X-Amz-Target": {"KiroRuntimeService.ListModels"}}) {
		t.Fatal("did not expect kiro ListModels to match")
	}
}

func TestExtractModelAndResolveAlias(t *testing.T) {
	tiered := []byte(`{"request":{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}}`)
	if got := ExtractModel("/v1beta/models/gemini-3.8-flash-tiered:streamGenerateContent", tiered); got != "gemini-3.8-flash-high" {
		t.Fatalf("ExtractModel tiered = %q, want gemini-3.8-flash-high", got)
	}

	kiroBody := []byte(`{"conversationState":{"currentMessage":{"userInputMessage":{"modelId":"claude-sonnet-4"}}}}`)
	if got := ExtractModel("/", kiroBody); got != "claude-sonnet-4" {
		t.Fatalf("ExtractModel kiro = %q, want claude-sonnet-4", got)
	}

	aliases := map[string]string{
		"gemini-3.8-flash-medium": "openai/gpt-4o",
		"gemini-3.8-flash-high":   "anthropic/claude-sonnet-4",
	}
	if got := ResolveAlias(ToolAntigravity, "tab_jump_flash_lite_preview", aliases); got != "" {
		t.Fatalf("expected tab_ autocomplete to skip mapping, got %q", got)
	}
	if got := ResolveAlias(ToolAntigravity, "gemini-default", aliases); got != "openai/gpt-4o" {
		t.Fatalf("ResolveAlias(gemini-default) = %q, want openai/gpt-4o", got)
	}
	if got := ResolveAlias(ToolAntigravity, "some-flash-agent-model", aliases); got != "anthropic/claude-sonnet-4" {
		t.Fatalf("ResolveAlias(pattern) = %q, want anthropic/claude-sonnet-4", got)
	}
}

func TestApplyAntigravityIDEVersionOverride(t *testing.T) {
	body := []byte(`{"metadata":{"ideName":"Antigravity","ideVersion":"1.0.0"},"request":{}}`)
	ua, nextBody, changed := ApplyAntigravityIDEVersionOverride(
		"/v1internal:generateContent",
		"antigravity/hub/1.0.0 darwin/arm64",
		body,
	)
	if !changed {
		t.Fatal("expected override to apply")
	}
	if ua != "antigravity/hub/2.33.0 darwin/arm64" {
		t.Fatalf("unexpected ua: %q", ua)
	}
	if string(nextBody) == string(body) {
		t.Fatal("expected metadata.ideVersion to be updated")
	}
}
