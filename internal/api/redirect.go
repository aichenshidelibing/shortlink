package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"shortlink/internal/crypto"
	"shortlink/internal/model"
	"shortlink/internal/repository"
	"shortlink/internal/service"
	"shortlink/internal/worker"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type RedirectHandler struct {
	linkSvc     *service.LinkService
	linkRepo    *repository.LinkRepository
	clickRepo   *repository.ClickRepository
	clickWorker *worker.ClickWorker
	strong      *crypto.StrongCrypto
	statsSvc    *service.StatsService
}

func NewRedirectHandler(linkSvc *service.LinkService, linkRepo *repository.LinkRepository, clickRepo *repository.ClickRepository, clickWorker *worker.ClickWorker, strong *crypto.StrongCrypto, statsSvc *service.StatsService) *RedirectHandler {
	return &RedirectHandler{linkSvc: linkSvc, linkRepo: linkRepo, clickRepo: clickRepo, clickWorker: clickWorker, strong: strong, statsSvc: statsSvc}
}

func (h *RedirectHandler) Redirect(c *gin.Context) {
	code := c.Param("code")
	if code == "" {
		c.Data(http.StatusNotFound, "text/html; charset=utf-8", errorPage(http.StatusNotFound, "短链不存在", "这个短链可能已经过期、被删除，或输入有误。", "请检查地址是否完整，也可以返回首页重新生成一个新的短链。"))
		return
	}

	targetURL, link, err := h.linkSvc.Resolve(c.Request.Context(), code)
	if err != nil {
		if strings.Contains(err.Error(), "already used") {
			c.Data(http.StatusGone, "text/html; charset=utf-8", errorPage(http.StatusGone, "一次性链接已失效", "这个链接已经被访问过并自动销毁。", "一次性短链仅允许成功访问一次，请联系链接创建者重新生成。"))
			return
		}
		if strings.Contains(err.Error(), "expired") {
			c.Data(http.StatusGone, "text/html; charset=utf-8", errorPage(http.StatusGone, "短链已过期", "这个短链已超过设定的有效期。", "请联系链接创建者获取新链接，或返回首页重新创建。"))
			return
		}
		c.Data(http.StatusNotFound, "text/html; charset=utf-8", errorPage(http.StatusNotFound, "短链不存在", "这个短链可能已经过期、被删除，或输入有误。", "请检查地址是否完整，也可以返回首页重新生成一个新的短链。"))
		return
	}

	if link != nil && link.PasswordHash != "" {
		if !h.hasPasswordAccess(c, code, link) {
			c.Data(http.StatusOK, "text/html; charset=utf-8", passwordPage(code, false))
			return
		}
	}

	if link != nil && link.RequiresConfirm && c.Query("confirm") != "1" {
		c.Data(http.StatusOK, "text/html; charset=utf-8", confirmPage(code, targetURL, link.RiskReasons))
		return
	}

	// One-shot links are consumed AFTER any password gate has been passed —
	// otherwise merely rendering the password entry page (which also hits
	// this handler) would burn the link, so the user's first correct
	// password attempt would then find nothing to redirect to.
	if link != nil && link.IsOnce {
		marked, err := h.linkSvc.ConsumeOnce(c.Request.Context(), code)
		if err != nil || !marked {
			c.Data(http.StatusGone, "text/html; charset=utf-8", errorPage(http.StatusGone, "一次性链接已失效", "这个链接已经被访问过并自动销毁。", "一次性短链仅允许成功访问一次，请联系链接创建者重新生成。"))
			return
		}
	}

	go h.recordClickAsync(link, c.ClientIP(), c.GetHeader("Referer"), c.GetHeader("User-Agent"))

	c.Redirect(http.StatusFound, targetURL)
}

