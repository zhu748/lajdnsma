// Package httpx 对应 app/utils/http_client.py 与 sse.py。
package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lajdnsma-go/internal/core"
)

const (
	ConnectTimeout = 10 * time.Second
	ReadTimeout    = 300 * time.Second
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
	return &http.Client{Transport: tr, CheckRedirect: sameOriginRedirect}
}

func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 upstream redirects")
	}
	origin := via[0].URL
	if req.URL.Scheme != origin.Scheme || !strings.EqualFold(req.URL.Host, origin.Host) {
		// In particular, net/http's default redirect policy does not strip
		// provider-specific API-key headers.
		return http.ErrUseLastResponse
	}
	return nil
}

// ErrIdleTimeout 表示流式读取在 ReadTimeout 内没有收到任何数据。
var ErrIdleTimeout = errors.New("upstream read idle timeout")

type idleBody struct {
	rc       io.ReadCloser
	timer    *time.Timer
	cancel   context.CancelFunc
	timeout  time.Duration
	mu       sync.Mutex
	deadline time.Time
	closed   bool
	timedOut atomic.Bool
	once     sync.Once
	closeErr error
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 && err == nil {
		b.mu.Lock()
		b.deadline = time.Now().Add(b.timeout)
		b.mu.Unlock()
	}
	if b.timedOut.Load() {
		return n, ErrIdleTimeout
	}
	return n, err
}

func (b *idleBody) checkIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if remaining := time.Until(b.deadline); remaining > 0 {
		b.timer.Reset(remaining)
		return
	}
	b.timedOut.Store(true)
	b.cancel()
}

func (b *idleBody) Close() error {
	b.once.Do(func() {
		b.mu.Lock()
		b.closed = true
		b.timer.Stop()
		b.mu.Unlock()
		b.cancel()
		b.closeErr = b.rc.Close()
	})
	return b.closeErr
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
	ib := &idleBody{rc: resp.Body, cancel: cancel, timeout: idleTimeout, deadline: time.Now().Add(idleTimeout)}
	ib.mu.Lock()
	ib.timer = time.AfterFunc(idleTimeout, ib.checkIdle)
	ib.mu.Unlock()
	resp.Body = ib
	// Requests that set Accept-Encoding explicitly need manual decompression.
	var decoder io.ReadCloser
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "gzip":
		decoder, err = gzip.NewReader(ib)
	case "deflate":
		decoder, err = newDeflateReader(ib)
	}
	if err != nil {
		ib.Close()
		return nil, fmt.Errorf("decode upstream response: %w", err)
	}
	if decoder != nil {
		resp.Body = &decodedBody{decoder: decoder, idle: ib}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Uncompressed = true
	}
	return resp, nil
}

func newDeflateReader(r io.Reader) (io.ReadCloser, error) {
	buffered := bufio.NewReader(r)
	header, err := buffered.Peek(2)
	if err != nil {
		return nil, err
	}
	// HTTP deflate uses a zlib wrapper. Some servers send raw DEFLATE.
	if header[0]&0x0f == 8 && header[0]>>4 <= 7 && (int(header[0])*256+int(header[1]))%31 == 0 {
		return zlib.NewReader(buffered)
	}
	return flate.NewReader(buffered), nil
}

type decodedBody struct {
	decoder  io.ReadCloser
	readMu   sync.Mutex
	idle     *idleBody
	once     sync.Once
	closeErr error
}

func (b *decodedBody) Read(buf []byte) (int, error) {
	b.readMu.Lock()
	defer b.readMu.Unlock()
	return b.decoder.Read(buf)
}

func (b *decodedBody) Close() error {
	b.once.Do(func() {
		idleErr := b.idle.Close()
		b.readMu.Lock()
		defer b.readMu.Unlock()
		b.closeErr = errors.Join(idleErr, b.decoder.Close())
	})
	return b.closeErr
}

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
	case *decodedBody:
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
	sc.Buffer(nil, maxSSEEventBytes)
	return &SSELine{sc: sc}
}

// Next 返回下一行（不含换行）；io.EOF 表示结束。
func (s *SSELine) Next() (string, error) {
	line, err := s.nextBytes()
	return string(line), err
}

// nextBytes borrows the scanner buffer until the next call.
func (s *SSELine) nextBytes() ([]byte, error) {
	if s.sc.Scan() {
		return s.sc.Bytes(), nil
	}
	if err := s.sc.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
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
		line, err := s.lines.nextBytes()
		if err != nil {
			s.done = true
			if errors.Is(err, io.EOF) {
				if obj := s.finishEvent(); obj != nil {
					return obj, nil
				}
			}
			return nil, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if obj := s.finishEvent(); obj != nil {
				return obj, nil
			}
			continue
		}
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		data = bytes.TrimPrefix(data, []byte(" "))
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			s.done = true
			return nil, io.EOF
		}
		if s.event.Len() == 0 {
			// Some proxies omit the empty line between complete JSON objects.
			if obj := parseSSEObject(data); obj != nil {
				return obj, nil
			}
		}
		if s.event.Len()+len(data)+1 > maxSSEEventBytes {
			s.done = true
			s.event = bytes.Buffer{}
			return nil, errors.New("upstream SSE event exceeds size limit")
		}
		s.event.Write(data)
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
	value, err := core.Unmarshal(data)
	if err != nil {
		return nil
	}
	return core.AsMap(value)
}

// MaxResponseBytes limits buffered upstream responses after decompression.
const MaxResponseBytes = 64 << 20

var ErrResponseTooLarge = errors.New("upstream response exceeds size limit")

// ReadAll reads and closes a response body using the default byte limit.
func ReadAll(resp *http.Response) ([]byte, error) {
	return ReadAllLimit(resp, MaxResponseBytes)
}

// ReadAllLimit reads and closes a response body, rejecting oversized responses.
func ReadAllLimit(resp *http.Response, maxBytes int64) ([]byte, error) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if int64(len(body)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return body, err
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
