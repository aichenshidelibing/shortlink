package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"shortlink/internal/config"
	"shortlink/internal/crypto"
	"shortlink/internal/filter"
	"shortlink/internal/model"
	"shortlink/internal/repository"
	"shortlink/internal/service"
)

func TestSettingsWithRuntimeDefaultsIncludesNotificationConfig(t *testing.T) {
	noticeSvc := service.NewNoticeService(&config.NotificationConfig{
		Feishu: config.FeishuConfig{
			Enabled: true,
			Webhook: "https://example.com/feishu",
			Secret:  "feishu-secret",
		},
		Telegram: config.TelegramConfig{
			Enabled:  true,
			BotToken: "bot-token",
			ChatID:   "chat-id",
		},
		Webhook: config.WebhookConfig{
			Enabled: true,
			URL:     "https://example.com/webhook",
			Secret:  "hook-secret",
		},
	}, nil)

	h := &AdminHandler{noticeSvc: noticeSvc}
	got := h.settingsWithRuntimeDefaults(`{}`)

	var raw map[string]any
	if err := json.Unmarshal([]byte(got), &raw); err != nil {
		t.Fatalf("unmarshal settings json: %v", err)
	}

	checks := map[string]any{
		"feishu":         true,
		"feishu_webhook": "https://example.com/feishu",
		"feishu_secret":  "feishu-secret",
		"telegram":       true,
		"tg_token":       "bot-token",
		"tg_chat":        "chat-id",
		"webhook":        true,
		"webhook_url":    "https://example.com/webhook",
		"webhook_secret": "hook-secret",
	}
	for key, want := range checks {
		if got := raw[key]; got != want {
			t.Fatalf("%s mismatch: got %#v want %#v", key, got, want)
		}
	}
}

func TestSettingsMigrateLegacyDisplayVersion(t *testing.T) {
	h := &AdminHandler{}
	for _, test := range []struct{ input, want string }{
		{`{}`, "1.5"},
		{`{"version":"BETA2.0-ALPHA"}`, "1.5"},
		{`{"version":"custom-display"}`, "custom-display"},
	} {
		var got map[string]any
		if err := json.Unmarshal([]byte(h.settingsWithRuntimeDefaults(test.input)), &got); err != nil {
			t.Fatal(err)
		}
		if got["version"] != test.want {
			t.Fatalf("version for %s: got %v want %s", test.input, got["version"], test.want)
		}
	}
}

func TestAdminLinksFilterStatusToggleAndWordFilterCRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Link{}, &model.RecycledCode{}, &model.AdminSetting{}, &model.WordRule{}, &model.WhiteList{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	strong := crypto.NewStrongCrypto(crypto.MustGetKey("admin-test-key-32bytes-minimum!!"))
	linkRepo := repository.NewLinkRepository(db)
	adminRepo := repository.NewAdminRepository(db)
	wordRepo := repository.NewWordRepository(db)
	linkSvc := service.NewLinkService(&config.ShortlinkConfig{DefaultLength: 6, MinCustomLength: 4, MaxCustomLength: 32}, linkRepo, nil, adminRepo, strong, nil)
	wordSvc := service.NewWordFilterService(wordRepo, filter.NewDFA(), nil)

	if _, err := linkSvc.CreateWithOptions(context.Background(), service.CreateOptions{OriginalURL: "https://example.com/a", CustomCode: "findme1"}); err != nil {
		t.Fatalf("seed link 1: %v", err)
	}
	if _, err := linkSvc.CreateWithOptions(context.Background(), service.CreateOptions{OriginalURL: "https://example.com/b", CustomCode: "other22"}); err != nil {
		t.Fatalf("seed link 2: %v", err)
	}

	h := &AdminHandler{linkSvc: linkSvc, wordFilterSvc: wordSvc}
	r := gin.New()
	r.GET("/links", h.ListLinks)
	r.PATCH("/links/:code/status", h.SetLinkStatus)
	r.GET("/wordfilter/rules", h.ListWordRules)
	r.POST("/wordfilter/rules", h.CreateWordRule)
	r.DELETE("/wordfilter/rules/:id", h.DeleteWordRule)
	r.GET("/wordfilter/whitelist", h.ListWordWhiteList)
	r.POST("/wordfilter/whitelist", h.CreateWordWhiteList)
	r.DELETE("/wordfilter/whitelist/:id", h.DeleteWordWhiteList)

	doJSON := func(method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}

	// Disable findme1 and filter by q + status=disabled
	w, _ := doJSON(http.MethodPatch, "/links/findme1/status", map[string]any{"status": 0})
	if w.Code != http.StatusOK {
		t.Fatalf("disable link failed: %d %s", w.Code, w.Body.String())
	}
	w, out := doJSON(http.MethodGet, "/links?q=findme&status=disabled", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("filtered links failed: %d %s", w.Code, w.Body.String())
	}
	data := out["data"].(map[string]any)
	if int(data["total"].(float64)) != 1 {
		t.Fatalf("expected 1 disabled filtered link, got %+v", data)
	}

	// Add word rule & verify DFA immediately matches it
	w, out = doJSON(http.MethodPost, "/wordfilter/rules", map[string]any{"word": "badphrase", "level": 2})
	if w.Code != http.StatusOK {
		t.Fatalf("create word rule failed: %d %s", w.Code, w.Body.String())
	}
	if found, lvl, _ := wordSvc.Check("contains BADPHRASE here"); !found || lvl != 2 {
		t.Fatalf("expected word filter to match newly added rule immediately, got (%v, %d)", found, lvl)
	}

	// Add regex whitelist & verify it exempts the word
	w, _ = doJSON(http.MethodPost, "/wordfilter/whitelist", map[string]any{"pattern": "^badphrase$", "is_regex": true})
	if w.Code != http.StatusOK {
		t.Fatalf("create whitelist failed: %d %s", w.Code, w.Body.String())
	}
	if found, _, _ := wordSvc.Check("badphrase"); found {
		t.Fatal("expected whitelisted word to be allowed")
	}

	// Reject invalid regex whitelist
	w, _ = doJSON(http.MethodPost, "/wordfilter/whitelist", map[string]any{"pattern": "[invalid", "is_regex": true})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid regex, got %d", w.Code)
	}
}
