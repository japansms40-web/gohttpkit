package httpx_test

// helpers_test.go —— 跨测试文件共用的客户端与假服务器脚手架。
// TestMain 留在 characterization_test.go。

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/japansms40-web/gohttpkit/httpx"
	_ "github.com/japansms40-web/gohttpkit/httpx/interceptor" // 注册 httpx.NewClient 的默认链
)

// newClient 建一个指向 srv 的客户端，headers 为构头结果（nil 用一组最小头）。
func newClient(t *testing.T, srv *httptest.Server, mutate func(*httpx.Options)) *httpx.Client {
	t.Helper()
	opts := httpx.Options{
		Headers: httpx.StaticHeaders{
			Base:    srv.URL,
			Headers: map[string]string{"accept": "application/json", "user-agent": "kit-test/1.0"},
		},
		// 测试里把退避压到 1ms，避免每个用例都真等 200/400/800ms。
		// 退避【时序】本身另有专门用例单独锁定。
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

// recordingServer 记录收到的请求，供断言请求侧行为。
// 并发模型：handler goroutine 追加 requests / bodies，测试 goroutine 读取；mu（容量 1 的令牌）保护这两个切片。
type recordingServer struct {
	*httptest.Server
	t        *testing.T // 创建它的测试；last() 在无请求时对它 Fatal，只能在该测试的 goroutine 调用
	mu       chan struct{}
	requests []*http.Request
	bodies   [][]byte
}

// 与 httpx/interceptor/helpers_test.go 的同名夹具重复是有意的：两份分属 httpx_test / interceptor_test
// 两个外部测试包，无法共享；为此另建非测试包不划算。
//
//goland:noinspection DuplicatedCode
func newRecordingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *recordingServer {
	t.Helper()
	return startRecording(t, false, handler)
}

// newH2RecordingServer 与 newRecordingServer 相同，但走 TLS 并协商 HTTP/2；客户端要配 trustingTransport。
func newH2RecordingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *recordingServer {
	t.Helper()
	return startRecording(t, true, handler)
}

// startRecording 起一个先记录请求、再交给 handler 的假服务器。
func startRecording(t *testing.T, h2 bool, handler func(w http.ResponseWriter, r *http.Request)) *recordingServer {
	t.Helper()
	rs := &recordingServer{t: t, mu: make(chan struct{}, 1)}
	rs.mu <- struct{}{}
	rs.Server = startServer(t, h2, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		<-rs.mu
		rs.requests = append(rs.requests, r.Clone(t.Context()))
		rs.bodies = append(rs.bodies, body)
		rs.mu <- struct{}{}
		handler(w, r)
	})
	return rs
}

// startServer 起一个用例结束时关闭的假服务器；h2 为 true 时走 TLS 并协商 HTTP/2。
func startServer(t *testing.T, h2 bool, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	if h2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

// trustingTransport 返回本库调优过、并信任 srv 自签证书的 Transport；srv 须是 TLS 服务器。
func trustingTransport(t *testing.T, srv *httptest.Server) *http.Transport {
	t.Helper()
	tr, err := httpx.NewTransport("")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr.TLSClientConfig.RootCAs = pool
	return tr
}

func (rs *recordingServer) count() int {
	<-rs.mu
	n := len(rs.requests)
	rs.mu <- struct{}{}
	return n
}

// all 返回已收到请求的副本，按到达顺序。
func (rs *recordingServer) all() []*http.Request {
	<-rs.mu
	defer func() { rs.mu <- struct{}{} }()
	return slices.Clone(rs.requests)
}

// last 返回最后一个请求；一个都没收到时直接 Fatal（Goexit 前 defer 会归还令牌），故返回值恒非 nil。
func (rs *recordingServer) last() *http.Request {
	rs.t.Helper()
	<-rs.mu
	defer func() { rs.mu <- struct{}{} }()
	if len(rs.requests) == 0 {
		rs.t.Fatal("recordingServer 尚未收到任何请求")
	}
	return rs.requests[len(rs.requests)-1]
}

// newClientWith 用给定 Options 建客户端（失败即 fatal）。
func newClientWith(t *testing.T, opts httpx.Options) *httpx.Client {
	t.Helper()
	c, err := httpx.NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

// rawServer 直接操作 TCP 连接的本机假对端，用来制造 httptest 做不出的连接阶段故障。
// 并发模型：每条连接一个 goroutine；accepted 原子计数；conns 受 mu 保护，清理时统一关闭。
type rawServer struct {
	addr     string
	accepted atomic.Int32

	mu    sync.Mutex
	conns []net.Conn
}

// newRawServer 起一个假对端，每条连接交给 serve 处理，serve 返回后连接关闭；里面不得调用 t.Fatal。
// serve 为 nil 时只占一个端口再放开，连它会被拒绝。用例结束时关掉全部连接并等 serve 退出。
func newRawServer(t *testing.T, serve func(conn net.Conn)) *rawServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rs := &rawServer{addr: ln.Addr().String()}
	if serve == nil {
		_ = ln.Close()
		return rs
	}

	var accepting, serving sync.WaitGroup
	accepting.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			rs.track(conn)
			serving.Go(func() {
				defer func() { _ = conn.Close() }()
				serve(conn)
			})
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		accepting.Wait() // 之后不会再有新连接，关闭名单才是完整的
		rs.closeAll()
		serving.Wait()
	})
	return rs
}

