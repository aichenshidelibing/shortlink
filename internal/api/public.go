package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"shortlink/internal/config"
	"shortlink/internal/model"
	"shortlink/internal/service"
	"shortlink/internal/version"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type publicMessage struct {
	Title   string `json:"title"`
	Content string `json:"content"`
	Level   string `json:"level"`
	Enabled bool   `json:"enabled"`
}

type dynamicSettings struct {
	SettingsLoaded             bool `json:"-"`
	QRShowDirectSet            bool `json:"-"`
	TTLAllowNeverSet           bool `json:"-"`
	CaptchaEnabledSet          bool `json:"-"`
	BGEnabledSet               bool `json:"-"`
	RiskInterstitialEnabledSet bool `json:"-"`

	CFEnabled                 bool            `json:"cf_enabled"`
	CFSiteKey                 string          `json:"cf_site_key"`
	CFSecret                  string          `json:"cf_secret_key"`
	CaptchaEnabled            bool            `json:"captcha_enabled"`
	CaptchaProvider           string          `json:"captcha_provider"`
	CaptchaMode               string          `json:"captcha_mode"`
	CaptchaNormalProvider     string          `json:"captcha_normal_provider"`
	CaptchaEscalationProvider string          `json:"captcha_escalation_provider"`
	CaptchaFailureThreshold   int             `json:"captcha_failure_threshold"`
	CaptchaRiskWindowSeconds  int             `json:"captcha_risk_window_seconds"`
	CapSiteKey                string          `json:"cap_site_key"`
	CapAPIEndpoint            string          `json:"cap_api_endpoint"`
	BGEnabled                 bool            `json:"bg_enabled"`
	BGURL                     string          `json:"bg_url"`
	BGType                    string          `json:"bg_type"`
	FaviconURL                string          `json:"favicon_url"`
	PublicMessages            []publicMessage `json:"public_messages"`
	TTLDefault                int             `json:"ttl_default_seconds"`
	TTLMax                    int             `json:"ttl_max_seconds"`
	TTLAllowNever             bool            `json:"ttl_allow_never"`
	TTLOptions                []int           `json:"ttl_options"`
	QRShowDirect              bool            `json:"qr_show_direct"`
	QRAllowUser               bool            `json:"qr_allow_user_customize"`
	QRDefaultText             string          `json:"qr_default_text"`
	QRDefaultTpl              string          `json:"qr_default_template"`
	QRLogoURL                 string          `json:"qr_logo_url"`
	QRLogoEnabled             bool            `json:"qr_logo_enabled"`
	DomainAllowlist           string          `json:"domain_allowlist"`
	DomainBlocklist           string          `json:"domain_blocklist"`
	RiskInterstitialEnabled   bool            `json:"risk_interstitial_enabled"`
	RiskInterstitialThreshold int             `json:"risk_interstitial_threshold"`
	RiskBlockThreshold        int             `json:"risk_block_threshold"`
}

type PublicHandler struct {
	linkSvc       *service.LinkService
	apiKeySvc     *service.APIKeyService
	noticeSvc     *service.NoticeService
	wordFilterSvc *service.WordFilterService
	banSvc        *service.BanService
	adminSvc      *service.AdminService
	reportSvc     *service.ReportService
	modSvc        *service.ModerationService
	safeScanner   *service.SafeScanner
	statusSvc     *service.StatusService
	statsSvc      *service.StatsService
	cfg           *config.Config
}

func NewPublicHandler(linkSvc *service.LinkService, apiKeySvc *service.APIKeyService, noticeSvc *service.NoticeService, wordFilterSvc *service.WordFilterService, banSvc *service.BanService,
	adminSvc *service.AdminService, reportSvc *service.ReportService, modSvc *service.ModerationService, safeScanner *service.SafeScanner, statusSvc *service.StatusService, cfg *config.Config) *PublicHandler {
	return &PublicHandler{
		linkSvc: linkSvc, apiKeySvc: apiKeySvc, noticeSvc: noticeSvc, wordFilterSvc: wordFilterSvc, banSvc: banSvc,
		adminSvc: adminSvc, reportSvc: reportSvc, modSvc: modSvc, safeScanner: safeScanner, statusSvc: statusSvc, cfg: cfg,
	}
}

func (h *PublicHandler) SetStatsService(statsSvc *service.StatsService) {
	h.statsSvc = statsSvc
}

func (h *PublicHandler) loadDynamicSettings() *dynamicSettings {
	ds := &dynamicSettings{}
	if h == nil || h.adminSvc == nil {
		return ds
	}
	settings, err := h.adminSvc.GetSettings(context.Background())
	if err != nil || settings.SettingsEnc == "" {
		return ds
	}
	plain, err := h.adminSvc.DecryptSettings(settings.SettingsEnc)
	if err != nil {
		return ds
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(plain), &raw); err == nil {
		ds.SettingsLoaded = true
		_, ds.QRShowDirectSet = raw["qr_show_direct"]
		_, ds.TTLAllowNeverSet = raw["ttl_allow_never"]
		_, ds.CaptchaEnabledSet = raw["captcha_enabled"]
		_, ds.BGEnabledSet = raw["bg_enabled"]
		_, ds.RiskInterstitialEnabledSet = raw["risk_interstitial_enabled"]
	}
	_ = json.Unmarshal([]byte(plain), ds)
	return ds
}

type linkPolicyInput struct {
	URL                 string
	CustomCode          string
	Password            string
	ExpiresAt           string
	TTL                 int
	QRText              string
	QRTemplate          string
	ApplyDefaultTTL     bool
	EnforceAPIKeyDomain bool
}

type linkPolicyResult struct {
	NormalizedURL string
	Host          string
	ExpiresAt     *time.Time
	Decision      service.DomainDecision
	QRText        string
	QRTemplate    string
	QRShowDirect  bool
	QRLogoURL     string
	QRLogoEnabled bool
}

type policyError struct {
	status  int
	message string
}

func (e *policyError) Error() string { return e.message }

func (h *PublicHandler) writePolicyError(c *gin.Context, err *policyError) {
	if err != nil {
		Error(c, err.status, err.message)
	}
}

func (h *PublicHandler) checkWordFilterTexts(c *gin.Context, texts ...string) *policyError {
	if h.wordFilterSvc == nil {
		return nil
	}
	for _, text := range texts {
		if text == "" {
			continue
		}
		found, level, match := h.wordFilterSvc.Check(text)
		if !found {
			continue
		}
		switch level {
		case 1:
			return &policyError{status: http.StatusBadRequest, message: "content contains prohibited words"}
		case 2:
			if h.banSvc != nil {
				_ = h.banSvc.BanIP(c.Request.Context(), c.ClientIP(), "word_medium", 1*time.Hour)
			}
			return &policyError{status: http.StatusForbidden, message: "content violates policy, IP temporarily banned"}
		case 3:
			if h.banSvc != nil {
				_ = h.banSvc.BanIP(c.Request.Context(), c.ClientIP(), "word_heavy", 24*time.Hour)
			}
			return &policyError{status: http.StatusForbidden, message: "severe violation, IP banned"}
		default:
			return &policyError{status: http.StatusBadRequest, message: "content contains prohibited words: " + match}
		}
	}
	return nil
}

type ttlPolicy struct {
	Default    int
	Max        int
	AllowNever bool
	Options    []int
}

func effectiveTTLAllowNever(ds *dynamicSettings) bool {
	return normalizeTTLPolicy(ds).AllowNever
}

