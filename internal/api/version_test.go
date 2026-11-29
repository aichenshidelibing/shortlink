package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"shortlink/internal/config"
	"shortlink/internal/version"

	"github.com/gin-gonic/gin"
)

func TestVersionEndpointsExposeReleaseDespiteDisplayOverride(t *testing.T) {
	version.Set("custom-display")
	t.Cleanup(func() { version.Set("") })
	public := &PublicHandler{cfg: &config.Config{}}
	admin := &AdminHandler{}
	for name, handler := range map[string]gin.HandlerFunc{
		"public config": public.GetConfig,
		"admin version": admin.GetVersion,
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			handler(ctx)
			var result struct {
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Data["release_version"] != "1.5" || result.Data["version"] != "custom-display" {
				t.Fatalf("unexpected release/display versions: %v", result.Data)
			}
		})
	}
}
