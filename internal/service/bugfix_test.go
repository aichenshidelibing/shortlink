package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"shortlink/internal/config"
	"shortlink/internal/filter"
	"shortlink/internal/model"
	"shortlink/internal/notice"
	"shortlink/internal/repository"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestWordFilterMatchesUppercaseRulesAndRegexWhitelist(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.WordRule{}, &model.WhiteList{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewWordRepository(db)
	if err := repo.CreateRule(context.Background(), &model.WordRule{Word: "BadWord", Level: 2, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRule(context.Background(), &model.WordRule{Word: "bad", Level: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRule(context.Background(), &model.WordRule{Word: "safe123", Level: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateWhiteList(context.Background(), &model.WhiteList{Pattern: `^safe\d+$`, IsRegex: true, Type: "word"}); err != nil {
		t.Fatal(err)
	}

	svc := NewWordFilterService(repo, filter.NewDFA(), nil)
	if err := svc.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	found, level, match := svc.Check("visit BADWORD now")
	if !found || level != 2 || match != "badword" {
		t.Fatalf("expected highest-level uppercase match (true,2,badword), got (%v,%d,%q)", found, level, match)
	}

	found, _, _ = svc.Check("this is safe123 ok")
	if found {
		t.Fatal("expected regex-whitelisted word safe123 to be allowed")
	}
}

func TestModerationDecodesOpenAIObjectFormat(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results": [{
				"flagged": true,
				"categories": {"sexual": true, "violence": false},
				"category_scores": {"sexual": 0.92, "violence": 0.01}
			}]
		}`))
	}))
	defer ts.Close()

	svc := NewModerationService(&ModerationConfig{Enabled: true, OpenAIKey: "sk-test"}, nil)
	svc.endpoint = ts.URL

	flagged, reason := svc.CheckURL(context.Background(), "https://example.com/bad")
	if !flagged {
		t.Fatal("expected moderation to flag response")
	}
	if !strings.Contains(reason, "sexual(92%)") {
		t.Fatalf("unexpected moderation reason: %q", reason)
	}
}

func TestReportBotManualStatsCalculation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ReporterStats{}); err != nil {
		t.Fatal(err)
	}
	bot := NewReportBot(db, nil)
	ctx := context.Background()

	s1 := bot.UpdateStatsOnManual(ctx, "hash1", true)
	if s1 == nil || s1.ApprovedCount != 1 || s1.RejectedCount != 0 {
		t.Fatalf("unexpected initial stats: %+v", s1)
	}
	s2 := bot.UpdateStatsOnManual(ctx, "hash1", false)
	if s2 == nil || s2.ApprovedCount != 1 || s2.RejectedCount != 1 || s2.TrustScore != 0.5 {
		t.Fatalf("expected 50%% trust score after 1 approve + 1 reject, got %+v", s2)
	}
}

func TestNormalizeDestinationURLPreservesIPv6Brackets(t *testing.T) {
	got, err := NormalizeDestinationURL("https://[2606:4700:4700::1111]/dns", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.URL != "https://[2606:4700:4700::1111]/dns" {
		t.Fatalf("IPv6 URL lost brackets: %q", got.URL)
	}
}

func TestBuildAvailabilityBarsIncludesNowSample(t *testing.T) {
	now := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	samples := []model.AvailabilitySample{
		{CheckedAt: now, Available: true, LatencyMs: 20},
	}
	bars := buildAvailabilityBars(now.Add(-time.Hour), now, samples)
	if len(bars) != 60 {
		t.Fatalf("expected 60 bars, got %d", len(bars))
	}
	if bars[59] != "ok" {
		t.Fatalf("expected last bar to include sample at CheckedAt==now, got %q", bars[59])
	}
}

func TestCaptchaActiveSupportsTurnstileProvider(t *testing.T) {
	svc := NewCaptchaService(&config.CaptchaConfig{
		Enabled:        true,
		Provider:       "turnstile",
		NormalProvider: "turnstile",
	}, nil)
	decision := svc.Decide(context.Background(), CaptchaActionCreateLink, "1.2.3.4")
	if !decision.Required || decision.Provider != "turnstile" {
		t.Fatalf("expected turnstile captcha decision, got %+v", decision)
	}
}

func TestFeishuNotifierUsesStringTimestampAndOmitsEmptySign(t *testing.T) {
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	n := notice.NewFeishuNotifier(ts.URL, "my-secret")
	if err := n.Send(context.Background(), "hello"); err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if _, ok := body["timestamp"].(string); !ok {
		t.Fatalf("expected feishu timestamp to be string, got %T (%v)", body["timestamp"], body["timestamp"])
	}

	body = nil
	nNoSecret := notice.NewFeishuNotifier(ts.URL, "")
	if err := nNoSecret.Send(context.Background(), "hello"); err != nil {
		t.Fatalf("send without secret failed: %v", err)
	}
	if _, exists := body["sign"]; exists {
		t.Fatalf("expected no sign field when secret is empty, got %v", body)
	}
}