func normalizeTTLPolicy(ds *dynamicSettings) ttlPolicy {
	policy := ttlPolicy{
		Default:    0,
		Max:        365 * 24 * 3600,
		AllowNever: true,
		Options:    []int{0, 3600, 86400, 604800, 2592000},
	}
	if ds != nil && ds.SettingsLoaded {
		if ds.TTLMax > 0 {
			policy.Max = ds.TTLMax
		}
		if ds.TTLDefault > 0 {
			policy.Default = ds.TTLDefault
		}
		if ds.TTLAllowNeverSet {
			policy.AllowNever = ds.TTLAllowNever
		} else {
			policy.AllowNever = ds.TTLMax == 0 && ds.TTLDefault == 0
		}
		if len(ds.TTLOptions) > 0 {
			policy.Options = ds.TTLOptions
		}
	}
	policy.Options = normalizeTTLOptions(policy.Options, policy.AllowNever, policy.Max)
	if policy.Default < 0 {
		policy.Default = 0
	}
	if policy.Default > 0 && policy.Max > 0 && policy.Default > policy.Max {
		policy.Default = policy.Max
	}
	if !policy.AllowNever && policy.Default == 0 {
		for _, opt := range policy.Options {
			if opt > 0 {
				policy.Default = opt
				break
			}
		}
	}
	if len(policy.Options) == 0 {
		if policy.AllowNever {
			policy.Options = []int{0}
		} else if policy.Default > 0 {
			policy.Options = []int{policy.Default}
		}
	}
	return policy
}

func normalizeTTLOptions(options []int, allowNever bool, maxTTL int) []int {
	seen := map[int]bool{}
	result := make([]int, 0, len(options))
	for _, opt := range options {
		if opt < 0 {
			continue
		}
		if opt == 0 && !allowNever {
			continue
		}
		if opt > 0 && maxTTL > 0 && opt > maxTTL {
			continue
		}
		if seen[opt] {
			continue
		}
		seen[opt] = true
		result = append(result, opt)
	}
	sort.Ints(result)
	return result
}

func qrShowDirectEnabled(ds *dynamicSettings) bool {
	if ds == nil || !ds.SettingsLoaded || !ds.QRShowDirectSet {
		return true
	}
	return ds.QRShowDirect
}

func normalizeQRTemplate(tpl string) string {
	switch strings.ToLower(strings.TrimSpace(tpl)) {
	case "classic", "card", "compact":
		return strings.ToLower(strings.TrimSpace(tpl))
	default:
		return "classic"
	}
}

func (h *PublicHandler) resolveQRPolicy(ds *dynamicSettings, qrText, qrTemplate string, allowUserInput bool) (string, string, *policyError) {
	if ds == nil {
		ds = &dynamicSettings{}
	}
	text := strings.TrimSpace(qrText)
	templateInput := strings.TrimSpace(qrTemplate)
	if (text != "" || templateInput != "") && !allowUserInput && !ds.QRAllowUser {
		return "", "", &policyError{status: http.StatusBadRequest, message: "qr customization is disabled"}
	}
	if text == "" {
		text = strings.TrimSpace(ds.QRDefaultText)
	}
	if len([]rune(text)) > 120 {
		return "", "", &policyError{status: http.StatusBadRequest, message: "qr text too long"}
	}
	tpl := qrTemplate
	if strings.TrimSpace(tpl) == "" {
		tpl = ds.QRDefaultTpl
	}
	tpl = normalizeQRTemplate(tpl)
	return text, tpl, nil
}

func (h *PublicHandler) parseExpiryWithPolicy(ds *dynamicSettings, expiresAt string, ttl int, applyDefault bool) (*time.Time, bool, *policyError) {
	var expAt *time.Time
	setExp := false
	now := time.Now()
	policy := normalizeTTLPolicy(ds)

	if ttl < 0 {
		return nil, false, &policyError{status: http.StatusBadRequest, message: "ttl must not be negative"}
	}
	if strings.TrimSpace(expiresAt) != "" {
		setExp = true
		if strings.EqualFold(strings.TrimSpace(expiresAt), "never") {
			if !policy.AllowNever {
				return nil, false, &policyError{status: http.StatusBadRequest, message: "permanent links are not allowed"}
			}
		} else if t, err := time.Parse(time.RFC3339, expiresAt); err == nil {
			expAt = &t
		} else if d, durErr := time.ParseDuration(expiresAt); durErr == nil {
			t := now.Add(d)
			expAt = &t
		} else {
			return nil, false, &policyError{status: http.StatusBadRequest, message: "invalid expires_at"}
		}
	} else if ttl > 0 {
		setExp = true
		t := now.Add(time.Duration(ttl) * time.Second)
		expAt = &t
	}

	if expAt != nil {
		if expAt.Before(now) {
			return nil, false, &policyError{status: http.StatusBadRequest, message: "expires_at must be in the future"}
		}
		if policy.Max > 0 && expAt.After(now.Add(time.Duration(policy.Max)*time.Second)) {
			return nil, false, &policyError{status: http.StatusBadRequest, message: "expiration exceeds maximum TTL"}
		}
	} else if !setExp && applyDefault && !policy.AllowNever {
		if policy.Default <= 0 {
			return nil, false, &policyError{status: http.StatusBadRequest, message: "default TTL is required when permanent links are disabled"}
		}
		t := now.Add(time.Duration(policy.Default) * time.Second)
		expAt = &t
		setExp = true
	}

	return expAt, setExp, nil
}

func (h *PublicHandler) evaluateDestinationPolicy(c *gin.Context, rawURL string, ds *dynamicSettings, enforceAPIKeyDomain bool) (*service.NormalizedURL, service.DomainDecision, *policyError) {
	normalized, err := service.NormalizeDestinationURL(rawURL, false)
	if err != nil {
		return nil, service.DomainDecision{}, &policyError{status: http.StatusBadRequest, message: err.Error()}
	}
	if enforceAPIKeyDomain {
		if keyAny, ok := c.Get("api_key"); ok {
			if key, ok := keyAny.(*model.APIKey); ok {
				if err := h.apiKeySvc.CheckDomainAllowed(key, normalized.Host); err != nil {
					return nil, service.DomainDecision{}, &policyError{status: http.StatusForbidden, message: err.Error()}
				}
			}
		}
	}
	if h.modSvc != nil {
		if flagged, reason := h.modSvc.CheckURL(c.Request.Context(), normalized.URL); flagged {
			return nil, service.DomainDecision{}, &policyError{status: http.StatusBadRequest, message: "URL flagged by content moderation: " + reason}
		}
	}

	var scan *service.ScanResult
	if h.safeScanner != nil {
		scan = h.safeScanner.ScanURL(normalized.URL)
	}
	if ds == nil {
		ds = &dynamicSettings{}
	}
	interstitialEnabled := ds.RiskInterstitialEnabled
	if !ds.RiskInterstitialEnabledSet {
		interstitialEnabled = ds.RiskInterstitialEnabled || (ds.RiskInterstitialThreshold == 0 && ds.RiskBlockThreshold == 0 && ds.DomainAllowlist == "" && ds.DomainBlocklist == "")
	}
	decision := service.EvaluateDomainPolicy(normalized.Host, scan, service.DomainPolicyConfig{
		Allowlist:           ds.DomainAllowlist,
		Blocklist:           ds.DomainBlocklist,
		InterstitialEnabled: interstitialEnabled,
		WarnThreshold:       ds.RiskInterstitialThreshold,
		BlockThreshold:      ds.RiskBlockThreshold,
	})
	if decision.Blocked {
		return nil, service.DomainDecision{}, &policyError{status: http.StatusBadRequest, message: "URL blocked by risk policy"}
	}
	return normalized, decision, nil
}

