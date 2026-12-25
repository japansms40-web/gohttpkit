package interceptor_test

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/logger"
)

func newClient(t *testing.T, srv *httptest.Server, mutate func(*httpx.Options)) *httpx.Client {
	t.Helper()
	opts := httpx.Options{
		Headers: httpx.StaticHeaders{
			Base:    srv.URL,
			Headers: map[string]string{"accept": "application/json", "user-agent": "kit-test/1.0"},
		},
		Retry: httpx.WithRetry(3, time.Millisecond, 0),
	}
	if mutate != nil {
		mutate(&opts)
	}
	c, err := httpx.NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

type recordingServer struct {
	*httptest.Server
	mu       chan struct{}
	requests []*http.Request
	bodies   [][]byte
}

// 与 httpx/helpers_test.go 的同名夹具重复是有意的：两份分属 httpx_test / interceptor_test
// 两个外部测试包，无法共享；为此另建非测试包不划算。
//
//goland:noinspection DuplicatedCode
func newRecordingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *recordingServer {
	t.Helper()
	rs := &recordingServer{mu: make(chan struct{}, 1)}
	rs.mu <- struct{}{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		<-rs.mu
		rs.requests = append(rs.requests, r.Clone(t.Context()))
		rs.bodies = append(rs.bodies, body)
		rs.mu <- struct{}{}
		handler(w, r)
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *recordingServer) count() int {
	<-rs.mu
	n := len(rs.requests)
	rs.mu <- struct{}{}
	return n
}

func assertNilBuildHeaders(t *testing.T, err error, providerType string) {
	t.Helper()
	var got *httpx.NilBuildHeadersError
	if !errors.As(err, &got) {
		t.Fatalf("err = %v (%T), want *httpx.NilBuildHeadersError", err, err)
	}
	if got.ProviderType != providerType {
		t.Fatalf("ProviderType = %q, want %q", got.ProviderType, providerType)
	}
}

func assertReadResponseBody(t *testing.T, err error, encoding httpx.ContentEncoding, cause error) {
	t.Helper()
	var got *httpx.ReadResponseBodyError
	if !errors.As(err, &got) {
		t.Fatalf("err = %v (%T), want *httpx.ReadResponseBodyError", err, err)
	}
	if got.Encoding != encoding || !errors.Is(got, cause) {
		t.Fatalf("Encoding=%q cause=%v, want %q / %v", got.Encoding, got.Err, encoding, cause)
	}
}

func newClientWith(t *testing.T, opts httpx.Options) *httpx.Client {
	t.Helper()
	c, err := httpx.NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func captureInterceptorLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	if err := logger.Init(logger.Config{Level: logger.LevelInfo, Format: logger.FormatJSON, Writer: &buf}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logger.Close)
	return &buf
}

// hijack 接管请求所在的 TCP 连接，之后由调用方直接写字节并负责关闭；失败时记录错误并返回 nil。
// 与 httpx/helpers_test.go 的同名夹具重复是有意的，原因见 newRecordingServer。
//
//goland:noinspection DuplicatedCode
func hijack(t *testing.T, w http.ResponseWriter) *net.TCPConn {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("接管连接失败: %v", err)
		return nil
	}
	return conn.(*net.TCPConn)
}
