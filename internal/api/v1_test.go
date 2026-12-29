package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"shortlink/internal/config"
	"shortlink/internal/crypto"
	"shortlink/internal/middleware"
	"shortlink/internal/model"
	"shortlink/internal/repository"
	"shortlink/internal/service"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type v1TestEnv struct {
	router    *gin.Engine
	apiKeySvc *service.APIKeyService
	linkRepo  *repository.LinkRepository
	clickRepo *repository.ClickRepository
}

func setupV1TestEnv(t *testing.T) *v1TestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Link{},
		&model.RecycledCode{},
		&model.Admin{},
		&model.AdminSetting{},
		&model.APIKey{},
		&model.Click{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	strong := crypto.NewStrongCrypto(crypto.MustGetKey("unit-test-encryption-key-32bytes!"))
	weak := crypto.NewWeakCrypto("unit-test-encryption-key-32bytes!")
	cryptoMgr := crypto.NewCryptoManager(strong, weak)

	linkRepo := repository.NewLinkRepository(db)
	adminRepo := repository.NewAdminRepository(db)
	apiKeyRepo := repository.NewAPIKeyRepository(db)
	clickRepo := repository.NewClickRepository(db)

	cfg := &config.Config{
		Server:    config.ServerConfig{TrustedProxy: true},
		Shortlink: config.ShortlinkConfig{DefaultLength: 6, MinCustomLength: 4, MaxCustomLength: 32},
		Features:  config.FeaturesConfig{AllowCustomCode: true},
	}

	linkSvc := service.NewLinkService(&cfg.Shortlink, linkRepo, nil, adminRepo, strong, nil)
	apiKeySvc := service.NewAPIKeyService(apiKeyRepo, nil, cryptoMgr, nil)
	statsSvc := service.NewStatsService(clickRepo, linkRepo, nil)

	pub := NewPublicHandler(linkSvc, apiKeySvc, nil, nil, nil, nil, nil, nil, nil, nil, cfg)
	pub.SetStatsService(statsSvc)

	r := gin.New()
	apiV1 := r.Group("/api/v1")
	apiV1.Use(middleware.APIKeyAuth(apiKeySvc))
	{
		apiV1.GET("/me", pub.GetAPIKeyMe)
		apiV1.GET("/links", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:read_own"), pub.ListOwnLinks)
		apiV1.POST("/links", middleware.RequireAPIKeyPermission(apiKeySvc, "links:create"), pub.CreateLink)
		apiV1.POST("/links/batch", middleware.RequireAPIKeyPermission(apiKeySvc, "links:batch_create"), pub.BatchCreateLinks)
		apiV1.POST("/links/batch-delete", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:delete_own"), pub.BatchDeleteOwnLinks)
		apiV1.GET("/links/:code", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:read_own"), pub.GetOwnLink)
		apiV1.PATCH("/links/:code", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:update_own"), pub.UpdateOwnLink)
		apiV1.DELETE("/links/:code", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:delete_own"), pub.DeleteOwnLink)
		apiV1.GET("/links/:code/stats", middleware.RequireAPIKeyReadPermission(apiKeySvc, "stats:read_own"), pub.GetOwnLinkStats)
		apiV1.GET("/codes/:code/available", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:create", "links:read_own"), pub.CheckCodeAvailable)
		apiV1.POST("/urls/check", middleware.RequireAPIKeyReadPermission(apiKeySvc, "links:create", "links:read_own"), pub.CheckURLPolicy)
	}

	return &v1TestEnv{router: r, apiKeySvc: apiKeySvc, linkRepo: linkRepo, clickRepo: clickRepo}
}

func (e *v1TestEnv) doReq(t *testing.T, method, path, headerName, headerVal string, payload any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	if payload != nil {
		if err := json.NewEncoder(&body).Encode(payload); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &body)
	req.Host = "s.example.test"
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if headerName != "" {
		req.Header.Set(headerName, headerVal)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)

	var decoded map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w, decoded
}

func TestAPIv1AuthHeadersAndMe(t *testing.T) {
	env := setupV1TestEnv(t)
	plain, _, err := env.apiKeySvc.CreateWithOptions(context.Background(), service.APIKeyOptions{
		Name:           "dev-app",
		Purpose:        "integration",
		Permissions:    []string{"links:create", "links:read_own"},
		QuotaPerMinute: 10,
		QuotaPerDay:    100,
		AllowedDomains: "example.com",
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}

	// Missing auth -> 401
	w, _ := env.doReq(t, http.MethodGet, "/api/v1/me", "", "", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", w.Code)
	}

	// Authorization: Bearer sl_...
	w, resp := env.doReq(t, http.MethodGet, "/api/v1/me", "Authorization", "Bearer "+plain, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with Bearer token, got %d: %s", w.Code, w.Body.String())
	}
	data := resp["data"].(map[string]any)
	if data["name"] != "dev-app" || data["allowed_domains"] != "example.com" {
		t.Fatalf("unexpected /me data: %+v", data)
	}
	quotas := data["quotas"].(map[string]any)
	month := quotas["month"].(map[string]any)
	if int(month["remaining"].(float64)) != -1 {
		t.Fatalf("expected unlimited month remaining=-1, got %v", month)
	}

	// X-API-Key also works
	w, _ = env.doReq(t, http.MethodGet, "/api/v1/me", "X-API-Key", plain, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with X-API-Key, got %d", w.Code)
	}
}

func TestAPIv1CRUDStatsAndOwnershipIsolation(t *testing.T) {
	env := setupV1TestEnv(t)
	ctx := context.Background()

	keyA, _, err := env.apiKeySvc.CreateWithOptions(ctx, service.APIKeyOptions{
		Name:        "key-a",
		Permissions: []string{"*"},
	})
	if err != nil {
		t.Fatalf("create keyA: %v", err)
	}
	keyB, _, err := env.apiKeySvc.CreateWithOptions(ctx, service.APIKeyOptions{
		Name:        "key-b",
		Permissions: []string{"*"},
	})
	if err != nil {
		t.Fatalf("create keyB: %v", err)
	}

	// Create 2 links with Key A
	w, resp := env.doReq(t, http.MethodPost, "/api/v1/links", "Authorization", "Bearer "+keyA, map[string]any{
		"url":         "https://example.com/alpha",
		"custom_code": "alpha01",
		"ttl":         3600,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("create link 1 failed: %d %s", w.Code, w.Body.String())
	}
	d1 := resp["data"].(map[string]any)
	if d1["short_code"] != "alpha01" || d1["expires_at"] == nil {
		t.Fatalf("unexpected create response: %+v", d1)
	}

	w, _ = env.doReq(t, http.MethodPost, "/api/v1/links", "Authorization", "Bearer "+keyA, map[string]any{
		"url":         "https://example.org/beta",
		"custom_code": "beta02",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("create link 2 failed: %d %s", w.Code, w.Body.String())
	}

	// List own links with search filter
	w, resp = env.doReq(t, http.MethodGet, "/api/v1/links?q=alpha", "Authorization", "Bearer "+keyA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", w.Code, w.Body.String())
	}
	listData := resp["data"].(map[string]any)
	if int(listData["total"].(float64)) != 1 {
		t.Fatalf("expected 1 filtered link, got %+v", listData)
	}

	// Ownership isolation: Key B sees 0 links and gets 404 on Key A's link
	w, resp = env.doReq(t, http.MethodGet, "/api/v1/links", "Authorization", "Bearer "+keyB, nil)
	if w.Code != http.StatusOK || int(resp["data"].(map[string]any)["total"].(float64)) != 0 {
		t.Fatalf("expected keyB list total=0, got %d %s", w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/links/alpha01", nil},
		{http.MethodPatch, "/api/v1/links/alpha01", map[string]any{"status": 0}},
		{http.MethodDelete, "/api/v1/links/alpha01", nil},
		{http.MethodGet, "/api/v1/links/alpha01/stats", nil},
	} {
		w, _ = env.doReq(t, tc.method, tc.path, "Authorization", "Bearer "+keyB, tc.body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("cross-key %s %s expected 404, got %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// Key A updates link target & disables it
	w, resp = env.doReq(t, http.MethodPatch, "/api/v1/links/alpha01", "Authorization", "Bearer "+keyA, map[string]any{
		"url":    "https://example.com/alpha-v2",
		"status": 0,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("patch failed: %d %s", w.Code, w.Body.String())
	}
	updated := resp["data"].(map[string]any)
	if updated["url"] != "https://example.com/alpha-v2" || int(updated["status"].(float64)) != 0 {
		t.Fatalf("unexpected updated link: %+v", updated)
	}

	// Status filter disabled returns only alpha01
	w, resp = env.doReq(t, http.MethodGet, "/api/v1/links?status=disabled", "Authorization", "Bearer "+keyA, nil)
	if w.Code != http.StatusOK || int(resp["data"].(map[string]any)["total"].(float64)) != 1 {
		t.Fatalf("expected 1 disabled link, got %d %s", w.Code, w.Body.String())
	}

	// Seed a click and query own stats with ?days=30
	alphaLink, err := env.linkRepo.GetByCode(ctx, "alpha01")
	if err != nil {
		t.Fatalf("get alpha01: %v", err)
	}
	if err := env.clickRepo.CreateBatch(ctx, []*model.Click{{
		LinkID:      alphaLink.ID,
		Country:     "CN",
		Device:      "desktop",
		Browser:     "Chrome",
		OS:          "Linux",
		VisitorHash: "v1",
		Hour:        12,
		ClickedAt:   time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("seed click: %v", err)
	}
	w, resp = env.doReq(t, http.MethodGet, "/api/v1/links/alpha01/stats?days=30", "Authorization", "Bearer "+keyA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("stats failed: %d %s", w.Code, w.Body.String())
	}
	statsData := resp["data"].(map[string]any)
	if statsData["short_code"] != "alpha01" || int(statsData["unique_visitors"].(float64)) != 1 || int(statsData["unique_countries"].(float64)) != 1 {
		t.Fatalf("unexpected stats: %+v", statsData)
	}

	// Batch delete: Key B cannot delete Key A's link
	w, resp = env.doReq(t, http.MethodPost, "/api/v1/links/batch-delete", "Authorization", "Bearer "+keyB, map[string]any{
		"codes": []string{"alpha01"},
	})
	if w.Code != http.StatusOK || int(resp["data"].(map[string]any)["deleted"].(float64)) != 0 {
		t.Fatalf("keyB should not delete keyA link: %d %s", w.Code, w.Body.String())
	}

	// Key A deletes alpha01 via DELETE and beta02 via batch-delete
	w, _ = env.doReq(t, http.MethodDelete, "/api/v1/links/alpha01", "Authorization", "Bearer "+keyA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete alpha01 failed: %d %s", w.Code, w.Body.String())
	}
	w, resp = env.doReq(t, http.MethodPost, "/api/v1/links/batch-delete", "Authorization", "Bearer "+keyA, map[string]any{
		"codes": []string{"beta02", "nonexistent"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("batch delete failed: %d %s", w.Code, w.Body.String())
	}
	bd := resp["data"].(map[string]any)
	if int(bd["deleted"].(float64)) != 1 || int(bd["failed"].(float64)) != 1 {
		t.Fatalf("unexpected batch delete summary: %+v", bd)
	}
}

func TestAPIv1PermissionsAndPrechecks(t *testing.T) {
	env := setupV1TestEnv(t)
	ctx := context.Background()

	// Key with only links:create and domain restriction
	createOnlyKey, _, err := env.apiKeySvc.CreateWithOptions(ctx, service.APIKeyOptions{
		Name:           "create-only",
		Permissions:    []string{"links:create"},
		AllowedDomains: "allowed.example",
		DeniedDomains:  "blocked.allowed.example",
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}

	// Restricted endpoints return 403
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/links"},
		{http.MethodGet, "/api/v1/links/abc123"},
		{http.MethodPatch, "/api/v1/links/abc123"},
		{http.MethodDelete, "/api/v1/links/abc123"},
		{http.MethodGet, "/api/v1/links/abc123/stats"},
	} {
		w, _ := env.doReq(t, tc.method, tc.path, "X-API-Key", createOnlyKey, nil)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s %s without permission, got %d", tc.method, tc.path, w.Code)
		}
	}

	// Code availability works with links:create
	w, resp := env.doReq(t, http.MethodGet, "/api/v1/codes/fresh99/available", "X-API-Key", createOnlyKey, nil)
	if w.Code != http.StatusOK || resp["data"].(map[string]any)["available"] != true {
		t.Fatalf("expected fresh99 available, got %d %s", w.Code, w.Body.String())
	}
	w, resp = env.doReq(t, http.MethodGet, "/api/v1/codes/api/available", "X-API-Key", createOnlyKey, nil)
	if w.Code != http.StatusOK || resp["data"].(map[string]any)["available"] != false {
		t.Fatalf("expected reserved 'api' unavailable, got %d %s", w.Code, w.Body.String())
	}

	// URL policy check: allowed vs denied vs private IP
	w, resp = env.doReq(t, http.MethodPost, "/api/v1/urls/check", "X-API-Key", createOnlyKey, map[string]any{
		"url": "allowed.example/path",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("urls/check failed: %d %s", w.Code, w.Body.String())
	}
	checkData := resp["data"].(map[string]any)
	if checkData["allowed"] != true || checkData["normalized_url"] != "https://allowed.example/path" {
		t.Fatalf("unexpected allowed url check: %+v", checkData)
	}

	w, resp = env.doReq(t, http.MethodPost, "/api/v1/urls/check", "X-API-Key", createOnlyKey, map[string]any{
		"url": "https://blocked.allowed.example/secret",
	})
	if w.Code != http.StatusOK || resp["data"].(map[string]any)["allowed"] != false {
		t.Fatalf("expected denied subdomain to be disallowed, got %d %s", w.Code, w.Body.String())
	}

	w, resp = env.doReq(t, http.MethodPost, "/api/v1/urls/check", "X-API-Key", createOnlyKey, map[string]any{
		"url": "http://127.0.0.1:8080/internal",
	})
	if w.Code != http.StatusOK || resp["data"].(map[string]any)["allowed"] != false {
		t.Fatalf("expected loopback url to be disallowed, got %d %s", w.Code, w.Body.String())
	}
}