func (h *PublicHandler) validateCreateLinkPolicy(c *gin.Context, input linkPolicyInput) (*linkPolicyResult, *policyError) {
	ds := h.loadDynamicSettings()
	qrText, qrTemplate, qrErr := h.resolveQRPolicy(ds, input.QRText, input.QRTemplate, false)
	if qrErr != nil {
		return nil, qrErr
	}
	if err := h.checkWordFilterTexts(c, input.URL, input.CustomCode, input.Password, qrText); err != nil {
		return nil, err
	}
	normalized, decision, err := h.evaluateDestinationPolicy(c, input.URL, ds, input.EnforceAPIKeyDomain)
	if err != nil {
		return nil, err
	}
	expAt, _, err := h.parseExpiryWithPolicy(ds, input.ExpiresAt, input.TTL, input.ApplyDefaultTTL)
	if err != nil {
		return nil, err
	}
	logoEnabled := ds != nil && ds.QRLogoEnabled && strings.TrimSpace(ds.QRLogoURL) != ""
	logoURL := ""
	if logoEnabled {
		logoURL = strings.TrimSpace(ds.QRLogoURL)
	}
	return &linkPolicyResult{
		NormalizedURL: normalized.URL,
		Host:          normalized.Host,
		ExpiresAt:     expAt,
		Decision:      decision,
		QRText:        qrText,
		QRTemplate:    qrTemplate,
		QRShowDirect:  qrShowDirectEnabled(ds),
		QRLogoURL:     logoURL,
		QRLogoEnabled: logoEnabled,
	}, nil
}

func (h *PublicHandler) markRiskIfNeeded(ctx context.Context, code string, decision service.DomainDecision) {
	if decision.Score > 0 || decision.Warn {
		buf, _ := json.Marshal(decision.Reasons)
		_ = h.linkSvc.MarkRisk(ctx, code, decision.Score, decision.Level, string(buf), decision.Warn)
	}
}

func publicRequestBaseURL(c *gin.Context, trustForwarded bool) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	} else if trustForwarded && strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := c.Request.Host
	if trustForwarded {
		if forwardedHost := strings.TrimSpace(c.GetHeader("X-Forwarded-Host")); forwardedHost != "" {
			host = strings.Split(forwardedHost, ",")[0]
		}
	}
	host = sanitizeURLHost(host)
	if host == "" {
		host = "127.0.0.1"
	}
	return scheme + "://" + host
}

func sanitizeURLHost(host string) string {
	host = strings.TrimSpace(strings.Split(host, ",")[0])
	if host == "" || strings.ContainsAny(host, "/\\?#@") {
		return ""
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		if h == "" || strings.ContainsAny(h, "/\\?#@") {
			return ""
		}
		return net.JoinHostPort(h, p)
	}
	return host
}

func buildShortURL(baseURL, code string) string {
	return strings.TrimRight(baseURL, "/") + "/" + url.PathEscape(code)
}

func buildManageURL(baseURL, code, token string) string {
	return strings.TrimRight(baseURL, "/") + "/manage?code=" + url.QueryEscape(code) + "&token=" + url.QueryEscape(token)
}

// ── CreateLink ──

func (h *PublicHandler) CreateLink(c *gin.Context) {
	var req struct {
		URL          string `json:"url" form:"url" binding:"required"`
		CustomCode   string `json:"custom_code" form:"custom_code"`
		Password     string `json:"password" form:"password"`
		ExpiresAt    string `json:"expires_at" form:"expires_at"`
		TTL          int    `json:"ttl" form:"ttl"`
		IsOnce       bool   `json:"is_once" form:"is_once"`
		PrivacyAgree bool   `json:"privacy_agree" form:"privacy_agree"`
		Visibility   int    `json:"visibility" form:"visibility"`
		QRText       string `json:"qr_text" form:"qr_text"`
		QRTemplate   string `json:"qr_template" form:"qr_template"`
	}

	if err := c.ShouldBind(&req); err != nil {
		Error(c, http.StatusBadRequest, "invalid request")
		return
	}

	apiKeyIDAny, isAPIKeyRequest := c.Get("api_key_id")
	if h.cfg.Features.RequirePrivacyAgree && !isAPIKeyRequest && !req.PrivacyAgree {
		Error(c, http.StatusBadRequest, "must agree to privacy policy and disclaimer")
		return
	}
	if !h.cfg.Features.AllowCustomCode {
		req.CustomCode = ""
	}

	policy, policyErr := h.validateCreateLinkPolicy(c, linkPolicyInput{
		URL:                 req.URL,
		CustomCode:          req.CustomCode,
		Password:            req.Password,
		ExpiresAt:           req.ExpiresAt,
		TTL:                 req.TTL,
		QRText:              req.QRText,
		QRTemplate:          req.QRTemplate,
		ApplyDefaultTTL:     true,
		EnforceAPIKeyDomain: isAPIKeyRequest,
	})
	if policyErr != nil {
		h.writePolicyError(c, policyErr)
		return
	}

	var createdByAPIKeyID *uint64
	if isAPIKeyRequest {
		if id, ok := apiKeyIDAny.(uint64); ok {
			createdByAPIKeyID = &id
		}
	}
	result, err := h.linkSvc.CreateWithOptions(c.Request.Context(), service.CreateOptions{OriginalURL: policy.NormalizedURL, CustomCode: req.CustomCode, Password: req.Password, ExpiresAt: policy.ExpiresAt, IsOnce: req.IsOnce, Visibility: req.Visibility, CreatedByAPIKeyID: createdByAPIKeyID})
	if err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if policy.QRText != "" || policy.QRTemplate != "" {
		qrText, qrTemplate := policy.QRText, policy.QRTemplate
		_ = h.linkSvc.UpdateByUser(c.Request.Context(), result.Link.ShortCode, result.EditToken, service.UserUpdateOptions{QRText: &qrText, QRTemplate: &qrTemplate})
	}
	h.markRiskIfNeeded(c.Request.Context(), result.Link.ShortCode, policy.Decision)

	baseURL := publicRequestBaseURL(c, h.cfg.Server.TrustedProxy)
	shortURL := buildShortURL(baseURL, result.Link.ShortCode)
	if h.noticeSvc != nil {
		source := "网页"
		if isAPIKeyRequest {
			source = "API"
		}
		h.noticeSvc.SendLinkCreated(c.Request.Context(), result.Link.ShortCode, shortURL, source, req.Password != "", req.IsOnce)
	}

	manageURL := buildManageURL(baseURL, result.Link.ShortCode, result.EditToken)
	JSON(c, http.StatusOK, gin.H{
		"short_code":      result.Link.ShortCode,
		"short_url":       shortURL,
		"edit_token":      result.EditToken,
		"manage_url":      manageURL,
		"expires_at":      result.Link.ExpiresAt,
		"has_password":    result.Link.PasswordHash != "",
		"is_once":         result.Link.IsOnce,
		"created_at":      result.Link.CreatedAt,
		"qr_show_direct":  policy.QRShowDirect,
		"qr_text":         policy.QRText,
		"qr_template":     policy.QRTemplate,
		"qr_logo_enabled": policy.QRLogoEnabled,
		"qr_logo_url":     policy.QRLogoURL,
	})
}

// ── GetConfig ──

