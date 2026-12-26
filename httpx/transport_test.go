package httpx

// transport_test.go —— NewTransport 调优参数与代理失败。

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	kiterrors "github.com/japansms40-web/gohttpkit/errors"
	"github.com/japansms40-web/gohttpkit/netproxy"
)

// ─────────────────────────────── transport.go ───────────────────────────────

func TestNewTransport_调优参数与代理错误(t *testing.T) {
	tr, err := NewTransport("")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DisableCompression=%v ForceHTTP2=%v RHT=%v err=%v", tr.DisableCompression, tr.ForceAttemptHTTP2, tr.ResponseHeaderTimeout, err)
	if !tr.DisableCompression {
		t.Fatal("必须关掉标准库自动 gzip，否则与自己的解压层重复")
	}
	if !tr.ForceAttemptHTTP2 || tr.TLSClientConfig == nil {
		t.Fatalf("调优参数缺失: %+v", tr)
	}
	if tr.ResponseHeaderTimeout != 15*time.Second {
		t.Fatalf("NewTransport 默认 ResponseHeaderTimeout = %v, want 15s", tr.ResponseHeaderTimeout)
	}
	_, err = NewTransport("ftp://x:1")
	t.Logf("ftp proxy err=%v", err)
	if err == nil {
		t.Fatal("非法代理应报错")
	}
}

func TestNewTransport_ftp是UnsupportedScheme(t *testing.T) {
	_, err := NewTransport("ftp://h:1")
	t.Logf("ftp → %v", err)
	var ue *netproxy.UnsupportedProxySchemeError
	if !errors.As(err, &ue) || ue.Scheme != "ftp" {
		t.Fatalf("要 *UnsupportedProxySchemeError{ftp}，got %v", err)
	}
}

func TestNewTransport_headerTimeout非正回落15s(t *testing.T) {
	for _, ht := range []time.Duration{0, -time.Second} {
		tr, err := newTransport("", ht)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("headerTimeout=%v → ResponseHeaderTimeout=%v", ht, tr.ResponseHeaderTimeout)
		if tr.ResponseHeaderTimeout != defaultResponseHeaderTimeout {
			t.Fatalf("应回落 %v，得到 %v", defaultResponseHeaderTimeout, tr.ResponseHeaderTimeout)
		}
	}
}

// ─────────────────────────────── SOCKS5 拨号时限 ───────────────────────────────

const (
	// socksTestTarget 经代理拨号的目标；RFC 5737 文档地址，假代理不会真去连它。
	socksTestTarget = "192.0.2.1:80"
	// socksTestGuard 用例的兜底时限：拨号没有上限时靠它结束，不让用例挂死。
	socksTestGuard = 3 * time.Second
)

// serveOneConn 起一个只接一条连接的本机监听端，返回监听地址。
// 输入 serve：在独立 goroutine 里处理这条连接，返回后连接关闭；里面不得调用 t.Fatal。
func serveOneConn(t *testing.T, serve func(conn net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		serve(conn)
	}()
	return ln.Addr().String()
}

// serveStuckSOCKS5 起一个先回 reply、之后不再应答的假代理。
// 返回：代理地址；客户端关掉连接后被关闭的通道。
func serveStuckSOCKS5(t *testing.T, reply []byte) (string, <-chan struct{}) {
	t.Helper()
	closed := make(chan struct{})
	addr := serveOneConn(t, func(conn net.Conn) {
		defer close(closed)
		_, _ = conn.Write(reply)
		_, _ = io.Copy(io.Discard, conn)
	})
	return addr, closed
}

// assertClosed 断言代理侧在兜底时限内看到连接关闭。
func assertClosed(t *testing.T, closed <-chan struct{}) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(socksTestGuard):
		t.Fatal("拨号上限已过，代理连接仍未关闭")
	}
}

func TestApplyProxy_SOCKS5代理不应答时拨号在上限内返回(t *testing.T) {
	cases := []struct {
		name   string
		scheme string // 协议名不分大小写，大写时同样要有上限
		reply  []byte // 代理卡住之前回的字节
	}{
		{"接受连接后不回握手", "socks5", nil},
		{"协议名大写时不回握手", "SOCKS5", nil},
		{"回了认证方式但不回 CONNECT 结果", "socks5", []byte{0x05, 0x00}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr, closed := serveStuckSOCKS5(t, tc.reply)
			tr := &http.Transport{}
			if err := applyProxy(tr, tc.scheme+"://"+addr, 50*time.Millisecond); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), socksTestGuard)
			defer cancel()

			conn, err := tr.DialContext(ctx, "tcp", socksTestTarget)
			t.Logf("dial err=%v 外层 ctx=%v", err, ctx.Err())
			if err == nil || conn != nil {
				t.Fatalf("握手没完成不该拨号成功: conn=%v err=%v", conn, err)
			}
			if ctx.Err() != nil {
				t.Fatal("拨号没有自己的上限，靠外层 ctx 才结束")
			}
			if !kiterrors.IsRetryableNetworkError(err) {
				t.Fatalf("代理不应答属于可重试的网络错误，err=%v", err)
			}
			assertClosed(t, closed)
		})
	}
}

func TestApplyProxy_请求先超时后台拨号仍在上限内收尾(t *testing.T) {
	// net/http 用脱离了请求取消信号的 ctx 拨号：请求返回之后，只有拨号自己的上限能结束它。
	addr, closed := serveStuckSOCKS5(t, nil)
	tr := &http.Transport{}
	if err := applyProxy(tr, "socks5://"+addr, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+socksTestTarget+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	t.Logf("请求 err=%v", err)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("代理不应答，请求应超时")
	}
	assertClosed(t, closed)
}

func TestApplyProxy_SOCKS5握手成功后连接不带残留期限(t *testing.T) {
	const dialTimeout = 200 * time.Millisecond
	addr := serveOneConn(t, func(conn net.Conn) {
		buf := make([]byte, 10)
		_, _ = io.ReadFull(conn, buf[:3]) // 版本、方法数、无认证
		_, _ = conn.Write([]byte{0x05, 0x00})
		_, _ = io.ReadFull(conn, buf) // CONNECT + IPv4 目标，共 10 字节
		_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		time.Sleep(2 * dialTimeout) // 等拨号上限过去，再发数据
		_, _ = conn.Write([]byte("late"))
	})
	tr := &http.Transport{}
	if err := applyProxy(tr, "SOCKS5://"+addr, dialTimeout); err != nil {
		t.Fatal(err)
	}
	conn, err := tr.DialContext(t.Context(), "tcp", socksTestTarget)
	if err != nil {
		t.Fatalf("握手正常应拨号成功: %v", err)
	}
	defer func() { _ = conn.Close() }()
	got, err := io.ReadAll(conn)
	t.Logf("过了拨号上限后读到 %q err=%v", got, err)
	if err != nil || string(got) != "late" {
		t.Fatalf("拨号上限不该影响已建立的连接: got=%q err=%v", got, err)
	}
}

func TestApplyProxy_非SOCKS5不改拨号函数(t *testing.T) {
	for _, proxyURL := range []string{"", "http://gw.example:8080", "https://gw.example:8443"} {
		tr := &http.Transport{}
		if err := applyProxy(tr, proxyURL, time.Second); err != nil {
			t.Fatal(err)
		}
		t.Logf("proxy=%q DialContext 为 nil=%v", proxyURL, tr.DialContext == nil)
		if tr.DialContext != nil {
			t.Fatalf("proxy=%q 不该改写 DialContext", proxyURL)
		}
	}
}
