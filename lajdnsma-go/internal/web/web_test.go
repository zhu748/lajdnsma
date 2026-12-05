package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func testFS() http.FileSystem {
	return http.FS(fstest.MapFS{
		"index.html":            &fstest.MapFile{Data: []byte("<html>dashboard</html>")},
		"assets/app.js":         &fstest.MapFile{Data: []byte("console.log(1)")},
		"assets/login-art.webp": &fstest.MapFile{Data: []byte{0x1, 0x2}},
	})
}

func TestHealthAndHeaders(t *testing.T) {
	h := New(Routes{}, Options{StaticDir: testFS()})
	req := httptest.NewRequest("GET", "http://x/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("health: %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Server") != "cloudflare" {
		t.Fatalf("server header = %q", rec.Header().Get("Server"))
	}
}

func TestStaticAndDashboard(t *testing.T) {
	h := New(Routes{}, Options{StaticDir: testFS()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://x/assets/app.js", nil))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "console.log(1)" {
		t.Fatalf("asset: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://x/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "dashboard") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("dashboard: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("HEAD", "http://x/", nil))
	if rec.Code != 200 {
		t.Fatalf("HEAD dashboard: %d", rec.Code)
	}
}

func TestCustomDashboardPath(t *testing.T) {
	h := New(Routes{}, Options{StaticDir: testFS(), DashboardURL: "panel"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://x/panel", nil))
	if rec.Code != 200 {
		t.Fatalf("custom dashboard: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://x/", nil))
	if rec.Code != 404 {
		t.Fatalf("root with custom dashboard should 404, got %d", rec.Code)
	}
}

type panicHandler struct{ wrote bool }

func (p panicHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.wrote {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("partial"))
	}
	panic("boom")
}

func TestBodySizeLimit(t *testing.T) {
	h := New(Routes{AIStudioChat: func(w http.ResponseWriter, r *http.Request) {
		if _, ok := ReadBody(w, r); !ok {
			return
		}
		w.WriteHeader(200)
	}}, Options{StaticDir: testFS()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "http://x/aistudio/chat/completions", strings.NewReader(strings.Repeat("a", 1024))))
	if rec.Code != 200 {
		t.Fatalf("small body: %d", rec.Code)
	}

	small := New(Routes{AIStudioChat: func(w http.ResponseWriter, r *http.Request) {
		if _, ok := ReadBody(w, r); !ok {
			return
		}
		w.WriteHeader(200)
	}}, Options{StaticDir: testFS()})
	_ = small
	// Content-Length 预检查
	req := httptest.NewRequest("POST", "http://x/aistudio/chat/completions", strings.NewReader("{}"))
	req.ContentLength = MaxRequestBodyBytes + 1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 413 || !strings.Contains(rec.Body.String(), "Request body too large.") {
		t.Fatalf("oversized: %d %q", rec.Code, rec.Body.String())
	}
}

func TestRecovery(t *testing.T) {
	h := New(Routes{AIStudioChat: panicHandler{}.ServeHTTP}, Options{StaticDir: testFS()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "http://x/aistudio/chat/completions", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "Internal Server Error. Please retry later.") {
		t.Fatalf("recovery: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCORS(t *testing.T) {
	h := New(Routes{}, Options{StaticDir: testFS(), AllowedOrigins: []string{"https://a.example"}})
	req := httptest.NewRequest("OPTIONS", "http://x/v1/models", nil)
	req.Header.Set("Origin", "https://a.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Origin") != "https://a.example" {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	req = httptest.NewRequest("GET", "http://x/health", nil)
	req.Header.Set("Origin", "https://b.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed origin should not get ACAO: %v", rec.Header())
	}
}