func (h *PublicHandler) GetConfig(c *gin.Context) {
	bgEnabled := h.cfg.Background.Enabled
	bgURL := h.cfg.Background.URL
	bgType := h.cfg.Background.Type
	if bgType == "" {
		bgType = "image"
	}
	cfEnabled := h.cfg.Cloudflare.Enabled
	cfSiteKey := h.cfg.Cloudflare.SiteKey
	captchaCfg := h.cfg.Captcha

	faviconURL := ""
	messages := []gin.H{}
	ttlPolicyCfg := normalizeTTLPolicy(nil)
	ttlDefault := ttlPolicyCfg.Default
	ttlMax := ttlPolicyCfg.Max
	ttlAllowNever := ttlPolicyCfg.AllowNever
	ttlOptions := ttlPolicyCfg.Options
	qrShowDirect := true
	qrAllowUser := false
	qrDefaultText := ""
	qrDefaultTpl := "classic"
	qrLogoURL := ""
	qrLogoEnabled := false
	if ds := h.loadDynamicSettings(); ds != nil {
		if ds.CFEnabled || ds.CFSiteKey != "" {
			cfEnabled = ds.CFEnabled
			cfSiteKey = ds.CFSiteKey
		}
		if ds.CaptchaEnabledSet || ds.CaptchaProvider != "" || ds.CapSiteKey != "" || ds.CapAPIEndpoint != "" {
			if ds.CaptchaEnabledSet {
				captchaCfg.Enabled = ds.CaptchaEnabled
			}
			if ds.CaptchaProvider != "" {
				captchaCfg.Provider = ds.CaptchaProvider
			}
			if ds.CaptchaMode != "" {
				captchaCfg.Mode = ds.CaptchaMode
			}
			if ds.CaptchaNormalProvider != "" {
				captchaCfg.NormalProvider = ds.CaptchaNormalProvider
			}
			if ds.CaptchaEscalationProvider != "" {
				captchaCfg.EscalationProvider = ds.CaptchaEscalationProvider
			}
			if ds.CaptchaFailureThreshold > 0 {
				captchaCfg.FailureThreshold = ds.CaptchaFailureThreshold
			}
			if ds.CaptchaRiskWindowSeconds > 0 {
				captchaCfg.RiskWindowSeconds = ds.CaptchaRiskWindowSeconds
			}
			if ds.CapSiteKey != "" {
				captchaCfg.Cap.SiteKey = ds.CapSiteKey
			}
			if ds.CapAPIEndpoint != "" {
				captchaCfg.Cap.APIEndpoint = ds.CapAPIEndpoint
			}
			captchaCfg.Cap.SecretKey = ""
		}
		if ds.BGURL != "" {
			if ds.BGEnabledSet {
				bgEnabled = ds.BGEnabled
			} else {
				// A configured URL should visibly take effect even if an older admin UI
				// did not persist bg_enabled=true. Clearing the URL disables it.
				bgEnabled = true
			}
			bgURL = ds.BGURL
			if strings.TrimSpace(ds.BGType) != "" {
				bgType = ds.BGType
			}
		} else if ds.BGEnabledSet && !ds.BGEnabled {
			bgEnabled = false
			bgURL = ""
		}
		faviconURL = ds.FaviconURL
		ttlPolicyCfg = normalizeTTLPolicy(ds)
		ttlDefault = ttlPolicyCfg.Default
		ttlMax = ttlPolicyCfg.Max
		ttlAllowNever = ttlPolicyCfg.AllowNever
		ttlOptions = ttlPolicyCfg.Options
		qrShowDirect = qrShowDirectEnabled(ds)
		qrAllowUser = ds.QRAllowUser
		qrDefaultText = ds.QRDefaultText
		if ds.QRDefaultTpl != "" {
			qrDefaultTpl = normalizeQRTemplate(ds.QRDefaultTpl)
		}
		qrLogoEnabled = ds.QRLogoEnabled && strings.TrimSpace(ds.QRLogoURL) != ""
		if qrLogoEnabled {
			qrLogoURL = strings.TrimSpace(ds.QRLogoURL)
		}
		for _, m := range ds.PublicMessages {
			title := strings.TrimSpace(m.Title)
			content := strings.TrimSpace(m.Content)
			if !m.Enabled || content == "" {
				continue
			}
			level := strings.TrimSpace(m.Level)
			if level == "" {
				level = "info"
			}
			messages = append(messages, gin.H{"title": title, "content": content, "level": level})
		}
	}

	JSON(c, http.StatusOK, gin.H{
		"cf_enabled":                  cfEnabled,
		"cf_site_key":                 cfSiteKey,
		"captcha_enabled":             captchaCfg.Enabled,
		"captcha_provider":            captchaCfg.Provider,
		"captcha_mode":                captchaCfg.Mode,
		"captcha_normal_provider":     captchaCfg.NormalProvider,
		"captcha_escalation_provider": captchaCfg.EscalationProvider,
		"captcha_failure_threshold":   captchaCfg.FailureThreshold,
		"captcha_risk_window_seconds": captchaCfg.RiskWindowSeconds,
		"cap_site_key":                captchaCfg.Cap.SiteKey,
		"cap_api_endpoint":            captchaCfg.Cap.APIEndpoint,
		"bg_enabled":                  bgEnabled,
		"bg_url":                      bgURL,
		"bg_type":                     bgType,
		"require_privacy":             h.cfg.Features.RequirePrivacyAgree,
		"allow_custom":                h.cfg.Features.AllowCustomCode,
		"version":                     version.Get(),
		"release_version":             version.Default,
		"favicon_url":                 faviconURL,
		"public_messages":             messages,
		"ttl_default_seconds":         ttlDefault,
		"ttl_max_seconds":             ttlMax,
		"ttl_allow_never":             ttlAllowNever,
		"ttl_options":                 ttlOptions,
		"qr_show_direct":              qrShowDirect,
		"qr_allow_user_customize":     qrAllowUser,
		"qr_default_text":             qrDefaultText,
		"qr_default_template":         qrDefaultTpl,
		"qr_logo_url":                 qrLogoURL,
		"qr_logo_enabled":             qrLogoEnabled,
	})
}

// ── PublicStatus ──

func (h *PublicHandler) PublicStatus(c *gin.Context) {
	if h.statusSvc == nil {
		Error(c, http.StatusServiceUnavailable, "status unavailable")
		return
	}
	status, err := h.statusSvc.PublicStatus(c.Request.Context(), time.Now())
	if err != nil {
		Error(c, http.StatusServiceUnavailable, "status unavailable")
		return
	}
	JSON(c, http.StatusOK, status)
}

