package httpx

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func gzipBytes(t *testing.T, payload string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(payload)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func deflateBytes(t *testing.T, payload string) []byte {
	t.Helper()
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate writer: %v", err)
	}
	if _, err := fw.Write([]byte(payload)); err != nil {
		t.Fatalf("flate write: %v", err)
	}
	if err := fw.Close(); err != nil {
		t.Fatalf("flate close: %v", err)
	}
	return buf.Bytes()
}

func TestNewJSONRequest(t *testing.T) {
	type payload struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	cases := []struct {
		name        string
		body        any
		headers     map[string]string
		wantBody    string
		wantHeaders map[string]string
	}{
		{
			name:     "object body keeps html characters unescaped",
			body:     payload{A: 1, B: "<x>&y"},
			wantBody: "{\"a\":1,\"b\":\"<x>&y\"}\n",
		},
		{
			name:     "nil body produces empty body",
			body:     nil,
			wantBody: "",
		},
		{
			name:     "headers are applied",
			body:     map[string]string{"k": "v"},
			headers:  map[string]string{"Content-Type": "application/json", "X-Test": "1"},
			wantBody: "{\"k\":\"v\"}\n",
			wantHeaders: map[string]string{
				"Content-Type": "application/json",
				"X-Test":       "1",
			},
		},
		{
			name:     "unicode body not escaped",
			body:     map[string]string{"msg": "中文"},
			wantBody: "{\"msg\":\"中文\"}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), ctxKey{}, "ctx-value")
			req, err := NewJSONRequest(ctx, http.MethodPost, "https://example.invalid/v1/chat", tc.body, tc.headers)
			if err != nil {
				t.Fatalf("NewJSONRequest: %v", err)
			}
			if req.Method != http.MethodPost {
				t.Fatalf("Method = %q", req.Method)
			}
			if got := req.URL.String(); got != "https://example.invalid/v1/chat" {
				t.Fatalf("URL = %q", got)
			}
			if got := req.Context().Value(ctxKey{}); got != "ctx-value" {
				t.Fatalf("context 未透传：%v", got)
			}
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if string(raw) != tc.wantBody {
				t.Fatalf("body = %q，期望 %q", string(raw), tc.wantBody)
			}
			for k, want := range tc.wantHeaders {
				if got := req.Header.Get(k); got != want {
					t.Fatalf("header %s = %q，期望 %q", k, got, want)
				}
			}
			if tc.headers == nil && req.Header.Get("Content-Type") != "" {
				t.Fatalf("未指定时不应自动设置 Content-Type，实际 %q", req.Header.Get("Content-Type"))
			}
		})
	}
}

type ctxKey struct{}

func TestNewJSONRequestUnsupportedBody(t *testing.T) {
	if _, err := NewJSONRequest(context.Background(), http.MethodPost, "https://example.invalid", make(chan int), nil); err == nil {
		t.Fatal("不可序列化的 body 应返回错误")
	}
}

func TestDoDecodesGzipAndDeflate(t *testing.T) {
	const payload = "hello 压缩 world"
	var wrapped bytes.Buffer
	zw := zlib.NewWriter(&wrapped)
	if _, err := zw.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		encoding string
		body     []byte
	}{
		{"gzip", "gzip", gzipBytes(t, payload)},
		{"raw deflate", "deflate", deflateBytes(t, payload)},
		{"zlib deflate", "deflate", wrapped.Bytes()},
		{"gzip uppercase header", "GZIP", gzipBytes(t, payload)},
		{"plain", "", []byte(payload)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			// 显式声明 Accept-Encoding，阻止 Transport 自动解压，从而覆盖 Do 内的解压分支。
			req.Header.Set("Accept-Encoding", "gzip, deflate")

			resp, err := Do(context.Background(), req, 2*time.Second)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			raw, err := ReadAll(resp)
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if string(raw) != payload {
				t.Fatalf("解压后 body = %q，期望 %q", string(raw), payload)
			}
		})
	}
}

func TestDoReturnsErrorWhenServerClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, err := Do(context.Background(), req, time.Second); err == nil {
		t.Fatal("连接失败时应返回错误")
	}
}

