package middleware

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

const adminMuxTestSuffix = "active12"
const adminMuxTestHost = "shortlink.example"

func newAdminMuxTestFixture(t *testing.T) *AdminMux {
	t.Helper()
	gin.SetMode(gin.TestMode)
	public := gin.New()
	public.NoRoute(func(c *gin.Context) {
		c.Header("X-Test-Engine", "public")
		c.String(http.StatusOK, "public:%s", c.Request.URL.Path)
	})
	admin := gin.New()
	group := admin.Group(AdminInternalPrefix)
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("admin-static-index"), 0o600); err != nil {
		t.Fatal(err)
	}
	group.StaticFile("/", filepath.Join(staticDir, "index.html"))
	group.Static("/dashboard", staticDir)
	group.GET("/api/version", func(c *gin.Context) {
		c.String(http.StatusOK, "admin-version")
	})
	group.GET("/api/files/:name", func(c *gin.Context) {
		c.String(http.StatusOK, "admin-file:%s", c.Param("name"))
	})
	group.POST("/api/login", func(c *gin.Context) {
		c.String(http.StatusOK, "admin-post")
	})
	group.GET("/api/header", func(c *gin.Context) {
		c.String(http.StatusOK, "prefix:%s", c.GetHeader("X-Forwarded-Prefix"))
	})
	group.GET("/test-redirect", func(c *gin.Context) {
		c.Header("Location", c.GetHeader("X-Test-Location"))
		c.Status(http.StatusFound)
	})
	return NewAdminMux(public, admin, adminMuxTestSuffix)
}

func newAdminMuxTestRequest(method, target string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	request.Host = adminMuxTestHost
	return request
}

func TestAdminMuxCanonicalRedirectsUseExternalSuffix(t *testing.T) {
	mux := newAdminMuxTestFixture(t)
	for _, test := range []struct {
		name, method, target, location, body string
		status                               int
	}{
		{"root GET", http.MethodGet, "/active12", "/active12/", "admin-static-index", http.StatusMovedPermanently},
		{"root HEAD", http.MethodHead, "/active12", "/active12/", "", http.StatusTemporaryRedirect},
		{"API removes slash", http.MethodGet, "/active12/api/version/", "/active12/api/version", "admin-version", http.StatusMovedPermanently},
		{"POST preserves method", http.MethodPost, "/active12/api/login/", "/active12/api/login", "admin-post", http.StatusTemporaryRedirect},
		{"dashboard adds slash", http.MethodGet, "/active12/dashboard", "/active12/dashboard/", "admin-static-index", http.StatusMovedPermanently},
		{"query retained", http.MethodGet, "/active12?next=%2Fhelp%3Fa%3D1&empty=", "/active12/?next=%2Fhelp%3Fa%3D1&empty=", "admin-static-index", http.StatusMovedPermanently},
		{"escaped path retained", http.MethodGet, "/active12/api/files/a%20b/?next=%2Fhelp&x=1", "/active12/api/files/a%20b?next=%2Fhelp&x=1", "admin-file:a b", http.StatusMovedPermanently},
		{"escaped suffix retained", http.MethodGet, "/%61ctive12/api/files/a%20b/?next=%2Fhelp&x=1", "/active12/api/files/a%20b?next=%2Fhelp&x=1", "admin-file:a b", http.StatusMovedPermanently},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := newAdminMuxTestRequest(test.method, test.target)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.status, response.Body.String())
			}
			if got := response.Header().Get("Location"); got != test.location {
				t.Fatalf("Location = %q, want %q", got, test.location)
			}
			follow := httptest.NewRecorder()
			mux.ServeHTTP(follow, newAdminMuxTestRequest(test.method, response.Header().Get("Location")))
			if follow.Code != http.StatusOK || follow.Body.String() != test.body {
				t.Fatalf("follow: status = %d, body = %q; want 200, %q", follow.Code, follow.Body.String(), test.body)
			}
		})
	}
}