func (h *RedirectHandler) SubmitPassword(c *gin.Context) {
	code := c.Param("code")
	if code == "" {
		c.Data(http.StatusNotFound, "text/html; charset=utf-8", errorPage(http.StatusNotFound, "短链不存在", "这个短链可能已经过期、被删除，或输入有误。", "请检查地址是否完整，也可以返回首页重新生成一个新的短链。"))
		return
	}
	_, link, err := h.linkSvc.Resolve(c.Request.Context(), code)
	if err != nil || link == nil {
		if err != nil && strings.Contains(err.Error(), "already used") {
			c.Data(http.StatusGone, "text/html; charset=utf-8", errorPage(http.StatusGone, "一次性链接已失效", "这个链接已经被访问过并自动销毁。", "一次性短链仅允许成功访问一次，请联系链接创建者重新生成。"))
			return
		}
		c.Data(http.StatusNotFound, "text/html; charset=utf-8", errorPage(http.StatusNotFound, "短链不存在或已失效", "这个短链可能已经过期、被删除，或输入有误。", "请检查地址是否完整，也可以返回首页重新生成一个新的短链。"))
		return
	}
	if link.PasswordHash == "" {
		c.Redirect(http.StatusSeeOther, "/"+url.PathEscape(code))
		return
	}
	password := c.PostForm("password")
	if !h.linkSvc.VerifyPassword(link, password) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", passwordPage(code, true))
		return
	}
	h.setPasswordAccess(c, code, link)
	c.Redirect(http.StatusSeeOther, "/"+url.PathEscape(code))
}

func passwordCookieName(code string) string {
	return "sl_pw_" + hashShort(code)[:16]
}

func passwordCookieValue(code string, link *model.Link) string {
	return hashShort(code + ":" + link.PasswordHash)
}

func (h *RedirectHandler) hasPasswordAccess(c *gin.Context, code string, link *model.Link) bool {
	cookie, err := c.Cookie(passwordCookieName(code))
	return err == nil && cookie == passwordCookieValue(code, link)
}

func (h *RedirectHandler) setPasswordAccess(c *gin.Context, code string, link *model.Link) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     passwordCookieName(code),
		Value:    passwordCookieValue(code, link),
		Path:     "/" + url.PathEscape(code),
		MaxAge:   10 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https"),
	})
}

const sharedGateCSS = `:root{color-scheme:light dark;--bg:#f6f7f9;--card:#ffffff;--surface2:#f1f4f8;--text:#0f172a;--muted:#64748b;--line:#e2e8f0;--accent:#2563eb;--warn:#d97706;--danger:#dc2626;--shadow:0 20px 50px -20px rgba(15,23,42,.18)}@media(prefers-color-scheme:dark){:root{--bg:#090d16;--card:#111827;--surface2:#0b1220;--text:#f8fafc;--muted:#94a3b8;--line:#1f2937;--accent:#60a5fa;--warn:#fbbf24;--danger:#f87171;--shadow:0 24px 60px -20px rgba(0,0,0,.6)}}*{box-sizing:border-box;margin:0;padding:0}body{min-height:100vh;display:grid;place-items:center;padding:24px;font-family:Inter,ui-sans-serif,-apple-system,BlinkMacSystemFont,'Segoe UI','Noto Sans SC',sans-serif;color:var(--text);background:var(--bg);-webkit-font-smoothing:antialiased}.card{width:min(520px,100%);border:1px solid var(--line);border-radius:20px;background:var(--card);box-shadow:var(--shadow);padding:34px}.top{display:flex;align-items:center;justify-content:space-between;margin-bottom:22px}.brand{display:inline-flex;align-items:center;gap:9px;font-weight:800;font-size:14px;color:var(--text);text-decoration:none}.mark{width:28px;height:28px;border-radius:8px;background:var(--text);color:var(--card);display:grid;place-items:center;font-weight:900;font-size:13px}.pill{display:inline-flex;align-items:center;padding:5px 11px;border-radius:999px;font-weight:700;font-size:12px}.pill.danger{background:rgba(220,38,38,.12);color:var(--danger)}.pill.warn{background:rgba(217,119,6,.12);color:var(--warn)}.pill.accent{background:rgba(37,99,235,.12);color:var(--accent)}h1{font-size:26px;font-weight:800;letter-spacing:-.025em;margin-bottom:10px}p{color:var(--muted);font-size:14px;line-height:1.7}.box{margin:18px 0;padding:14px 16px;border-radius:12px;background:var(--surface2);border:1px solid var(--line);font-size:13px;line-height:1.7;word-break:break-all}.host{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:700;color:var(--text);font-size:14px}.actions{display:flex;gap:10px;flex-wrap:wrap;margin-top:22px}.btn{flex:1;min-width:140px;text-align:center;text-decoration:none;border-radius:11px;padding:12px 16px;font-size:14px;font-weight:700;border:1px solid transparent;cursor:pointer}.primary{color:#fff;background:var(--accent)}.go{color:#fff;background:var(--warn)}.ghost{color:var(--text);background:var(--surface2);border-color:var(--line)}.foot{margin-top:20px;font-size:12px;color:var(--muted)}input{width:100%;padding:12px 14px;border-radius:11px;border:1px solid var(--line);background:var(--surface2);color:var(--text);font-size:14px;outline:none;margin:16px 0 12px}input:focus{border-color:var(--accent);box-shadow:0 0 0 3px rgba(37,99,235,.15)}.err{color:var(--danger);font-weight:600}`

