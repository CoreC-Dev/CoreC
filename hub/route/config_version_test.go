package route

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConfigIfMatch(t *testing.T) {
	old := ReloadFunc
	defer func() { ReloadFunc = old }()
	ReloadFunc = func(_, _, _ string, condition IfMatch) (string, error) {
		if !condition.Matches(`"base"`) {
			return "", ErrConfigChanged
		}
		return `"next"`, nil
	}
	for _, tc := range []struct {
		values []string
		status int
	}{
		{nil, 204}, {[]string{`"base"`}, 204}, {[]string{`"other", "base"`}, 204}, {[]string{`"old"`, `"base"`}, 204}, {[]string{"*"}, 204},
		{[]string{`W/"base"`}, 412}, {[]string{""}, 412}, {[]string{`"old"`}, 412},
	} {
		req := httptest.NewRequest(http.MethodPut, "/configs", strings.NewReader(`{"payload":"global: {}"}`))
		for _, v := range tc.values {
			req.Header.Add("If-Match", v)
		}
		rec := httptest.NewRecorder()
		updateConfigs(rec, req)
		if rec.Code != tc.status || (rec.Code == 204 && rec.Header().Get("ETag") != `"next"`) {
			t.Errorf("If-Match %q: got %d, ETag %q", tc.values, rec.Code, rec.Header().Get("ETag"))
		}
	}
}

func TestConfigVersionCORS(t *testing.T) {
	for _, tc := range []struct {
		origins []string
		allowed bool
	}{{nil, true}, {[]string{"https://app"}, true}, {[]string{"https://other"}, false}} {
		handler := corsMiddleware(tc.origins)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		for _, method := range []string{"OPTIONS", "GET", "PUT"} {
			req := httptest.NewRequest(method, "/configs", http.NoBody)
			req.Header.Set("Origin", "https://app")
			req.Header.Set("Access-Control-Request-Headers", "if-match")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "If-Match") != tc.allowed || strings.Contains(rec.Header().Get("Access-Control-Expose-Headers"), "ETag") != tc.allowed {
				t.Errorf("%s origins %v: %v", method, tc.origins, rec.Header())
			}
		}
	}
}