func TestDoIdleTimeoutCancelsStalledBody(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "first")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
		close(release)
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := Do(context.Background(), req, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, head); err != nil {
		t.Fatalf("读取首块数据失败：%v", err)
	}
	if string(head) != "first" {
		t.Fatalf("首块数据 = %q", string(head))
	}
	// 后续不再有数据，读空闲计时器应取消请求。
	if _, err := resp.Body.Read(make([]byte, 8)); !IsIdleTimeout(err) {
		t.Fatal("上游停止发送后应读到错误")
	}
	if !IdleTimedOut(resp) {
		t.Fatal("IdleTimedOut(resp) 应为 true")
	}
	_ = resp.Body.Close()
	select {
	case <-release:
	case <-time.After(2 * time.Second):
		t.Fatal("服务端未在取消后退出")
	}
}

func TestIdleTimeoutHelpers(t *testing.T) {
	if !IsIdleTimeout(ErrIdleTimeout) {
		t.Fatal("IsIdleTimeout(ErrIdleTimeout) 应为 true")
	}
	if IsIdleTimeout(io.EOF) {
		t.Fatal("IsIdleTimeout(io.EOF) 应为 false")
	}
	if IdleTimedOut(nil) {
		t.Fatal("IdleTimedOut(nil) 应为 false")
	}
	if IdleTimedOut(&http.Response{Body: io.NopCloser(strings.NewReader(""))}) {
		t.Fatal("普通 body 不应判定为空闲超时")
	}
}

func TestSSEReaderParsesEvents(t *testing.T) {
	stream := strings.Join([]string{
		": keep-alive comment",
		"event: message",
		"id: 1",
		"data: {\"a\":1,\"exact\":9007199254740993}",
		"",
		"data: {\"multi\":",
		"data: \"line\"}",
		"",
		"data: [DONE]",
		"data: {\"after\":true}",
		"",
	}, "\n")

	r := NewSSEReader(strings.NewReader(stream))

	first, err := r.Next()
	if err != nil {
		t.Fatalf("第一个事件出错：%v", err)
	}
	if got, _ := first["a"].(float64); got != 1 {
		t.Fatalf("第一个事件 a = %v，期望 1", first["a"])
	}
	if got := first["exact"]; got != json.Number("9007199254740993") {
		t.Fatalf("large SSE integer = %v (%T)", got, got)
	}

	second, err := r.Next()
	if err != nil {
		t.Fatalf("第二个事件出错：%v", err)
	}
	if got, _ := second["multi"].(string); got != "line" {
		t.Fatalf("多行 data 拼接结果 = %v，期望 \"line\"", second["multi"])
	}

	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("data: [DONE] 后应返回 io.EOF，实际 %v", err)
	}
	// [DONE] 之后的 data 不应再被解析。
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("[DONE] 后再次 Next 仍应返回 io.EOF，实际 %v", err)
	}
}

func TestSSEReaderEmptyStream(t *testing.T) {
	r := NewSSEReader(strings.NewReader(""))
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("空流应返回 io.EOF，实际 %v", err)
	}
	r2 := NewSSEReader(strings.NewReader(": only comment\nevent: ping\n\n"))
	if _, err := r2.Next(); err != io.EOF {
		t.Fatalf("只有注释/event 行时应返回 io.EOF，实际 %v", err)
	}
}

func TestSSELineNext(t *testing.T) {
	l := NewSSELine(strings.NewReader("a\nb\n\nc"))
	var got []string
	for {
		line, err := l.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		got = append(got, line)
	}
	want := []string{"a", "b", "", "c"}
	if len(got) != len(want) {
		t.Fatalf("行数 = %d，期望 %d（%q）", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 行 = %q，期望 %q", i, got[i], want[i])
		}
	}
}

func TestReadAllClosesBody(t *testing.T) {
	body := &trackingCloser{Reader: strings.NewReader("hello")}
	resp := &http.Response{Body: body}
	raw, err := ReadAll(resp)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(raw) != "hello" {
		t.Fatalf("ReadAll = %q", string(raw))
	}
	if !body.closed {
		t.Fatal("ReadAll 应关闭响应体")
	}
}