func (h *PublicHandler) BatchCreateLinks(c *gin.Context) {
	var req struct {
		Items []struct {
			URL        string `json:"url"`
			CustomCode string `json:"custom_code"`
			Password   string `json:"password"`
			TTL        int    `json:"ttl"`
			ExpiresAt  string `json:"expires_at"`
			IsOnce     bool   `json:"is_once"`
			Visibility int    `json:"visibility"`
			QRText     string `json:"qr_text"`
			QRTemplate string `json:"qr_template"`
		} `json:"items"`
		Options struct {
			ContinueOnError bool `json:"continue_on_error"`
		} `json:"options"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Items) == 0 {
		Error(c, http.StatusBadRequest, "invalid request")
		return
	}
	if len(req.Items) > 50 {
		Error(c, http.StatusBadRequest, "too many items, max 50")
		return
	}
	if keyAny, ok := c.Get("api_key"); ok && len(req.Items) > 1 {
		if key, ok := keyAny.(*model.APIKey); ok {
			if err := h.apiKeySvc.CheckQuota(c.Request.Context(), key, len(req.Items)-1); err != nil {
				Error(c, http.StatusTooManyRequests, err.Error())
				return
			}
		}
	}
	baseURL := publicRequestBaseURL(c, h.cfg.Server.TrustedProxy)
	var createdByAPIKeyID *uint64
	if keyIDAny, ok := c.Get("api_key_id"); ok {
		if id, ok := keyIDAny.(uint64); ok {
			createdByAPIKeyID = &id
		}
	}
	results := []gin.H{}
	created, failed := 0, 0
	seen := map[string]bool{}
	for i, item := range req.Items {
		customCode := item.CustomCode
		if !h.cfg.Features.AllowCustomCode {
			customCode = ""
		}
		if customCode != "" {
			if seen[customCode] {
				failed++
				results = append(results, gin.H{"index": i, "ok": false, "error": "duplicate custom_code in batch"})
				if !req.Options.ContinueOnError {
					break
				}
				continue
			}
			seen[customCode] = true
		}

		policy, policyErr := h.validateCreateLinkPolicy(c, linkPolicyInput{
			URL:                 item.URL,
			CustomCode:          customCode,
			Password:            item.Password,
			ExpiresAt:           item.ExpiresAt,
			TTL:                 item.TTL,
			QRText:              item.QRText,
			QRTemplate:          item.QRTemplate,
			ApplyDefaultTTL:     true,
			EnforceAPIKeyDomain: true,
		})
		if policyErr != nil {
			failed++
			results = append(results, gin.H{"index": i, "ok": false, "error": policyErr.message})
			if !req.Options.ContinueOnError {
				break
			}
			continue
		}

		res, err := h.linkSvc.CreateWithOptions(c.Request.Context(), service.CreateOptions{OriginalURL: policy.NormalizedURL, CustomCode: customCode, Password: item.Password, ExpiresAt: policy.ExpiresAt, IsOnce: item.IsOnce, Visibility: item.Visibility, CreatedByAPIKeyID: createdByAPIKeyID})
		if err != nil {
			failed++
			results = append(results, gin.H{"index": i, "ok": false, "error": err.Error()})
			if !req.Options.ContinueOnError {
				break
			}
			continue
		}
		if policy.QRText != "" || policy.QRTemplate != "" {
			qrText, qrTemplate := policy.QRText, policy.QRTemplate
			if err := h.linkSvc.UpdateByUser(c.Request.Context(), res.Link.ShortCode, res.EditToken, service.UserUpdateOptions{QRText: &qrText, QRTemplate: &qrTemplate}); err != nil {
				failed++
				results = append(results, gin.H{"index": i, "ok": false, "error": err.Error()})
				if !req.Options.ContinueOnError {
					break
				}
				continue
			}
		}
		h.markRiskIfNeeded(c.Request.Context(), res.Link.ShortCode, policy.Decision)
		created++
		shortURL := buildShortURL(baseURL, res.Link.ShortCode)
		manageURL := buildManageURL(baseURL, res.Link.ShortCode, res.EditToken)
		results = append(results, gin.H{
			"index":           i,
			"ok":              true,
			"short_code":      res.Link.ShortCode,
			"short_url":       shortURL,
			"edit_token":      res.EditToken,
			"manage_url":      manageURL,
			"expires_at":      res.Link.ExpiresAt,
			"has_password":    res.Link.PasswordHash != "",
			"is_once":         res.Link.IsOnce,
			"qr_show_direct":  policy.QRShowDirect,
			"qr_text":         policy.QRText,
			"qr_template":     policy.QRTemplate,
			"qr_logo_enabled": policy.QRLogoEnabled,
			"qr_logo_url":     policy.QRLogoURL,
		})
	}
	if h.noticeSvc != nil && created > 0 {
		source := "API"
		h.noticeSvc.SendBatchCreated(c.Request.Context(), len(req.Items), created, failed, source)
	}
	JSON(c, http.StatusOK, gin.H{"total": len(req.Items), "created": created, "failed": failed, "results": results})
}

// ── API v1 Developer Endpoints (Scoped to authenticated API Key) ──

func currentAPIKey(c *gin.Context) (*model.APIKey, uint64, bool) {
	keyAny, ok := c.Get("api_key")
	if !ok {
		return nil, 0, false
	}
	key, ok := keyAny.(*model.APIKey)
	if !ok || key == nil {
		return nil, 0, false
	}
	return key, key.ID, true
}

func (h *PublicHandler) formatAPIv1Link(baseURL string, link *model.Link, originalURL string) gin.H {
	return gin.H{
		"short_code":       link.ShortCode,
		"short_url":        buildShortURL(baseURL, link.ShortCode),
		"url":              originalURL,
		"normalized_host":  link.NormalizedHost,
		"click_count":      link.ClickCount,
		"has_password":     link.PasswordHash != "",
		"is_once":          link.IsOnce,
		"used_at":          link.UsedAt,
		"status":           link.Status,
		"visibility":       link.Visibility,
		"expires_at":       link.ExpiresAt,
		"risk_score":       link.RiskScore,
		"risk_level":       link.RiskLevel,
		"requires_confirm": link.RequiresConfirm,
		"qr_text":          link.QRText,
		"qr_template":      link.QRTemplate,
		"created_at":       link.CreatedAt,
		"updated_at":       link.UpdatedAt,
	}
}

func (h *PublicHandler) GetAPIKeyMe(c *gin.Context) {
	key, _, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	JSON(c, http.StatusOK, gin.H{
		"id":              key.ID,
		"name":            key.Name,
		"purpose":         key.Purpose,
		"key_prefix":      key.KeyPrefix,
		"key_fingerprint": key.KeyFingerprint,
		"permissions":     h.apiKeySvc.GetPermissions(key),
		"allowed_domains": key.AllowedDomains,
		"denied_domains":  key.DeniedDomains,
		"expires_at":      key.ExpiresAt,
		"last_used_at":    key.LastUsedAt,
		"created_at":      key.CreatedAt,
		"quotas":          h.apiKeySvc.GetQuotaUsage(c.Request.Context(), key),
	})
}

func (h *PublicHandler) ListOwnLinks(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	query := c.Query("q")
	statusFilter := c.Query("status")

	links, total, err := h.linkSvc.ListByAPIKey(c.Request.Context(), keyID, query, statusFilter, page, size)
	if err != nil {
		Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	baseURL := publicRequestBaseURL(c, h.cfg.Server.TrustedProxy)
	list := make([]gin.H, 0, len(links))
	for i := range links {
		l := &links[i]
		list = append(list, h.formatAPIv1Link(baseURL, l, h.linkSvc.DecryptURL(l)))
	}
	JSON(c, http.StatusOK, gin.H{
		"list":  list,
		"total": total,
		"page":  page,
		"size":  size,
	})
}

func (h *PublicHandler) GetOwnLink(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	code := c.Param("code")
	link, targetURL, err := h.linkSvc.GetByAPIKey(c.Request.Context(), code, keyID)
	if err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}
	baseURL := publicRequestBaseURL(c, h.cfg.Server.TrustedProxy)
	JSON(c, http.StatusOK, h.formatAPIv1Link(baseURL, link, targetURL))
}

func (h *PublicHandler) UpdateOwnLink(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	code := c.Param("code")
	if _, _, err := h.linkSvc.GetByAPIKey(c.Request.Context(), code, keyID); err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}

	var req struct {
		URL           string `json:"url"`
		Password      string `json:"password"`
		ClearPassword bool   `json:"clear_password"`
		ExpiresAt     string `json:"expires_at"`
		TTL           int    `json:"ttl"`
		IsOnce        *bool  `json:"is_once"`
		Visibility    *int   `json:"visibility"`
		Status        *int   `json:"status"`
		QRText        string `json:"qr_text"`
		QRTemplate    string `json:"qr_template"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		Error(c, http.StatusBadRequest, "invalid request")
		return
	}

	ds := h.loadDynamicSettings()
	qrText, qrTemplate := "", ""
	if strings.TrimSpace(req.QRText) != "" || strings.TrimSpace(req.QRTemplate) != "" {
		var qrErr *policyError
		qrText, qrTemplate, qrErr = h.resolveQRPolicy(ds, req.QRText, req.QRTemplate, false)
		if qrErr != nil {
			h.writePolicyError(c, qrErr)
			return
		}
	}
	if policyErr := h.checkWordFilterTexts(c, req.URL, req.Password, qrText); policyErr != nil {
		h.writePolicyError(c, policyErr)
		return
	}
	expAt, setExp, policyErr := h.parseExpiryWithPolicy(ds, req.ExpiresAt, req.TTL, false)
	if policyErr != nil {
		h.writePolicyError(c, policyErr)
		return
	}

	urlToUpdate := req.URL
	decision := service.DomainDecision{Level: "safe"}
	if strings.TrimSpace(req.URL) != "" {
		normalized, evaluated, policyErr := h.evaluateDestinationPolicy(c, req.URL, ds, true)
		if policyErr != nil {
			h.writePolicyError(c, policyErr)
			return
		}
		urlToUpdate = normalized.URL
		decision = evaluated
	}

	var pw *string
	if req.Password != "" || req.ClearPassword {
		pw = &req.Password
	}
	var qr, qrTpl *string
	if strings.TrimSpace(req.QRText) != "" || strings.TrimSpace(req.QRTemplate) != "" {
		qr = &qrText
		qrTpl = &qrTemplate
	}
	updated, decryptedURL, err := h.linkSvc.UpdateByAPIKey(c.Request.Context(), code, keyID, service.UserUpdateOptions{
		URL: urlToUpdate, Password: pw, ClearPassword: req.ClearPassword,
		ExpiresAt: expAt, SetExpiresAt: setExp, IsOnce: req.IsOnce, Visibility: req.Visibility,
		QRText: qr, QRTemplate: qrTpl,
	}, req.Status)
	if err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.URL) != "" {
		h.markRiskIfNeeded(c.Request.Context(), code, decision)
		if refreshed, target, rerr := h.linkSvc.GetByAPIKey(c.Request.Context(), code, keyID); rerr == nil {
			updated = refreshed
			decryptedURL = target
		}
	}
	baseURL := publicRequestBaseURL(c, h.cfg.Server.TrustedProxy)
	JSON(c, http.StatusOK, h.formatAPIv1Link(baseURL, updated, decryptedURL))
}