func TestAdminMuxLocationRewriteScope(t *testing.T) {
	mux := newAdminMuxTestFixture(t)
	for _, test := range []struct {
		name, location, want string
	}{
		{"internal root", "/__admin", "/active12"},
		{"internal query and fragment", "/__admin/api/version?next=%2Fhelp#details", "/active12/api/version?next=%2Fhelp#details"},
		{"internal escaped path", "/__admin/api/files/a%2Fb?x=%2F", "/active12/api/files/a%2Fb?x=%2F"},
		{"same host HTTPS", "https://shortlink.example/__admin/api/version?x=1", "https://shortlink.example/active12/api/version?x=1"},
		{"same host HTTP", "http://shortlink.example/__admin/", "http://shortlink.example/active12/"},
		{"external HTTPS preserved", "https://other.example/__admin/api/version", "https://other.example/__admin/api/version"},
		{"host prefix is external", "https://shortlink.example.evil.test/__admin/", "https://shortlink.example.evil.test/__admin/"},
		{"external scheme relative preserved", "//other.example/__admin/", "//other.example/__admin/"},
		{"non HTTP scheme preserved", "ftp://shortlink.example/__admin/", "ftp://shortlink.example/__admin/"},
		{"prefix boundary preserved", "/__administrator/path", "/__administrator/path"},
		{"public path preserved", "/help?path=/__admin/", "/help?path=/__admin/"},
		{"relative path preserved", "next?x=1", "next?x=1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := newAdminMuxTestRequest(http.MethodGet, "/active12/test-redirect")
			request.Header.Set("X-Test-Location", test.location)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if response.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", response.Code)
			}
			if got := response.Header().Get("Location"); got != test.want {
				t.Fatalf("Location = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAdminMuxRotationAndRouteBoundaries(t *testing.T) {
	mux := newAdminMuxTestFixture(t)
	assertBody := func(target, want string) {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, newAdminMuxTestRequest(http.MethodGet, target))
		if response.Code != http.StatusOK || response.Body.String() != want {
			t.Fatalf("GET %s: status = %d, body = %q; want 200, %q", target, response.Code, response.Body.String(), want)
		}
	}
	assertBody("/active12/api/version", "admin-version")
	assertBody("/active12extra/api/version", "public:/active12extra/api/version")
	mux.SetSuffix("rotated34")
	assertBody("/rotated34/api/version", "admin-version")
	assertBody("/active12/api/version", "public:/active12/api/version")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, newAdminMuxTestRequest(http.MethodGet, "/rotated34"))
	if got := response.Header().Get("Location"); got != "/rotated34/" {
		t.Fatalf("rotated Location = %q", got)
	}
	for _, target := range []string{"/__admin", "/__admin/", "/__admin/api/version"} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, newAdminMuxTestRequest(http.MethodGet, target))
		if response.Code != http.StatusNotFound || response.Header().Get("X-Test-Engine") != "" {
			t.Fatalf("internal alias %s was not blocked directly: %d", target, response.Code)
		}
	}
	mux.SetSuffix("")
	assertBody("/rotated34/api/version", "public:/rotated34/api/version")
}

func TestAdminMuxClearsForwardedPrefixOnCloneAndPreservesRequest(t *testing.T) {
	mux := newAdminMuxTestFixture(t)
	for _, target := range []string{"/active12/api/header", "/active12/api/files/a%20b/?next=%2Fhelp", "/%61ctive12/api/files/a%20b/?next=%2Fhelp"} {
		t.Run(target, func(t *testing.T) {
			request := newAdminMuxTestRequest(http.MethodGet, target)
			request.Header.Set("X-Forwarded-Prefix", "/untrusted-prefix")
			beforeURL, beforeURI := *request.URL, request.RequestURI
			beforeHeader := request.Header.Clone()
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if !reflect.DeepEqual(beforeURL, *request.URL) || beforeURI != request.RequestURI || !reflect.DeepEqual(beforeHeader, request.Header) {
				t.Fatalf("original request was mutated: URL=%s RawPath=%q Header=%v", request.URL, request.URL.RawPath, request.Header)
			}
			if strings.HasSuffix(target, "/api/header") {
				if response.Code != http.StatusOK || response.Body.String() != "prefix:" {
					t.Fatalf("forwarded prefix reached admin handler: status=%d body=%q", response.Code, response.Body.String())
				}
			} else if got := response.Header().Get("Location"); got != "/active12/api/files/a%20b?next=%2Fhelp" {
				t.Fatalf("untrusted prefix affected redirect: %q", got)
			}
		})
	}
}
