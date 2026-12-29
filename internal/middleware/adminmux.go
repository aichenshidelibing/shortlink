// Package middleware — adminmux.go
//
// AdminMux dispatches HTTP requests whose first path segment matches the
// currently-active admin suffix to a dedicated Gin engine, and everything
// else to the public engine. The active suffix is stored in an atomic.Value
// so RotateSuffix can hot-swap it without any lock or engine rebuild.
//
// Why not the previous `r.Group("/" + suffix)`? Because Gin freezes routes
// at registration time — a runtime suffix change had no effect on the
// route tree, so `RotateSuffix` (and the daily rotator goroutine) silently
// left the old URL live and the new one 404.
package middleware

import (
	"bufio"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

// AdminMux routes /{active-suffix}/... to adminEngine, everything else to
// publicEngine. It also blocks direct access to the internal admin alias
// (see AdminInternalPrefix) so operators can't reach the panel by guessing
// the alias.
type AdminMux struct {
	publicEngine http.Handler
	adminEngine  http.Handler
	active       atomic.Value // string
}

// AdminInternalPrefix is the fixed alias the admin Gin engine is mounted
// under internally. External requests never reach it directly — AdminMux
// rewrites /{suffix}/... to this prefix before handing off.
const AdminInternalPrefix = "/__admin"

// adminResponseWriter maps canonical redirects from the internal Gin router
// back to the external suffix captured for this request. Without it, Gin's
// trailing-slash redirect sends clients to the deliberately blocked alias.
type adminResponseWriter struct {
	http.ResponseWriter
	externalPrefix string
	host           string
}

func (w *adminResponseWriter) rewriteLocation() {
	location := w.Header().Get("Location")
	if location == "" {
		return
	}
	target, err := url.Parse(location)
	if err != nil || target.Opaque != "" {
		return
	}
	// Preserve redirects to other origins and non-HTTP schemes verbatim.
	if (target.Host != "" && !strings.EqualFold(target.Host, w.host)) ||
		(target.Scheme != "" && target.Scheme != "http" && target.Scheme != "https") {
		return
	}
	if target.Path == AdminInternalPrefix || strings.HasPrefix(target.Path, AdminInternalPrefix+"/") {
		rewriteAdminPath(target, AdminInternalPrefix, w.externalPrefix)
		w.Header().Set("Location", target.String())
	}
}

func (w *adminResponseWriter) WriteHeader(status int) {
	w.rewriteLocation()
	w.ResponseWriter.WriteHeader(status)
}

func (w *adminResponseWriter) Write(body []byte) (int, error) {
	w.rewriteLocation()
	return w.ResponseWriter.Write(body)
}

func (w *adminResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *adminResponseWriter) Flush() {
	w.rewriteLocation()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *adminResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *adminResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *adminResponseWriter) CloseNotify() <-chan bool {
	if notifier, ok := w.ResponseWriter.(http.CloseNotifier); ok {
		return notifier.CloseNotify()
	}
	return nil
}

// Both prefixes are single ASCII path segments. Preserve the escaped suffix
// of RawPath, including encoded slashes, even when the prefix was escaped.
func rewriteAdminPath(target *url.URL, from, to string) {
	if target.RawPath != "" {
		raw := target.EscapedPath()
		end := 0
		for decoded := 0; decoded < len(from) && end < len(raw); decoded++ {
			if raw[end] == '%' && end+3 <= len(raw) {
				end += 3
			} else {
				end++
			}
		}
		if end <= len(raw) {
			target.RawPath = to + raw[end:]
		} else {
			target.RawPath = ""
		}
	}
	target.Path = to + strings.TrimPrefix(target.Path, from)
}

func NewAdminMux(publicEngine, adminEngine http.Handler, initialSuffix string) *AdminMux {
	m := &AdminMux{
		publicEngine: publicEngine,
		adminEngine:  adminEngine,
	}
	m.SetSuffix(initialSuffix)
	return m
}

// SetSuffix atomically updates the active admin suffix. Safe to call from
// any goroutine; the next incoming request sees the new value.
func (m *AdminMux) SetSuffix(suffix string) {
	m.active.Store(suffix)
}

func (m *AdminMux) currentSuffix() string {
	if v, ok := m.active.Load().(string); ok {
		return v
	}
	return ""
}

func (m *AdminMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Deny direct hits on the internal alias so nobody can reach the panel
	// by URL-guessing after the suffix rotates.
	if r.URL.Path == AdminInternalPrefix || strings.HasPrefix(r.URL.Path, AdminInternalPrefix+"/") {
		http.NotFound(w, r)
		return
	}

	suffix := m.currentSuffix()
	if suffix != "" {
		// Match "/<suffix>" or "/<suffix>/..."
		if r.URL.Path == "/"+suffix || strings.HasPrefix(r.URL.Path, "/"+suffix+"/") {
			// Rewrite path so the admin engine (mounted at AdminInternalPrefix)
			// sees a stable prefix regardless of the current suffix.
			// Clone the request rather than mutate the caller's copy.
			r2 := r.Clone(r.Context())
			rewriteAdminPath(r2.URL, "/"+suffix, AdminInternalPrefix)
			// This application is mounted at /{suffix}; do not let an incoming
			// forwarded prefix prepend an unrecognizable path to Gin redirects.
			r2.Header.Del("X-Forwarded-Prefix")
			m.adminEngine.ServeHTTP(&adminResponseWriter{
				ResponseWriter: w, externalPrefix: "/" + suffix, host: r.Host,
			}, r2)
			return
		}
	}

	m.publicEngine.ServeHTTP(w, r)
}