// track 登记一条新连接。
func (rs *rawServer) track(conn net.Conn) {
	rs.accepted.Add(1)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.conns = append(rs.conns, conn)
}

// closeAll 关闭登记过的全部连接，让还挂着的 serve 退出。
func (rs *rawServer) closeAll() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, conn := range rs.conns {
		_ = conn.Close()
	}
}

// replyThenHold 返回一种对端行为：每收到一段数据按顺序回一段，回完就不再说话，直到对方断开。
func replyThenHold(replies ...string) func(conn net.Conn) {
	return func(conn net.Conn) {
		if replyInTurn(conn, replies) {
			_, _ = io.Copy(io.Discard, conn)
		}
	}
}

// replyThenClose 返回一种对端行为：每收到一段数据按顺序回一段，回完立即断开。
func replyThenClose(replies ...string) func(conn net.Conn) {
	return func(conn net.Conn) { replyInTurn(conn, replies) }
}

// replyInTurn 每读到一段数据就回一段。返回：全部回完为 true，中途读写失败为 false。
func replyInTurn(conn net.Conn, replies []string) bool {
	buf := make([]byte, 4096)
	for _, reply := range replies {
		if _, err := conn.Read(buf); err != nil {
			return false
		}
		if _, err := io.WriteString(conn, reply); err != nil {
			return false
		}
	}
	return true
}

// HTTP/2 的帧类型与标志（RFC 9113 §6），假服务器手写帧时用。
const (
	h2FrameData       = 0x0
	h2FrameHeaders    = 0x1
	h2FrameSettings   = 0x4
	h2FrameGoAway     = 0x7
	h2FlagEndStream   = 0x1 // HEADERS 或 DATA 携带此标志表示发送方已结束该流
	h2FlagEndHeaders  = 0x4
	h2StreamIDMask    = 0x7fffffff                         // 流编号占低 31 位
	h2FrameHeadLen    = 9                                  // 帧头字节数
	h2ClientPreface   = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" // 客户端连上后先发的固定文本
	h2FirstStreamID   = 1                                  // 每条连接上第一个请求的流编号
	h2IndexedStatusOK = "\x88"                             // HPACK 静态表里的 :status 200
)

// h2PartialResponse 是第一个请求的响应头加一段正文，没有结束标志。
var h2PartialResponse = h2Frame(h2FrameHeaders, h2FlagEndHeaders, h2FirstStreamID, h2IndexedStatusOK) +
	h2Frame(h2FrameData, 0, h2FirstStreamID, "hello")