func errorPage(status int, title, message, detail string) []byte {
	statusText := http.StatusText(status)
	if statusText == "" {
		statusText = "Error"
	}
	codeBadge := strconv.Itoa(status) + " · " + statusText
	return []byte(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"><meta name="robots" content="noindex"><title>` + html.EscapeString(title) + ` - Shortlink</title><style>` + sharedGateCSS + `</style></head><body><main class="card"><div class="top"><a class="brand" href="/"><span class="mark">S</span>Shortlink</a><span class="pill danger">` + html.EscapeString(codeBadge) + `</span></div><h1>` + html.EscapeString(title) + `</h1><p>` + html.EscapeString(message) + `</p><div class="box">` + html.EscapeString(detail) + `</div><div class="actions"><a class="btn primary" href="/">返回首页</a><a class="btn ghost" href="/help">查看帮助</a></div><div class="foot">Shortlink 已拦截此无效访问，未泄露任何目标地址。</div></main></body></html>`)
}

func formatRiskReasons(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "目标链接触发了安全确认策略"
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err == nil && len(list) > 0 {
		return strings.Join(list, " · ")
	}
	return raw
}

func confirmPage(code, rawURL, reasons string) []byte {
	host := rawURL
	if u, err := url.Parse(rawURL); err == nil && u != nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	cont := "/" + url.PathEscape(code) + "?confirm=1"
	reasonText := formatRiskReasons(reasons)
	return []byte(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"><meta name="robots" content="noindex"><title>即将离开本站 - Shortlink</title><style>` + sharedGateCSS + `</style></head><body><main class="card"><div class="top"><a class="brand" href="/"><span class="mark">S</span>Shortlink</a><span class="pill warn">安全确认</span></div><h1>即将访问外部链接</h1><p>这个短链指向外部站点，请确认目标域名可信后再继续访问。</p><div class="box host">` + html.EscapeString(host) + `</div><p style="font-size:13px">提示原因：` + html.EscapeString(reasonText) + `</p><div class="actions"><a class="btn ghost" href="/">返回首页</a><a class="btn go" href="` + html.EscapeString(cont) + `">确认并继续</a></div></main></body></html>`)
}

func passwordPage(code string, hasError bool) []byte {
	title := "此链接受密码保护"
	message := "请输入访问密码以解锁跳转。"
	badge := "需要密码"
	badgeClass := "accent"
	msgClass := ""
	if hasError {
		title = "密码不正确"
		message = "请检查密码后重新尝试。"
		badge = "验证失败"
		badgeClass = "danger"
		msgClass = "err"
	}
	return []byte(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"><meta name="robots" content="noindex"><title>需要密码 - Shortlink</title><style>` + sharedGateCSS + `</style></head><body><main class="card"><div class="top"><a class="brand" href="/"><span class="mark">S</span>Shortlink</a><span class="pill ` + badgeClass + `">` + badge + `</span></div><h1>` + html.EscapeString(title) + `</h1><p class="` + msgClass + `">` + html.EscapeString(message) + `</p><form method="post" action="/` + html.EscapeString(url.PathEscape(code)) + `"><input type="password" name="password" placeholder="输入访问密码" autocomplete="current-password" autofocus required><div class="actions" style="margin-top:6px"><button class="btn primary" type="submit">解锁并访问</button><a class="btn ghost" href="/">返回首页</a></div></form></main></body></html>`)
}

func hashShort(v string) string {
	if v == "" {
		return ""
	}
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

func parseUA(ua string) (device, browser, osName string, isBot bool) {
	l := strings.ToLower(ua)
	device = "desktop"
	browser = "other"
	osName = "other"
	if strings.Contains(l, "bot") || strings.Contains(l, "spider") || strings.Contains(l, "crawl") {
		isBot = true
		device = "bot"
	}
	if !isBot {
		if strings.Contains(l, "ipad") || strings.Contains(l, "tablet") {
			device = "tablet"
		} else if strings.Contains(l, "mobile") || strings.Contains(l, "iphone") || strings.Contains(l, "android") {
			device = "mobile"
		}
	}
	if strings.Contains(l, "edg/") || strings.Contains(l, "edga/") || strings.Contains(l, "edgios/") || strings.Contains(l, "edge/") {
		browser = "edge"
	} else if strings.Contains(l, "firefox") || strings.Contains(l, "fxios") {
		browser = "firefox"
	} else if strings.Contains(l, "chrome") || strings.Contains(l, "crios") {
		browser = "chrome"
	} else if strings.Contains(l, "safari") {
		browser = "safari"
	}
	if strings.Contains(l, "iphone") || strings.Contains(l, "ipad") || strings.Contains(l, "ipod") || strings.Contains(l, "cpu os") {
		osName = "ios"
	} else if strings.Contains(l, "android") {
		osName = "android"
	} else if strings.Contains(l, "windows") {
		osName = "windows"
	} else if strings.Contains(l, "mac os") || strings.Contains(l, "macintosh") {
		osName = "macos"
	} else if strings.Contains(l, "linux") {
		osName = "linux"
	}
	return
}

func (h *RedirectHandler) recordClickAsync(link *model.Link, ip, referer, userAgent string) {
	ctx := context.Background()
	if link == nil {
		return
	}
	ipEnc, nonce, _ := h.strong.Encrypt([]byte(ip))

	geo, _ := h.statsSvc.RecordClick(ctx, link.ID, ip)
	country := ""
	region := ""
	if geo != nil {
		country = geo.Country
		region = geo.Region
	}

	now := time.Now()
	refHost := ""
	if u, err := url.Parse(referer); err == nil && u != nil {
		refHost = u.Hostname()
	}
	device, browser, osName, isBot := parseUA(userAgent)
	click := &model.Click{
		LinkID: link.ID, Country: country, Region: region, IPEnc: ipEnc, IPNonce: nonce,
		RefererHost: refHost, UserAgentHash: hashShort(userAgent), VisitorHash: hashShort(ip + now.Format("2006-01-02") + link.ShortCode),
		Browser: browser, OS: osName, Device: device, IsBot: isBot, Hour: now.Hour(), EventType: "click", ClickedAt: now,
	}
	h.clickWorker.Submit(click)
	if err := h.linkRepo.IncrementClick(ctx, link.ShortCode); err != nil {
		// click count is best-effort; log and continue
		_ = err
	}
}