func (h *PublicHandler) DeleteOwnLink(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	code := c.Param("code")
	if err := h.linkSvc.DeleteByAPIKey(c.Request.Context(), code, keyID); err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}
	JSON(c, http.StatusOK, gin.H{"message": "deleted", "short_code": code})
}

func (h *PublicHandler) BatchDeleteOwnLinks(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	var req struct {
		Codes []string `json:"codes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Codes) == 0 {
		Error(c, http.StatusBadRequest, "codes array is required")
		return
	}
	if len(req.Codes) > 50 {
		Error(c, http.StatusBadRequest, "too many codes, max 50")
		return
	}
	results := make([]gin.H, 0, len(req.Codes))
	deleted, failed := 0, 0
	for _, rawCode := range req.Codes {
		code := strings.TrimSpace(rawCode)
		if code == "" {
			failed++
			results = append(results, gin.H{"short_code": rawCode, "ok": false, "error": "empty short_code"})
			continue
		}
		if err := h.linkSvc.DeleteByAPIKey(c.Request.Context(), code, keyID); err != nil {
			failed++
			results = append(results, gin.H{"short_code": code, "ok": false, "error": err.Error()})
			continue
		}
		deleted++
		results = append(results, gin.H{"short_code": code, "ok": true})
	}
	JSON(c, http.StatusOK, gin.H{
		"total":   len(req.Codes),
		"deleted": deleted,
		"failed":  failed,
		"results": results,
	})
}

func (h *PublicHandler) GetOwnLinkStats(c *gin.Context) {
	_, keyID, ok := currentAPIKey(c)
	if !ok {
		Error(c, http.StatusUnauthorized, "api key required")
		return
	}
	if h.statsSvc == nil {
		Error(c, http.StatusServiceUnavailable, "stats service unavailable")
		return
	}
	code := c.Param("code")
	if _, _, err := h.linkSvc.GetByAPIKey(c.Request.Context(), code, keyID); err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}
	days, _ := strconv.Atoi(c.DefaultQuery("days", "7"))
	stats, err := h.statsSvc.GetLinkStatsWithDays(c.Request.Context(), code, days)
	if err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}
	JSON(c, http.StatusOK, stats)
}

func (h *PublicHandler) CheckCodeAvailable(c *gin.Context) {
	code := strings.TrimSpace(c.Param("code"))
	if !h.cfg.Features.AllowCustomCode {
		JSON(c, http.StatusOK, gin.H{"code": code, "available": false, "reason": "custom code is disabled"})
		return
	}
	available, reason := h.linkSvc.CheckCodeAvailable(c.Request.Context(), code)
	JSON(c, http.StatusOK, gin.H{"code": code, "available": available, "reason": reason})
}

func (h *PublicHandler) CheckURLPolicy(c *gin.Context) {
	var req struct {
		URL string `json:"url" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		Error(c, http.StatusBadRequest, "url is required")
		return
	}
	if h.wordFilterSvc != nil {
		if found, level, _ := h.wordFilterSvc.Check(req.URL); found {
			JSON(c, http.StatusOK, gin.H{
				"allowed": false,
				"reason":  "content contains prohibited words",
				"level":   level,
			})
			return
		}
	}
	ds := h.loadDynamicSettings()
	normalized, decision, policyErr := h.evaluateDestinationPolicy(c, req.URL, ds, true)
	if policyErr != nil {
		JSON(c, http.StatusOK, gin.H{
			"allowed": false,
			"reason":  policyErr.message,
		})
		return
	}
	reasons := decision.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	JSON(c, http.StatusOK, gin.H{
		"allowed":          true,
		"normalized_url":   normalized.URL,
		"host":             normalized.Host,
		"risk_score":       decision.Score,
		"risk_level":       decision.Level,
		"requires_confirm": decision.Warn,
		"reasons":          reasons,
	})
}

// ── User-managed links ──