// h2Frame 拼一个 HTTP/2 帧。
func h2Frame(kind, flags byte, stream uint32, payload string) string {
	size := len(payload)
	head := []byte{byte(size >> 16), byte(size >> 8), byte(size), kind, flags}
	return string(binary.BigEndian.AppendUint32(head, stream)) + payload
}

// h2GoAway 拼一个声明「第一个请求已收到」的 GOAWAY 帧；debug 是随帧带的调试文字。
func h2GoAway(code uint32, debug string) string {
	payload := binary.BigEndian.AppendUint32(nil, h2FirstStreamID)
	payload = binary.BigEndian.AppendUint32(payload, code)
	return h2Frame(h2FrameGoAway, 0, 0, string(payload)+debug)
}

// newRawH2Server 起一个手写帧的 HTTP/2 假服务器，制造标准库服务端做不出的断开方式：
// 每条连接收完第一个请求后写出 reply，随即断开。返回服务器与收到的请求数，客户端要配 trustingTransport
func newRawH2Server(t *testing.T, reply string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var received atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	srv.EnableHTTP2 = true
	// 登记了 h2 之后标准库不再装自己的实现，握手完成的连接直接交到这里，返回后由标准库关闭。
	srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
			if err := awaitH2Request(conn); err != nil {
				t.Errorf("接收 HTTP/2 请求失败: %v", err)
				return
			}
			received.Add(1)
			if _, err := io.WriteString(conn, reply); err != nil {
				t.Errorf("发送 HTTP/2 响应失败: %v", err)
				return
			}
			// 只关写方向，再读到对方断开：直接关闭时未读的数据会变成 RST，客户端看到的就不是正常断开。
			_ = conn.CloseWrite()
			_, _ = io.Copy(io.Discard, conn)
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &received
}

// awaitH2Request 收完第一条流的请求。只等请求头就断开会让 POST 写失败抢先覆盖读响应的错误
func awaitH2Request(conn net.Conn) error {
	if _, err := io.ReadFull(conn, make([]byte, len(h2ClientPreface))); err != nil {
		return err
	}
	if _, err := io.WriteString(conn, h2Frame(h2FrameSettings, 0, 0, "")); err != nil {
		return err
	}
	head := make([]byte, h2FrameHeadLen)
	for {
		if _, err := io.ReadFull(conn, head); err != nil {
			return err
		}
		size := int64(head[0])<<16 | int64(head[1])<<8 | int64(head[2])
		if _, err := io.CopyN(io.Discard, conn, size); err != nil {
			return err
		}
		// SETTINGS 的 ACK 与 END_STREAM 用同一位，不能只看标志
		stream := binary.BigEndian.Uint32(head[5:]) & h2StreamIDMask
		requestFrame := head[3] == h2FrameHeaders || head[3] == h2FrameData
		if stream == h2FirstStreamID && requestFrame && head[4]&h2FlagEndStream != 0 {
			return nil
		}
	}
}

// hijack 接管请求所在的 TCP 连接，之后由调用方直接写字节并负责关闭；失败时记录错误并返回 nil。
func hijack(t *testing.T, w http.ResponseWriter) *net.TCPConn {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("接管连接失败: %v", err)
		return nil
	}
	return conn.(*net.TCPConn)
}

// checkFaultCleanup 在建服务端之前登记，等连接池和监听都关闭后再检查故障是否遗留协程
func checkFaultCleanup(t *testing.T) {
	t.Helper()
	before := runtime.NumGoroutine()
	t.Cleanup(func() {
		if !waitUntil(faultSlack, func() bool { return runtime.NumGoroutine() <= before }) {
			t.Errorf("故障演练后协程未回落，开始=%d 结束=%d", before, runtime.NumGoroutine())
		}
	})
}

// waitUntil 在上限内轮询 cond。返回：条件成立为 true，到上限仍不成立为 false。
func waitUntil(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}
