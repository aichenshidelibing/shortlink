package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestErrorPageDisplaysNumericStatusCode(t *testing.T) {
	html := string(errorPage(http.StatusNotFound, "短链不存在", "msg", "detail"))
	if !strings.Contains(html, "404 · Not Found") {
		t.Fatalf("expected '404 · Not Found' in errorPage, got: %s", html)
	}
	if strings.Contains(html, "Not Found · Not Found") {
		t.Fatal("errorPage still duplicates status text")
	}
}

func TestParseUAClassifiesEdgeIOSAndBots(t *testing.T) {
	cases := []struct {
		name    string
		ua      string
		device  string
		browser string
		osName  string
		isBot   bool
	}{
		{
			name:    "Edge on Windows",
			ua:      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36 Edg/125.0.0.0",
			device:  "desktop",
			browser: "edge",
			osName:  "windows",
		},
		{
			name:    "Safari on iPhone",
			ua:      "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1",
			device:  "mobile",
			browser: "safari",
			osName:  "ios",
		},
		{
			name:    "Safari on iPad",
			ua:      "Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/604.1",
			device:  "tablet",
			browser: "safari",
			osName:  "ios",
		},
		{
			name:    "Mobile Googlebot stays bot",
			ua:      "Mozilla/5.0 (Linux; Android 6.0.1; Nexus 5X Build/MMB29P) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Mobile Safari/537.36 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
			device:  "bot",
			browser: "chrome",
			osName:  "android",
			isBot:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			device, browser, osName, isBot := parseUA(tc.ua)
			if device != tc.device || browser != tc.browser || osName != tc.osName || isBot != tc.isBot {
				t.Fatalf("parseUA() = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
					device, browser, osName, isBot, tc.device, tc.browser, tc.osName, tc.isBot)
			}
		})
	}
}

func TestFormatRiskReasonsParsesJSON(t *testing.T) {
	if got := formatRiskReasons(`["suspicious_tld:xyz","ip_based_url"]`); got != "suspicious_tld:xyz · ip_based_url" {
		t.Fatalf("formatRiskReasons() = %q", got)
	}
	if got := formatRiskReasons(""); got == "" {
		t.Fatal("expected fallback reason text")
	}
}
