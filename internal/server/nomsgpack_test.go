//go:build nomsgpack

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoMsgpackLoginFormats(t *testing.T) {
	app := limitsInitializedApp(t)
	// The same valid credentials as a MessagePack map, without importing its codec.
	const packed = "\x82\xa8Username\xa5admin\xa2Pw\xadpassword-1234"
	for _, tc := range []struct {
		path, contentType, body string
		want                    int
	}{
		{"/Users/AuthenticateByName", "application/json", `{"Username":"admin","Pw":"password-1234"}`, http.StatusOK},
		{"/emby/Users/AuthenticateByName", "application/x-www-form-urlencoded", "Username=admin&Pw=password-1234", http.StatusOK},
		{"/Users/AuthenticateByName", "application/msgpack", packed, http.StatusUnauthorized},
		{"/emby/Users/AuthenticateByName", "application/x-msgpack", packed, http.StatusUnauthorized},
	} {
		t.Run(tc.contentType, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			app.Handler().ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
			token, _ := decodeLimitsBody(t, w)["AccessToken"].(string)
			if (token != "") != (tc.want == http.StatusOK) {
				t.Fatalf("unexpected access token presence for status %d", w.Code)
			}
		})
	}
}
