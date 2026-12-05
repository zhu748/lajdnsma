// Package httpx 对应 app/utils/http_client.py 与 sse.py。
package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ConnectTimeout = 10 * time.Second
	ReadTimeout    = 300 * time.Second
	WriteTimeout   = 60 * time.Second
	PoolTimeout    = 10 * time.Second
)

// Default 是进程级共享客户端。
var Default = NewClient()

func NewClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   50,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: ReadTimeout,
		ForceAttemptHTTP2:     true,
		ExpectContinueTimeout: 1 * time.Second,
		WriteBufferSize:       64 << 10,
		ReadBufferSize:        64 << 10,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Transport: tr}
}

// ErrIdleTimeout 表示流式读取在 ReadTimeout 内没有收到任何数据。
var ErrIdleTimeout = errors.New("upstream read idle timeout")

type idleBody struct {
	rc       io.ReadCloser
	timer    *time.Timer
	cancel   context.CancelFunc
	timeout  time.Duration
	timedOut atomic.Bool
	once     sync.Once
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if b.timedOut.Load() {
		return n, ErrIdleTimeout
	}
	if n > 0 && err == nil {
		b.timer.Reset(b.timeout)
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.once.Do(func() {
		b.timer.Stop()
		b.cancel()
	})
	return b.rc.Close()
}

// Do 发送请求并返回响应；响应体在 idleTimeout 内无数据时自动取消。
func Do(ctx context.Context, req *http.Request, idleTimeout time.Duration) (*http.Response, error) {
	return DoWithClient(ctx, Default, req, idleTimeout)
}

// DoWithClient 应用同样的读取超时及解压逻辑，并使用调用方的连接池。
func DoWithClient(ctx context.Context, client *http.Client, req *http.Request, idleTimeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	if idleTimeout <= 0 {
		idleTimeout = ReadTimeout
	}
	ib := &idleBody{rc: resp.Body, cancel: cancel, timeout: idleTimeout}
	ib.timer = time.AfterFunc(idleTimeout, func() {
		ib.timedOut.Store(true)
		cancel()
	})
	resp.Body = ib
	// 请求显式发送了 Accept-Encoding，Transport 不会自动解压。
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "gzip":
		zr, err := gzip.NewReader(ib)
		if err == nil {
			resp.Body = &readCloser{Reader: zr, closer: ib, idle: ib}
		}
	case "deflate":
		resp.Body = &readCloser{Reader: flate.NewReader(ib), closer: ib, idle: ib}
	}
	return resp, nil
}

type readCloser struct {
	io.Reader
	closer io.Closer
	idle   *idleBody
}

func (r *readCloser) Close() error { return r.closer.Close() }

// IsIdleTimeout 判断错误链中是否包含读空闲超时。
func IsIdleTimeout(err error) bool {
	return errors.Is(err, ErrIdleTimeout)
}

// IdleTimedOut 判断响应体是否因空闲超时被取消。
func IdleTimedOut(resp *http.Response) bool {
	if resp == nil || resp.Body == nil {
		return false
	}
	ib := findIdleBody(resp.Body)
	return ib != nil && ib.timedOut.Load()
}

func findIdleBody(r io.Reader) *idleBody {
	switch v := r.(type) {
	case *idleBody:
		return v
	case *readCloser:
		return v.idle
	}
	return nil
}

// SSELine 逐行读取 SSE 流。
type SSELine struct {
	sc *bufio.Scanner
}

func NewSSELine(r io.Reader) *SSELine {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 32<<20)
	return &SSELine{sc: sc}
}

// Next 返回下一行（不含换行）；io.EOF 表示结束。
func (s *SSELine) Next() (string, error) {
	if s.sc.Scan() {
		return s.sc.Text(), nil
	}
	if err := s.sc.Err(); err != nil {
		return "", err
	}
	return "", io.EOF
}

const maxSSEEventBytes = 32 << 20

// SSEReader parses JSON SSE events. Each empty line ends an event, so an invalid
// payload cannot carry over into the next frame.
type SSEReader struct {
	lines *SSELine
	event bytes.Buffer
	done  bool
}

func NewSSEReader(r io.Reader) *SSEReader {
	return &SSEReader{lines: NewSSELine(r)}
}

func (s *SSEReader) Next() (map[string]any, error) {
	if s.done {
		return nil, io.EOF
	}
	for {
		line, err := s.lines.Next()
		if err != nil {
			s.done = true
			if errors.Is(err, io.EOF) {
				if obj := s.finishEvent(); obj != nil {
					return obj, nil
				}
			}
			return nil, err
		}
		if strings.TrimSpace(line) == "" {
			if obj := s.finishEvent(); obj != nil {
				return obj, nil
			}
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimPrefix(data, " ")
		if strings.TrimSpace(data) == "[DONE]" {
			s.done = true
			return nil, io.EOF
		}
		if s.event.Len() == 0 {
			// Some proxies omit the empty line between complete JSON objects.
			if obj := parseSSEObject([]byte(data)); obj != nil {
				return obj, nil
			}
		}
		if s.event.Len()+len(data)+1 > maxSSEEventBytes {
			s.done = true
			s.event = bytes.Buffer{}
			return nil, errors.New("upstream SSE event exceeds size limit")
		}
		s.event.WriteString(data)
		s.event.WriteByte('\n')
	}
}

func (s *SSEReader) finishEvent() map[string]any {
	if s.event.Len() == 0 {
		return nil
	}
	obj := parseSSEObject(s.event.Bytes())
	s.event.Reset()
	return obj
}

func parseSSEObject(data []byte) map[string]any {
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil
	}
	return obj
}

// ReadAll 读取并关闭响应体。
func ReadAll(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// NewJSONRequest 构造带 JSON 体的 POST 请求。
func NewJSONRequest(ctx context.Context, method, url string, body any, headers map[string]string) (*http.Request, error) {
	var buf bytes.Buffer
	if body != nil {
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, &buf)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}