func (h *PublicHandler) ManagePage(c *gin.Context) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"><meta name="robots" content="noindex"><title>管理短链 — Shortlink</title><style>
:root{color-scheme:light dark;--bg:#f6f7f9;--surface:#ffffff;--surface2:#f1f4f8;--ink:#0f172a;--muted:#64748b;--line:#e2e8f0;--accent:#2563eb;--accent-soft:rgba(37,99,235,.10);--danger:#dc2626;--danger-soft:rgba(220,38,38,.10);--ok:#059669;--shadow:0 20px 50px -20px rgba(15,23,42,.18)}
@media(prefers-color-scheme:dark){:root{--bg:#090d16;--surface:#111827;--surface2:#0b1220;--ink:#f8fafc;--muted:#94a3b8;--line:#1f2937;--accent:#60a5fa;--accent-soft:rgba(96,165,250,.14);--danger:#f87171;--danger-soft:rgba(248,113,113,.14);--ok:#34d399;--shadow:0 24px 60px -20px rgba(0,0,0,.6)}}
*{box-sizing:border-box;margin:0;padding:0}
body{font-family:Inter,ui-sans-serif,-apple-system,BlinkMacSystemFont,'Segoe UI','Noto Sans SC',sans-serif;background:var(--bg);color:var(--ink);min-height:100vh;display:grid;place-items:center;padding:24px;-webkit-font-smoothing:antialiased}
.shell{width:min(540px,100%);background:var(--surface);border:1px solid var(--line);border-radius:20px;padding:32px;box-shadow:var(--shadow)}
.top{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:22px}
.brand{display:flex;align-items:center;gap:10px;text-decoration:none;color:var(--ink);font-weight:800;font-size:15px}
.mark{width:32px;height:32px;border-radius:9px;background:var(--ink);color:var(--surface);display:grid;place-items:center;font-weight:900;font-size:14px}
.back{font-size:13px;color:var(--muted);text-decoration:none;font-weight:600}.back:hover{color:var(--ink)}
h1{font-size:22px;font-weight:800;letter-spacing:-.02em;margin-bottom:6px}
.sub{color:var(--muted);font-size:13px;line-height:1.6;margin-bottom:22px}
.grid{display:grid;grid-template-columns:1fr 1fr;gap:12px}
.fld{margin-bottom:14px}
.fld label{display:block;font-size:12px;font-weight:700;color:var(--muted);margin-bottom:6px}
.fld input,.fld select{width:100%;padding:11px 13px;border:1px solid var(--line);border-radius:11px;background:var(--surface2);color:var(--ink);font-size:14px;outline:none;transition:border-color .15s,box-shadow .15s}
.fld input:focus,.fld select:focus{border-color:var(--accent);box-shadow:0 0 0 3px var(--accent-soft);background:var(--surface)}
.short-bar{display:none;align-items:center;justify-content:space-between;gap:10px;padding:11px 14px;border-radius:12px;background:var(--accent-soft);border:1px solid transparent;margin-bottom:14px}
.short-bar.on{display:flex}
.short-bar a{color:var(--accent);font-weight:750;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:13px;text-decoration:none;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.short-bar button{border:1px solid var(--line);background:var(--surface);color:var(--ink);border-radius:8px;padding:5px 11px;font-size:12px;font-weight:700;cursor:pointer;flex-shrink:0}
.short-bar button:hover{border-color:var(--accent);color:var(--accent)}
.checks{display:flex;gap:18px;flex-wrap:wrap;margin:10px 0 18px}
.chk{display:inline-flex;align-items:center;gap:8px;font-size:13px;color:var(--muted);cursor:pointer;user-select:none}
.chk input{width:16px;height:16px;accent-color:var(--accent)}
.meta{display:none;margin-bottom:16px;padding:12px 14px;border-radius:12px;background:var(--surface2);border:1px solid var(--line);font-size:12px;color:var(--muted);line-height:1.7}
.meta.on{display:block}
.row{display:flex;gap:10px;margin-top:8px;flex-wrap:wrap}
.btn{flex:1;min-width:120px;border:1px solid transparent;border-radius:11px;padding:11px 14px;font-size:14px;font-weight:700;cursor:pointer;transition:opacity .15s,transform .15s}
.btn:hover{opacity:.92}.btn:disabled{opacity:.5;cursor:not-allowed}
.btn-primary{background:var(--accent);color:#fff}
.btn-ghost{background:var(--surface2);color:var(--ink);border-color:var(--line)}
.btn-danger{background:var(--danger-soft);color:var(--danger);border-color:transparent}
.msg{margin-top:14px;font-size:13px;font-weight:600;min-height:20px;color:var(--danger)}
.msg.ok{color:var(--ok)}
@media(max-width:520px){.shell{padding:24px 20px}.grid{grid-template-columns:1fr}}
</style></head><body><main class="shell">
<div class="top"><a class="brand" href="/"><span class="mark">S</span>Shortlink</a><a class="back" href="/">← 返回首页</a></div>
<h1>管理短链</h1>
<p class="sub">使用创建时返回的管理链接查看、编辑或删除短链。</p>
<div class="grid">
  <div class="fld"><label for="code">短码</label><input id="code" autocomplete="off"></div>
  <div class="fld"><label for="token">编辑令牌</label><input id="token" autocomplete="off"></div>
</div>
<div class="short-bar" id="shortBar"><a id="shortLink" href="#" target="_blank" rel="noopener"></a><button type="button" id="copyBtn">复制短链</button></div>
<div class="meta" id="meta"></div>
<div class="fld"><label for="url">目标链接</label><input id="url" type="url" placeholder="https://example.com"></div>
<div class="grid">
  <div class="fld"><label for="password">新访问密码（留空不修改）</label><input id="password" type="password" autocomplete="new-password"></div>
  <div class="fld"><label for="ttl">有效期更新</label><select id="ttl"><option value="">保持不变</option><option value="never">永不过期</option><option value="3600">1 小时</option><option value="86400">1 天</option><option value="604800">7 天</option><option value="2592000">30 天</option></select></div>
</div>
<div class="fld"><label for="qr_text">二维码文字</label><input id="qr_text" maxlength="120" placeholder="可选（需站点允许自定义）"></div>
<div class="checks">
  <label class="chk"><input type="checkbox" id="clear_pw"> 清除访问密码</label>
  <label class="chk"><input type="checkbox" id="is_once"> 一次性链接</label>
</div>
<div class="row">
  <button class="btn btn-ghost" type="button" id="loadBtn">加载信息</button>
  <button class="btn btn-primary" type="button" id="saveBtn">保存修改</button>
  <button class="btn btn-danger" type="button" id="delBtn">删除短链</button>
</div>
<div class="msg" id="msg"></div>
</main><script>
const $ = id => document.getElementById(id);
const q = new URLSearchParams(location.search);
$('code').value = q.get('code') || '';
$('token').value = q.get('token') || '';
async function parseJSON(r){try{return await r.json()}catch(_){return {}}}
function setMsg(text, ok){const m=$('msg');m.className='msg'+(ok?' ok':'');m.textContent=text}
async function loadInfo(){
  const code=$('code').value.trim(), token=$('token').value.trim();
  if(!code||!token){setMsg('请填写短码和编辑令牌');return}
  setMsg('');
  try{
    const r=await fetch('/api/links/'+encodeURIComponent(code)+'/manage?token='+encodeURIComponent(token));
    const d=await parseJSON(r);
    if(!r.ok){$('meta').classList.remove('on');setMsg(d.error||'加载失败');return}
    const info=d.data||{};
    $('url').value=info.url||'';
    $('qr_text').value=info.qr_text||'';
    $('is_once').checked=!!info.is_once;
    $('clear_pw').checked=false;
    const exp=info.expires_at?new Date(info.expires_at).toLocaleString():'永不过期';
    const shortUrl=location.origin+'/'+encodeURIComponent(info.short_code||code);
    $('shortLink').href=shortUrl; $('shortLink').textContent=shortUrl; $('shortBar').classList.add('on');
    $('meta').textContent='点击量：'+(info.click_count||0)+' · 状态：'+(info.status===0?'已禁用':'正常')+' · '+(info.has_password?'已设密码':'无密码')+' · '+(info.is_once?'一次性':'可重复访问')+' · 有效期：'+exp;
    $('meta').classList.add('on');
    setMsg('已加载短链信息', true);
  }catch(_){setMsg('网络错误，请重试')}
}
async function save(){
  const code=$('code').value.trim(), token=$('token').value.trim();
  if(!code||!token){setMsg('请填写短码和编辑令牌');return}
  setMsg('');
  const body={edit_token:token,url:$('url').value.trim(),password:$('password').value,clear_password:$('clear_pw').checked,is_once:$('is_once').checked};
  const ttlVal=$('ttl').value;
  if(ttlVal==='never') body.expires_at='never';
  else if(ttlVal) body.ttl=Number(ttlVal);
  const qrVal=$('qr_text').value.trim();
  if(qrVal!=='')body.qr_text=qrVal;
  try{
    const r=await fetch('/api/links/'+encodeURIComponent(code)+'/manage',{method:'PATCH',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
    const d=await parseJSON(r);
    if(!r.ok){setMsg(d.error||'保存失败');return}
    $('password').value='';$('clear_pw').checked=false;$('ttl').value='';
    setMsg('修改已保存', true);
    loadInfo();
  }catch(_){setMsg('网络错误，请重试')}
}
async function delLink(){
  const code=$('code').value.trim(), token=$('token').value.trim();
  if(!code||!token){setMsg('请填写短码和编辑令牌');return}
  if(!confirm('确认删除短链 '+code+'？此操作不可撤销。'))return;
  try{
    const r=await fetch('/api/links/'+encodeURIComponent(code)+'/manage',{method:'DELETE',headers:{'Content-Type':'application/json'},body:JSON.stringify({edit_token:token})});
    const d=await parseJSON(r);
    if(!r.ok){setMsg(d.error||'删除失败');return}
    $('meta').classList.remove('on');$('shortBar').classList.remove('on');
    setMsg('短链已删除', true);
  }catch(_){setMsg('网络错误，请重试')}
}
$('copyBtn').addEventListener('click', async ()=>{
  try{await navigator.clipboard.writeText($('shortLink').textContent);setMsg('已复制短链',true)}catch(_){setMsg('复制失败，请手动复制')}
});
$('loadBtn').addEventListener('click', loadInfo);
$('saveBtn').addEventListener('click', save);
$('delBtn').addEventListener('click', delLink);
if($('code').value && $('token').value) loadInfo();
</script></body></html>`))
}

func (h *PublicHandler) GetManagedLink(c *gin.Context) {
	code := c.Param("code")
	token := c.Query("token")
	link, url, err := h.linkSvc.GetByEditToken(c.Request.Context(), code, token)
	if err != nil {
		Error(c, http.StatusNotFound, err.Error())
		return
	}
	JSON(c, http.StatusOK, gin.H{"short_code": link.ShortCode, "url": url, "expires_at": link.ExpiresAt, "has_password": link.PasswordHash != "", "is_once": link.IsOnce, "status": link.Status, "click_count": link.ClickCount, "visibility": link.Visibility, "qr_text": link.QRText, "qr_template": link.QRTemplate})
}

func (h *PublicHandler) UpdateManagedLink(c *gin.Context) {
	code := c.Param("code")
	var req struct {
		EditToken     string `json:"edit_token"`
		URL           string `json:"url"`
		Password      string `json:"password"`
		ClearPassword bool   `json:"clear_password"`
		ExpiresAt     string `json:"expires_at"`
		TTL           int    `json:"ttl"`
		IsOnce        *bool  `json:"is_once"`
		Visibility    *int   `json:"visibility"`
		QRText        string `json:"qr_text"`
		QRTemplate    string `json:"qr_template"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		Error(c, http.StatusBadRequest, "invalid request")
		return
	}
	if strings.TrimSpace(req.EditToken) == "" {
		Error(c, http.StatusBadRequest, "edit token is required")
		return
	}
	link, _, err := h.linkSvc.GetByEditToken(c.Request.Context(), code, req.EditToken)
	if err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	ds := h.loadDynamicSettings()
	qrText, qrTemplate := "", ""
	if strings.TrimSpace(req.QRText) != "" || strings.TrimSpace(req.QRTemplate) != "" {
		var qrErr *policyError
		qrText, qrTemplate, qrErr = h.resolveQRPolicy(ds, req.QRText, req.QRTemplate, false)
		if qrErr != nil {
			h.writePolicyError(c, qrErr)
			return
		}
	}
	if policyErr := h.checkWordFilterTexts(c, req.URL, req.Password, qrText); policyErr != nil {
		h.writePolicyError(c, policyErr)
		return
	}

	expAt, setExp, policyErr := h.parseExpiryWithPolicy(ds, req.ExpiresAt, req.TTL, false)
	if policyErr != nil {
		h.writePolicyError(c, policyErr)
		return
	}

	urlToUpdate := req.URL
	decision := service.DomainDecision{Level: "safe"}
	if strings.TrimSpace(req.URL) != "" {
		normalized, evaluated, policyErr := h.evaluateDestinationPolicy(c, req.URL, ds, false)
		if policyErr != nil {
			h.writePolicyError(c, policyErr)
			return
		}
		if link.CreatedByAPIKeyID != nil {
			key, err := h.apiKeySvc.GetByID(c.Request.Context(), *link.CreatedByAPIKeyID)
			if err != nil {
				Error(c, http.StatusForbidden, err.Error())
				return
			}
			if err := h.apiKeySvc.CheckDomainAllowed(key, normalized.Host); err != nil {
				Error(c, http.StatusForbidden, err.Error())
				return
			}
		}
		urlToUpdate = normalized.URL
		decision = evaluated
	}

	var pw *string
	if req.Password != "" || req.ClearPassword {
		pw = &req.Password
	}
	var qr, qrTpl *string
	if strings.TrimSpace(req.QRText) != "" || strings.TrimSpace(req.QRTemplate) != "" {
		qr = &qrText
		qrTpl = &qrTemplate
	}
	if err := h.linkSvc.UpdateByUser(c.Request.Context(), code, req.EditToken, service.UserUpdateOptions{URL: urlToUpdate, Password: pw, ClearPassword: req.ClearPassword, ExpiresAt: expAt, SetExpiresAt: setExp, IsOnce: req.IsOnce, Visibility: req.Visibility, QRText: qr, QRTemplate: qrTpl}); err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.URL) != "" {
		h.markRiskIfNeeded(c.Request.Context(), code, decision)
	}
	JSON(c, http.StatusOK, gin.H{"message": "saved"})
}

func (h *PublicHandler) DeleteManagedLink(c *gin.Context) {
	var req struct {
		EditToken string `json:"edit_token"`
	}
	_ = c.ShouldBindJSON(&req)
	if req.EditToken == "" {
		req.EditToken = c.Query("token")
	}
	if err := h.linkSvc.DeleteByUser(c.Request.Context(), c.Param("code"), req.EditToken); err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	JSON(c, http.StatusOK, gin.H{"message": "deleted"})
}

// ── Report ──

func (h *PublicHandler) SubmitReport(c *gin.Context) {
	var req struct {
		ShortCode  string `json:"short_code" binding:"required"`
		Reason     string `json:"reason" binding:"required"`
		CustomText string `json:"custom_text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		Error(c, http.StatusBadRequest, "invalid request")
		return
	}

	// Run custom text through word filter
	if req.CustomText != "" {
		if found, level, match := h.wordFilterSvc.Check(req.CustomText); found {
			h.handleWordFilter(c, level, match)
			return
		}
		if flagged, reason := h.modSvc.CheckReportText(c.Request.Context(), req.CustomText); flagged {
			Error(c, http.StatusBadRequest, "content flagged: "+reason)
			return
		}
	}

	ip := c.ClientIP()
	if err := h.reportSvc.Submit(c.Request.Context(), req.ShortCode, req.Reason, req.CustomText, ip); err != nil {
		Error(c, http.StatusBadRequest, err.Error())
		return
	}
	JSON(c, http.StatusOK, gin.H{"message": "report submitted, thank you"})
}

// ── Word filter helper ──

func (h *PublicHandler) handleWordFilter(c *gin.Context, level int, match string) {
	switch level {
	case 1:
		Error(c, http.StatusBadRequest, "content contains prohibited words")
	case 2:
		_ = h.banSvc.BanIP(c.Request.Context(), c.ClientIP(), "word_medium", 1*time.Hour)
		Error(c, http.StatusForbidden, "content violates policy, IP temporarily banned")
	case 3:
		_ = h.banSvc.BanIP(c.Request.Context(), c.ClientIP(), "word_heavy", 24*time.Hour)
		Error(c, http.StatusForbidden, "severe violation, IP banned")
	default:
		Error(c, http.StatusBadRequest, "content contains prohibited words: "+match)
	}
}
