package httpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestAgentFeedbackContract(t *testing.T) {
	_, store, _, server := setupV27TestServer(t, "")
	want := map[string]any{
		"newIssueUrl":         "https://github.com/xJogger/MangaAlpha/issues/new",
		"bugUrl":              "https://github.com/xJogger/MangaAlpha/issues/new?template=bug_report.yml",
		"featureUrl":          "https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml",
		"securityUrl":         "https://github.com/xJogger/MangaAlpha/security/advisories/new",
		"draftOnly":           true,
		"diagnosticsEndpoint": "/api/agent/v1/diagnostics",
		"feedbackCenterUrl":   "https://malpha.cc/feedback",
		"inAppFeedbackPath":   "/admin?tab=settings#diagnostics",
	}
	get := func(path, cookie string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %s", path, resp.Status)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	checkMarkdown := func(markdown string) {
		t.Helper()
		for _, token := range []string{
			want["newIssueUrl"].(string) + ")", want["bugUrl"].(string),
			want["featureUrl"].(string), want["securityUrl"].(string), want["diagnosticsEndpoint"].(string),
			want["feedbackCenterUrl"].(string), want["inAppFeedbackPath"].(string),
			"官方反馈中心", "缓存与设置 → 官方反馈中心", "draftOnly: true", "MAFB-", "严禁索取或读取",
			"SECURITY.md", "能力缺口", "停止危险重试", "严禁探测未文档化", "严禁 Agent 代为提交",
			"用户审阅草稿后自行发布", "status.dir", "真实域名", "内网 IP", "Token", "API Key",
			"Cookie", "密码", "真实下载链接", "115 账号", "本地绝对路径", "私密书名", "原始未脱敏错误",
			"~~~markdown", "appVersion", "apiVersion", "路径模板", "稳定错误码", "脱敏复现步骤",
			"component、stage、status、code",
		} {
			if !strings.Contains(markdown, token) {
				t.Errorf("guide missing %q", token)
			}
		}
	}
	cookie := claimAndLoginCookie(t, store)
	for _, endpoint := range []struct {
		path, cookie string
	}{
		{"/api/agent/v1/manifest", cookie},
		{"/api/agent/v1/guide?format=json", ""},
		{"/api/agent/v1/playbooks/bangumi-match?format=json", ""},
	} {
		var result struct {
			Feedback      map[string]any `json:"feedback"`
			GuideMarkdown string         `json:"guideMarkdown"`
		}
		if err := json.Unmarshal(get(endpoint.path, endpoint.cookie), &result); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(result.Feedback, want) {
			t.Fatalf("%s feedback = %+v, want %+v", endpoint.path, result.Feedback, want)
		}
		if endpoint.cookie == "" {
			checkMarkdown(result.GuideMarkdown)
		}
	}
	for _, path := range []string{"/api/agent/v1/guide", "/api/agent/v1/playbooks/bangumi-match"} {
		checkMarkdown(string(get(path, "")))
	}
}