type trackingCloser struct {
	io.Reader
	closed bool
}

func (c *trackingCloser) Close() error {
	c.closed = true
	return nil
}

func TestSSEReaderHandlesLargeLine(t *testing.T) {
	// Large events must grow past the scanner's initial buffer.
	big := strings.Repeat("x", 100<<10)
	event := `{"blob":"` + big + `"}`
	r := NewSSEReader(strings.NewReader("data: " + event + "\n"))
	obj, err := r.Next()
	if err != nil {
		t.Fatalf("大行解析失败：%v", err)
	}
	if got, _ := obj["blob"].(string); len(got) != len(big) {
		t.Fatalf("blob 长度 = %d，期望 %d", len(got), len(big))
	}
}

func TestJSONRoundTripBody(t *testing.T) {
	// 验证 NewJSONRequest 生成的 body 可被标准 JSON 解码器读回。
	req, err := NewJSONRequest(context.Background(), http.MethodPost, "https://example.invalid", map[string]any{"n": 42}, nil)
	if err != nil {
		t.Fatalf("NewJSONRequest: %v", err)
	}
	var got map[string]any
	if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["n"] != float64(42) {
		t.Fatalf("n = %v", got["n"])
	}
}

func TestSSEReaderRecoversAfterMalformedEvent(t *testing.T) {
	stream := strings.Join([]string{
		"data: {invalid",
		"",
		"event: update",
		"data: {\"usage\":",
		"data: 5}",
		"",
		"data: {\"next\":true}",
		"data: [DONE]",
	}, "\n")
	reader := NewSSEReader(strings.NewReader(stream))

	obj, err := reader.Next()
	if err != nil || obj["usage"] != float64(5) {
		t.Fatalf("multiline event after malformed frame: %v, %v", obj, err)
	}
	obj, err = reader.Next()
	if err != nil || obj["next"] != true {
		t.Fatalf("unseparated event: %v, %v", obj, err)
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("end of stream: %v", err)
	}
}

func TestNewClientFollowsOnlySameOriginRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("cross-origin target should not receive the request")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/same-origin", http.StatusFound)
		case "/same-origin":
			if got := r.Header.Get("X-Goog-Api-Key"); got != "local-test-key" {
				t.Errorf("same-origin credential = %q", got)
			}
			http.Redirect(w, r, target.URL, http.StatusFound)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	t.Cleanup(origin.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Goog-Api-Key", "local-test-key")
	resp, err := DoWithClient(t.Context(), NewClient(), req, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Request.URL.Path != "/same-origin" {
		t.Fatalf("redirect was not stopped at origin: %d %s", resp.StatusCode, resp.Request.URL)
	}
}

func TestReadAllLimitCountsDecodedBytes(t *testing.T) {
	const payload = "more than eight bytes"
	compressed := gzipBytes(t, payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(compressed)
	}))
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := Do(t.Context(), req, 0)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := ReadAllLimit(resp, 8); body != nil || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("body = %q, err = %v", body, err)
	}
}

type notifyReadBody struct {
	io.ReadCloser
	started chan struct{}
}

func (b notifyReadBody) Read(buf []byte) (int, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	return b.ReadCloser.Read(buf)
}

func TestCloseUnblocksCompressedResponseRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, "first")
		_ = zw.Flush()
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := Do(ctx, req, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, len("first"))); err != nil {
		t.Fatal(err)
	}
	idle := findIdleBody(resp.Body)
	started := make(chan struct{}, 1)
	idle.rc = notifyReadBody{ReadCloser: idle.rc, started: started}
	finished := make(chan error, 1)
	go func() {
		var buf [1]byte
		_, err := resp.Body.Read(buf[:])
		finished <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("reader did not reach the stalled connection")
	}
	// The decoder may return the error that interrupted this concurrent read.
	closeErr := resp.Body.Close()
	if ctx.Err() != nil {
		t.Fatalf("close waited for the request deadline: %v", closeErr)
	}
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("read unexpectedly succeeded after close")
		}
	case <-ctx.Done():
		t.Fatal("closing the body did not unblock its reader")
	}
}
