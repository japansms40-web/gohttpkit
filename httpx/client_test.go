package httpx_test

// client_test.go —— Client 构造访问器与 Do 入口的单元契约。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kiterrors "github.com/japansms40-web/gohttpkit/errors"
	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/httpx/interceptor"
	"github.com/japansms40-web/gohttpkit/netproxy"
)

// ─────────────────────────────── client.go ───────────────────────────────

func TestPostJSON_自动带contentType(t *testing.T) {
	var gotCT, gotBody string
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		_, _ = w.Write([]byte("ok"))
	})
	c := newClient(t, srv.Server, nil)
	if _, err := c.PostJSON(t.Context(), "/x", map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	<-srv.mu
	gotBody = string(srv.bodies[len(srv.bodies)-1])
	srv.mu <- struct{}{}
	t.Logf("content-type=%q body=%q", gotCT, gotBody)
	if gotCT != "application/json" {
		t.Fatalf("content-type = %q", gotCT)
	}
	if gotBody != `{"n":1}` {
		t.Fatalf("body = %q", gotBody)
	}
}

func TestClient_访问器(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	hp := httpx.StaticHeaders{Base: srv.URL, Headers: map[string]string{"accept": "*/*"}}
	c, err := httpx.NewClient(httpx.Options{Headers: hp, ProxyURL: "", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("BaseURL=%q interceptors=%d timeout=%v retries=%d", c.Headers().BaseURL(), len(c.Interceptors()), c.HTTPClient.Timeout, c.RetryPolicy().MaxRetries)
	if c.Headers().BaseURL() != srv.URL {
		t.Fatal("Headers() 不对")
	}
	if got := len(c.Interceptors()); got != len(interceptor.DefaultChain()) {
		t.Fatalf("Interceptors() 长度 = %d", got)
	}
	// 返回的是副本：改它不该影响客户端
	chain := c.Interceptors()
	chain[0] = nil
	if c.Interceptors()[0] == nil {
		t.Fatal("Interceptors() 返回了内部切片")
	}
	if c.Options().Timeout != 5*time.Second {
		t.Fatal("Options() 不对")
	}
	if c.RetryPolicy().MaxRetries != 3 {
		t.Fatalf("默认重试次数 = %d, want 3", c.RetryPolicy().MaxRetries)
	}
	if c.HTTPClient.Timeout != 5*time.Second {
		t.Fatalf("Timeout 未生效: %v", c.HTTPClient.Timeout)
	}
	c.SetTimeout(time.Second)
	t.Logf("SetTimeout → %v", c.HTTPClient.Timeout)
	if c.HTTPClient.Timeout != time.Second {
		t.Fatal("SetTimeout 未生效")
	}
}

func TestClient_SlowMS固化阈值(t *testing.T) {
	var nilClient *httpx.Client
	t.Logf("nil SlowMS=%d", nilClient.SlowMS())
	if got := nilClient.SlowMS(); got != 0 {
		t.Fatalf("nil client SlowMS = %d, want 0", got)
	}

	c, err := httpx.New(httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://x.example"},
		SlowMS:  1500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SlowMS=%d", c.SlowMS())
	if got := c.SlowMS(); got != 1500 {
		t.Fatalf("SlowMS = %d, want 1500", got)
	}
}

func TestClient_CacheStatusCode与响应头(t *testing.T) {
	c, err := httpx.New(httpx.Options{Headers: httpx.StaticHeaders{Base: "https://x.example"}})
	if err != nil {
		t.Fatal(err)
	}
	c.CacheStatusCode(404)
	h := make(http.Header)
	h.Set("content-type", "text/html")
	c.CacheResponseHeaders(h)
	t.Logf("status=%d ct=%q", c.SnapshotResponseStatusCode(), c.SnapshotResponseHeaders().Get("content-type"))
	if got := c.SnapshotResponseStatusCode(); got != 404 {
		t.Fatalf("status = %d, want 404", got)
	}
	if got := c.SnapshotResponseHeaders().Get("content-type"); got != "text/html" {
		t.Fatalf("header = %q", got)
	}
}

func TestLogBodyLimit_三种情形(t *testing.T) {
	var nilClient *httpx.Client
	t.Logf("nil=%d default=%d truncatedOff=%d", nilClient.LogBodyLimit(), httpx.LogBodyMaxBytes, 0)
	if got := nilClient.LogBodyLimit(); got != httpx.LogBodyMaxBytes {
		t.Fatalf("nil client = %d, want 回落默认(截断开启)", got)
	}

	c, err := httpx.New(httpx.Options{Headers: httpx.StaticHeaders{Base: "https://x.example"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("default client limit=%d", c.LogBodyLimit())
	if got := c.LogBodyLimit(); got != httpx.LogBodyMaxBytes {
		t.Fatalf("默认 = %d", got)
	}

	c2, err := httpx.New(httpx.Options{
		Headers:                  httpx.StaticHeaders{Base: "https://x.example"},
		DisableLogBodyTruncation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DisableLogBodyTruncation limit=%d", c2.LogBodyLimit())
	if got := c2.LogBodyLimit(); got != 0 {
		t.Fatalf("关闭截断时 = %d, want 0", got)
	}
}

func TestDo_body编码失败时不发请求(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, nil)
	_, err := c.Do(t.Context(), httpx.RequestSpec{Method: http.MethodPost, Path: "/x", Body: make(chan int)})
	t.Logf("encode fail err=%v (%T) served=%d", err, err, srv.count())
	if err == nil {
		t.Fatal("want error")
	}
	if srv.count() != 0 {
		t.Fatal("编码失败不该发出网络请求")
	}
}

func TestDo_空Method默认GET(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, nil)
	if _, err := c.Do(t.Context(), httpx.RequestSpec{Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	t.Logf("empty method → %q", srv.last().Method)
	if got := srv.last().Method; got != http.MethodGet {
		t.Fatalf("method = %q", got)
	}
}

func TestDo_空链不再回落默认链(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c, err := httpx.New(httpx.Options{
		Headers:      httpx.StaticHeaders{Base: srv.URL},
		Interceptors: httpx.Interceptors{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(t.Context(), "/x", nil)
	t.Logf("empty chain err=%v", err)
	assertChainExhausted(t, err, 0, 0)
}

func TestDo_Params与Path自带查询串的拼接(t *testing.T) {
	cases := []struct {
		name, path, want string
	}{
		{"Path 没有查询串", "/list", "https://x.example/list?b=2"},
		{"Path 已有查询串", "/list?a=1", "https://x.example/list?a=1&b=2"},
		{"Path 只有问号", "/list?", "https://x.example/list?&b=2"},
		{"绝对 URL 已有查询串", "https://y.example/list?a=1", "https://y.example/list?a=1&b=2"},
		{"查询串后带片段时保持现状", "/list?a=1#frag", "https://x.example/list?a=1#frag?b=2"},
		{"问号只在片段里时保持现状", "/list#x?y", "https://x.example/list#x?y?b=2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			c := newClientWith(t, httpx.Options{
				Headers: httpx.StaticHeaders{Base: "https://x.example"},
				Interceptors: httpx.Interceptors{
					httpx.InterceptorFunc(func(ch *httpx.Chain) (*httpx.Response, error) {
						got = ch.Request().FullURL
						return &httpx.Response{StatusCode: http.StatusOK}, nil
					}),
				},
			})
			if _, err := c.Get(t.Context(), tc.path, url.Values{"b": {"2"}}); err != nil {
				t.Fatal(err)
			}
			t.Logf("path=%q → %q", tc.path, got)
			if got != tc.want {
				t.Fatalf("FullURL = %q, want %q", got, tc.want)
			}
		})
	}
}

// —— 跟随重定向。

func TestDo_跟随重定向不带出上一跳URL(t *testing.T) {
	cases := []struct {
		name      string
		whitelist map[string]string
		explicit  string // 非空时在首个请求上按规范写法写 Referer
		want      func(base string) []string
	}{
		{
			name: "默认头只有构建的 referer",
			want: func(base string) []string { return []string{base + "/from"} },
		},
		{
			name:      "空白名单一个 Referer 都没有",
			whitelist: map[string]string{},
			want:      func(string) []string { return nil },
		},
		{
			name:      "首个请求自带规范写法的 Referer 时沿用它",
			whitelist: map[string]string{},
			explicit:  "https://explicit.example/",
			want:      func(string) []string { return []string{"https://explicit.example/"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("arrived")) })
			origin := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("location", target.URL+"/to")
				w.WriteHeader(http.StatusFound)
			})
			setReferer := interceptor.NewRequestMutatorInterceptor(func(r *httpx.Request) {
				if tc.explicit != "" {
					r.HTTPReq.Header.Set("Referer", tc.explicit)
				}
			})
			c := newClient(t, origin.Server, func(o *httpx.Options) {
				o.Interceptors = httpx.SpliceBeforeTerminal(interceptor.DefaultChain(), setReferer)
			})
			body, err := c.Do(t.Context(), httpx.RequestSpec{
				Path:            "/from",
				Params:          url.Values{"token": {"fake-token"}},
				HeaderWhitelist: tc.whitelist,
			})
			if err != nil || string(body) != "arrived" {
				t.Fatalf("应跟随到目标站: body=%q err=%v", body, err)
			}
			got := target.last().Header.Values("Referer")
			t.Logf("第二跳 Referer=%q", got)
			if want := tc.want(origin.URL); !slices.Equal(got, want) {
				t.Fatalf("第二跳 Referer = %q, want %q", got, want)
			}
		})
	}
}

func TestDo_重定向次数上限(t *testing.T) {
	// /r/N 重定向到 /r/N-1，/r/0 返回 200；重定向恰好 N 次。
	newHopServer := func(t *testing.T) *recordingServer {
		return newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
			left, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r/"))
			if left == 0 {
				_, _ = w.Write([]byte("arrived"))
				return
			}
			w.Header().Set("location", fmt.Sprintf("/r/%d", left-1))
			w.WriteHeader(http.StatusFound)
		})
	}

	t.Run("重定向九次仍跟随到底", func(t *testing.T) {
		srv := newHopServer(t)
		body, err := newClient(t, srv.Server, nil).Get(t.Context(), "/r/9", nil)
		t.Logf("body=%q err=%v 请求数=%d", body, err, srv.count())
		if err != nil || string(body) != "arrived" || srv.count() != 10 {
			t.Fatalf("body=%q err=%v 请求数=%d, want arrived / nil / 10", body, err, srv.count())
		}
	})

	t.Run("第十次重定向报超限且不重试", func(t *testing.T) {
		srv := newHopServer(t)
		_, err := newClient(t, srv.Server, nil).Get(t.Context(), "/r/10", nil)
		t.Logf("err=%v 请求数=%d", err, srv.count())
		ue, ok := errors.AsType[*url.Error](err)
		if !ok || ue.Err.Error() != "stopped after 10 redirects" {
			t.Fatalf("err = %v (%T), want 标准库原文案的超限错误", err, err)
		}
		if _, retryable := errors.AsType[*kiterrors.RetryableError](err); retryable {
			t.Fatalf("重定向超限不该归为可重试: %v", err)
		}
		if srv.count() != 10 {
			t.Fatalf("请求数 = %d, want 10（超限不重试）", srv.count())
		}
	})
}

func TestNew_缺HeaderProvider报错(t *testing.T) {
	_, err := httpx.New(httpx.Options{})
	assertMissingHeaderProvider(t, err, "Options.Headers")
}

func TestNew_非法代理URL仍可As到netproxy类型(t *testing.T) {
	_, err := httpx.New(httpx.Options{
		Headers:  httpx.StaticHeaders{Base: "https://x.example"},
		ProxyURL: "ftp://1.2.3.4:1080",
	})
	if err == nil {
		t.Fatal("不支持的代理 scheme 应在构造期报错")
	}
	if !strings.HasPrefix(err.Error(), "httpx.build_transport:") {
		t.Fatalf("err = %v, want 保留 httpx.build_transport 前缀", err)
	}
	var outer *kiterrors.Error
	if !errors.As(err, &outer) || outer.Op != "httpx.build_transport" {
		t.Fatalf("外层应为结构化错误并保留步骤，got %T %v", err, err)
	}
	var ue *netproxy.UnsupportedProxySchemeError
	if !errors.As(err, &ue) || ue.Scheme != "ftp" {
		t.Fatalf("err = %v (%T), want *netproxy.UnsupportedProxySchemeError Scheme=ftp", err, err)
	}
	t.Logf("As → scheme=%q wrapped=%v", ue.Scheme, err)
}

func TestWithChain_nil只保留最外层旁路(t *testing.T) {
	parent, err := httpx.NewClient(httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://a.example"},
		Interceptors: httpx.Prepend(interceptor.DefaultChain(),
			interceptor.NewTransactionInterceptor(nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	child := parent.WithChain(nil)
	got := child.Interceptors()
	t.Logf("WithChain(nil) len=%d", len(got))
	if len(got) != 1 {
		t.Fatalf("默认链最外层只有 transaction 是 SideChannel，len=%d", len(got))
	}
	if !httpx.IsSideChannel(got[0]) {
		t.Fatal("继承层应是 SideChannel")
	}
}

func TestSlowMS_亚毫秒截断为0(t *testing.T) {
	c, err := httpx.New(httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://a.example"},
		SlowMS:  500 * time.Microsecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("500µs → SlowMS()=%d", c.SlowMS())
	if c.SlowMS() != 0 {
		t.Fatalf("不足 1ms 应截断为 0（关闭），got %d", c.SlowMS())
	}
}

func TestCacheResponseHeaders_nil清空(t *testing.T) {
	c, err := httpx.New(httpx.Options{Headers: httpx.StaticHeaders{Base: "https://a.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.SnapshotResponseHeaders() != nil || c.SnapshotResponseStatusCode() != 0 {
		t.Fatal("New 后快照应为零值")
	}
	c.CacheResponseHeaders(map[string][]string{"x": {"1"}})
	c.CacheResponseHeaders(nil)
	t.Logf("清空后 Snapshot=%v", c.SnapshotResponseHeaders())
	if c.SnapshotResponseHeaders() != nil {
		t.Fatal("CacheResponseHeaders(nil) 应清空")
	}
}

// —— 并发回归。
// 单个 *Client 会被多 goroutine 共享（几十上百路并发是常态），
// 「最近一次响应」缓存与 HeaderProvider 的读写必须扛得住。
// 在装了 C 编译器的机器上用 `make race` 跑，才能真正发挥这些用例的价值。

// statefulHeaders 模拟带会话状态的构头器：token 会被响应回写改写，
// 同时被并发的构头读取 —— 这正是最容易出 race 的形态。
type statefulHeaders struct {
	base  string
	mu    sync.RWMutex
	token string
}

func (h *statefulHeaders) BuildHeaders(context.Context) map[string]string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return map[string]string{"accept": "application/json", "x-token": h.token}
}
func (h *statefulHeaders) BaseURL() string { return h.base }
func (h *statefulHeaders) setToken(v string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.token = v
}

func TestConcurrent_共享Client并发请求(t *testing.T) {
	var served atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := served.Add(1)
		w.Header().Set("x-new-token", fmt.Sprintf("t-%d", n))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	hp := &statefulHeaders{base: srv.URL, token: "t-0"}
	c, err := httpx.NewClient(httpx.Options{
		Headers: hp,
		// 响应回写：把服务端下发的新 token 写回构头器，下一次请求带上。
		OnResponseHeaders: func(_ context.Context, h http.Header) {
			if v := h.Get("x-new-token"); v != "" {
				hp.setToken(v)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers, perWorker = 32, 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range perWorker {
				if _, err := c.Get(t.Context(), fmt.Sprintf("/w%d/%d", w, i), nil); err != nil {
					errs <- err
					return
				}
				// 并发读快照：不加锁直读字段会被 race detector 抓到
				_ = c.SnapshotResponseStatusCode()
				_ = c.SnapshotResponseHeaders()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发请求失败: %v", err)
	}
	got := served.Load()
	t.Logf("workers=%d perWorker=%d served=%d", workers, perWorker, got)
	if got != workers*perWorker {
		t.Fatalf("服务端收到 %d 次，want %d", got, workers*perWorker)
	}
}

func TestConcurrent_派生子Client与父并发互不干扰(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, err := httpx.NewClient(httpx.Options{Headers: httpx.StaticHeaders{Base: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	derived := c.WithChain(interceptor.NoRedirectChain())

	const pairs = 16
	t.Logf("parent+derived pairs=%d", pairs)
	var wg sync.WaitGroup
	for range pairs {
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = c.Get(t.Context(), "/p", nil) }()
		go func() { defer wg.Done(); _, _ = derived.Get(t.Context(), "/d", nil) }()
	}
	wg.Wait()
}

// clientProtocols 是并发与回收用例要覆盖的两种协议。
var clientProtocols = []struct {
	name string
	h2   bool
}{
	{"HTTP/1.1", false},
	{"HTTP/2", true},
}

// newEchoClient 起一个把方法、路径、专属头与请求体原样写回的服务器，并返回指向它、不重试的客户端。
func newEchoClient(t *testing.T, h2 bool) *httpx.Client {
	t.Helper()
	srv := startServer(t, h2, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body) // 先读完再写：HTTP/1.1 服务端开始写响应后就不再给剩下的请求体
		_, _ = fmt.Fprintf(w, "%s %s %s %s", r.Method, r.URL.Path, r.Header.Get("x-req-id"), body)
	})
	return newClient(t, srv, func(o *httpx.Options) {
		o.Retry = httpx.NoRetry()
		if h2 {
			o.Transport = trustingTransport(t, srv)
		}
	})
}

// echoConcurrently 用 50 个协程各发 perWorker 次请求，每次的路径、头、体都不同，逐个核对响应就是自己那一份。
func echoConcurrently(t *testing.T, c *httpx.Client, perWorker int) {
	t.Helper()
	const workers = 50
	var wg sync.WaitGroup
	var matched atomic.Int64
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				id := fmt.Sprintf("w%d-%d", w, i)
				body := strings.Repeat(id+";", 1+(w*perWorker+i)%700) // 长度各异，最长约 6KB，跨过读写缓冲的边界
				got, err := c.Do(t.Context(), httpx.RequestSpec{
					Method:       http.MethodPost,
					Path:         "/echo/" + id,
					Body:         body,
					ExtraHeaders: map[string]string{"x-req-id": id},
				})
				if err != nil {
					t.Errorf("%s 请求失败: %v", id, err)
					return
				}
				if want := "POST /echo/" + id + " " + id + " " + body; string(got) != want {
					t.Errorf("%s 收到的不是自己的响应: %.80q, want %.80q", id, got, want)
					return
				}
				matched.Add(1)
			}
		})
	}
	wg.Wait()
	t.Logf("响应与请求对上 %d 次", matched.Load())
	if want := int64(workers * perWorker); matched.Load() != want {
		t.Fatalf("对上 %d 次, want %d", matched.Load(), want)
	}
}

func TestClient_并发请求各自拿到自己的响应(t *testing.T) {
	for _, proto := range clientProtocols {
		t.Run(proto.name, func(t *testing.T) { echoConcurrently(t, newEchoClient(t, proto.h2), 20) })
	}
}

func TestClient_关闭空闲连接后协程数回落(t *testing.T) {
	const (
		slack     = 2               // 允许多出的协程数；留着一条空闲连接就会多出三个（客户端读写各一、服务端一）
		waitLimit = 3 * time.Second // 连接关闭是异步的，轮询的上限
	)
	for _, proto := range clientProtocols {
		t.Run(proto.name, func(t *testing.T) {
			c := newEchoClient(t, proto.h2)
			before := runtime.NumGoroutine()
			echoConcurrently(t, c, 4)
			busy := runtime.NumGoroutine()
			c.HTTPClient.CloseIdleConnections()
			settled := waitUntil(waitLimit, func() bool { return runtime.NumGoroutine() <= before+slack })
			t.Logf("协程数 起点=%d 请求结束=%d 关闭空闲连接后=%d", before, busy, runtime.NumGoroutine())
			if !settled {
				t.Fatalf("协程数没有回落: 起点=%d 现在=%d", before, runtime.NumGoroutine())
			}
		})
	}
}

// ─────────────────────────────── 真实连接上的故障 ───────────────────────────────

const (
	// faultTimeout 是故障用例配给客户端的超时；本机一次正常往返只要几毫秒，留足余量又不拖慢整包
	faultTimeout = 300 * time.Millisecond
	// faultSlack 是超时生效后允许的额外耗时，超过它说明结束请求的不是配置的超时
	faultSlack = 2 * time.Second
	// faultFallback 是被测超时失灵时的兜底单次超时：让用例按断言失败，而不是等满默认的 30 秒
	faultFallback = 5 * time.Second
	// unroutedBase 是经代理访问的目标，RFC 5737 文档地址；假代理不会真去连它
	unroutedBase = "https://192.0.2.1"
	// socksHostUnreachable 是 SOCKS5 代理对 CONNECT 回的「主机不可达」（RFC 1928 §6，应答码 4）
	socksHostUnreachable = "\x05\x04\x00\x01\x00\x00\x00\x00\x00\x00"
)

// assertElapsed 断言耗时不超过 limit 加余量；靠超时结束的还不能早于 limit，否则故障没有真的卡住请求。
func assertElapsed(t *testing.T, elapsed, limit time.Duration, byTimeout bool) {
	t.Helper()
	if elapsed > limit+faultSlack {
		t.Fatalf("耗时 %v，超过上限 %v + %v", elapsed, limit, faultSlack)
	}
	if byTimeout && elapsed < limit {
		t.Fatalf("耗时 %v，早于配置的超时 %v，不是超时结束的", elapsed, limit)
	}
}

// assertSendFailure 断言不重试时发送失败的归类：可重试的是记了一次尝试的 *RetryableError，其余是带步骤名的 *errors.Error。
func assertSendFailure(t *testing.T, err error, retryable bool) {
	t.Helper()
	if re, ok := errors.AsType[*kiterrors.RetryableError](err); ok != retryable || (ok && re.Attempts != 1) {
		t.Fatalf("err = %v (%T), want 可重试=%v 且只尝试一次", err, err, retryable)
	}
	if se, ok := errors.AsType[*kiterrors.Error](err); ok == retryable || (ok && se.Op != "interceptor.send_request") {
		t.Fatalf("err = %v (%T), want 不可重试时是 Op=interceptor.send_request 的 *errors.Error", err, err)
	}
}

// isTimeout 报告错误链上最外层的网络错误是否为超时。
func isTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

func TestDo_连接阶段故障按时返回并归类(t *testing.T) {
	const clientTimeout = "Client.Timeout exceeded"
	cases := []struct {
		name      string
		proxy     string              // 代理协议，空表示对端就是目标站
		serve     func(conn net.Conn) // 对端的行为，nil 表示端口没人监听
		conns     int32               // 对端应收到的连接数
		byTimeout bool                // 靠 Options.Timeout 结束
		retryable bool
		text      string // 底层原因的文案
	}{
		{name: "目标端口没人监听", retryable: true, text: "connection refused"},
		{
			name: "目标接受连接后不做 TLS 握手", serve: replyThenHold(),
			conns: 1, byTimeout: true, retryable: true, text: clientTimeout,
		},
		{
			name: "SOCKS5 代理接受连接后不回话", proxy: "socks5", serve: replyThenHold(),
			conns: 1, byTimeout: true, retryable: true, text: clientTimeout,
		},
		{
			name: "SOCKS5 代理的认证方式只回一半", proxy: "socks5", serve: replyThenHold("\x05"),
			conns: 1, byTimeout: true, retryable: true, text: clientTimeout,
		},
		{
			name: "SOCKS5 代理的 CONNECT 结果只回一半", proxy: "socks5",
			serve: replyThenHold("\x05\x00", "\x05\x00\x00\x01"),
			conns: 1, byTimeout: true, retryable: true, text: clientTimeout,
		},
		{
			name: "SOCKS5 代理回一半就断开", proxy: "socks5", serve: replyThenClose("\x05"),
			conns: 1, retryable: true, text: "unexpected EOF",
		},
		{
			name: "SOCKS5 代理不接受任何认证方式", proxy: "socks5", serve: replyThenClose("\x05\xff"),
			conns: 1, text: "no acceptable authentication methods",
		},
		{
			name: "SOCKS5 代理判定账密错误", proxy: "socks5", serve: replyThenClose("\x05\x02", "\x01\x01"),
			conns: 1, text: "username/password authentication failed",
		},
		{name: "SOCKS5 代理端口没人监听", proxy: "socks5", retryable: true, text: "connection refused"},
		{
			name: "SOCKS5 代理回复主机不可达", proxy: "socks5", serve: replyThenClose("\x05\x00", socksHostUnreachable),
			conns: 1, retryable: true, text: "host unreachable",
		},
		{
			name: "HTTP 代理收到 CONNECT 后不回话", proxy: "http", serve: replyThenHold(),
			conns: 1, byTimeout: true, retryable: true, text: clientTimeout,
		},
		{
			name: "HTTP 代理拒绝 CONNECT 的账密", proxy: "http",
			serve: replyThenClose("HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n"),
			conns: 1, text: "Proxy Authentication Required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkFaultCleanup(t)
			peer := newRawServer(t, tc.serve)
			opts := httpx.Options{
				Headers: httpx.StaticHeaders{Base: "https://" + peer.addr},
				Timeout: faultTimeout,
				Retry:   httpx.NoRetry(),
			}
			if tc.proxy != "" {
				opts.Headers = httpx.StaticHeaders{Base: unroutedBase}
				opts.ProxyURL = tc.proxy + "://fake-user:fake-pass@" + peer.addr
			}
			c := newClientWith(t, opts)

			start := time.Now()
			_, err := c.Get(t.Context(), "/x", nil)
			elapsed := time.Since(start)
			t.Logf("耗时=%v 连接数=%d 错误=%T", elapsed, peer.accepted.Load(), err)
			assertElapsed(t, elapsed, faultTimeout, tc.byTimeout)
			assertSendFailure(t, err, tc.retryable)
			if isTimeout(err) != tc.byTimeout || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err = %v, want 超时=%v 且原因含 %q", err, tc.byTimeout, tc.text)
			}
			if got := peer.accepted.Load(); got != tc.conns {
				t.Fatalf("对端收到 %d 条连接, want %d", got, tc.conns)
			}
		})
	}
}

func TestDo_代理拒绝凭据时不重试而目标不可达时重试(t *testing.T) {
	// 与上一个用例的归类对应：凭据错换多少次连接都一样，目标不可达可能只是代理出口的瞬时状态。
	cases := []struct {
		name      string
		proxy     string
		serve     func(conn net.Conn)
		conns     int32 // 代理应收到的连接数，等于尝试次数
		retryable bool
	}{
		{"SOCKS5 代理不接受任何认证方式", "socks5", replyThenClose("\x05\xff"), 1, false},
		{"SOCKS5 代理判定账密错误", "socks5", replyThenClose("\x05\x02", "\x01\x01"), 1, false},
		{
			"HTTP 代理拒绝 CONNECT 的账密", "http",
			replyThenClose("HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n"), 1, false,
		},
		{"SOCKS5 代理回复主机不可达", "socks5", replyThenClose("\x05\x00", socksHostUnreachable), 4, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkFaultCleanup(t)
			peer := newRawServer(t, tc.serve)
			c := newClientWith(t, httpx.Options{
				Headers:  httpx.StaticHeaders{Base: unroutedBase},
				ProxyURL: tc.proxy + "://fake-user:fake-pass@" + peer.addr,
				Timeout:  faultFallback,
				Retry:    httpx.WithRetry(3, time.Millisecond, 0),
			})
			start := time.Now()
			_, err := c.Get(t.Context(), "/x", nil)
			assertElapsed(t, time.Since(start), faultFallback, false)
			t.Logf("连接数=%d 错误=%T", peer.accepted.Load(), err)
			if err == nil {
				t.Fatal("代理没有放行，请求应失败")
			}
			assertProxyFailure(t, err, tc.retryable, tc.conns)
			if got := peer.accepted.Load(); got != tc.conns {
				t.Fatalf("代理收到 %d 条连接, want %d", got, tc.conns)
			}
		})
	}
}

// assertProxyFailure 核对拒绝时的发送错误和可重试错误耗尽时的尝试次数
func assertProxyFailure(t *testing.T, err error, wantRetryable bool, attempts int32) {
	t.Helper()
	re, retryable := errors.AsType[*kiterrors.RetryableError](err)
	se, send := errors.AsType[*kiterrors.Error](err)
	if retryable != wantRetryable || send == wantRetryable || (send && se.Op != "interceptor.send_request") {
		t.Fatalf("代理错误归类不符，错误=%T 应可重试=%v", err, wantRetryable)
	}
	if retryable && re.Attempts != int(attempts) {
		t.Fatalf("错误记录了 %d 次尝试，应为 %d 次", re.Attempts, attempts)
	}
}

func TestDo_TLS握手超时先于单次超时生效(t *testing.T) {
	checkFaultCleanup(t)
	peer := newRawServer(t, replyThenHold())
	tr, err := httpx.NewTransport("")
	if err != nil {
		t.Fatal(err)
	}
	tr.TLSHandshakeTimeout = faultTimeout
	c := newClientWith(t, httpx.Options{
		Headers:   httpx.StaticHeaders{Base: "https://" + peer.addr},
		Timeout:   faultFallback,
		Transport: tr,
		Retry:     httpx.NoRetry(),
	})
	start := time.Now()
	_, err = c.Get(t.Context(), "/x", nil)
	elapsed := time.Since(start)
	t.Logf("耗时=%v err=%v (%T)", elapsed, err, err)
	assertElapsed(t, elapsed, faultTimeout, true)
	assertSendFailure(t, err, true)
	if !isTimeout(err) || !strings.Contains(err.Error(), "TLS handshake timeout") {
		t.Fatalf("err = %v, want TLS 握手超时", err)
	}
}

func TestDo_响应头迟迟不来时按响应头超时返回(t *testing.T) {
	silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	cases := []struct {
		name  string
		h2    bool
		serve func(w http.ResponseWriter, r *http.Request)
	}{
		{name: "HTTP/1.1 一个字节都不回", serve: silent},
		{name: "HTTP/1.1 只回了状态行", serve: func(w http.ResponseWriter, _ *http.Request) {
			conn := hijack(t, w)
			defer func() { _ = conn.Close() }()
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n")
			_, _ = io.Copy(io.Discard, conn) // 等客户端放弃并断开
		}},
		{name: "HTTP/2 不回响应头", h2: true, serve: silent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkFaultCleanup(t)
			srv := startRecording(t, tc.h2, tc.serve)
			c := newClient(t, srv.Server, func(o *httpx.Options) {
				o.Retry = httpx.NoRetry()
				o.Timeout = faultFallback
				o.ResponseHeaderTimeout = faultTimeout
				if tc.h2 {
					o.Transport = trustingTransport(t, srv.Server) // 自带 Transport 时 Options 的响应头超时不生效
					o.Transport.ResponseHeaderTimeout = faultTimeout
				}
			})
			start := time.Now()
			_, err := c.Get(t.Context(), "/x", nil)
			elapsed := time.Since(start)
			t.Logf("耗时=%v err=%v (%T)", elapsed, err, err)
			assertElapsed(t, elapsed, faultTimeout, true)
			assertSendFailure(t, err, true)
			if !isTimeout(err) || !strings.Contains(err.Error(), "timeout awaiting response headers") {
				t.Fatalf("err = %v, want 等响应头超时", err)
			}
			if srv.count() != 1 {
				t.Fatalf("服务端收到 %d 次, want 1", srv.count())
			}
		})
	}
}

// —— 连接复用与服务端断开。

// requestTrace 把服务端收到的请求写成「连接序号 方法 路径」，连接按首次出现的顺序从 1 编号。
func requestTrace(requests []*http.Request) []string {
	var remotes []string
	trace := make([]string, 0, len(requests))
	for _, r := range requests {
		seq := slices.Index(remotes, r.RemoteAddr)
		if seq < 0 {
			seq = len(remotes)
			remotes = append(remotes, r.RemoteAddr)
		}
		trace = append(trace, fmt.Sprintf("%d %s %s", seq+1, r.Method, r.URL.Path))
	}
	return trace
}

// assertTrace 断言服务端收到的请求恰好是 want，不多不少，且落在预期的连接上。
func assertTrace(t *testing.T, srv *recordingServer, want ...string) {
	t.Helper()
	got := requestTrace(srv.all())
	t.Logf("服务端收到 %q", got)
	if !slices.Equal(got, want) {
		t.Fatalf("服务端收到 %q, want %q", got, want)
	}
}

// replayMethods 是断连用例要分开断言的两种请求：标准库只会自动重发前者。
var replayMethods = []struct {
	method string
	body   any
}{
	{http.MethodGet, nil},
	{http.MethodPost, "amount=1"},
}

func TestDo_服务端声明关闭连接后下一次请求换新连接(t *testing.T) {
	for _, m := range replayMethods {
		t.Run(m.method, func(t *testing.T) {
			srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("connection", "close")
				_, _ = w.Write([]byte(r.URL.Path))
			})
			c := newClient(t, srv.Server, func(o *httpx.Options) { o.Retry = httpx.NoRetry() })
			for _, path := range []string{"/first", "/second"} {
				got, err := c.Do(t.Context(), httpx.RequestSpec{Method: m.method, Path: path, Body: m.body})
				if err != nil || string(got) != path {
					t.Fatalf("%s: body=%q err=%v", path, got, err)
				}
			}
			assertTrace(t, srv, "1 "+m.method+" /first", "2 "+m.method+" /second")
		})
	}
}

func TestDo_空闲连接被服务端关掉后下一次请求换新连接(t *testing.T) {
	for _, m := range replayMethods {
		t.Run(m.method, func(t *testing.T) {
			checkFaultCleanup(t)
			idle := make(chan struct{})    // 第一次请求已返回，连接回到空闲池
			dropped := make(chan struct{}) // 客户端发现服务端断开，也关掉了自己这一端
			srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/first" {
					_, _ = w.Write([]byte("again"))
					return
				}
				conn := hijack(t, w)
				defer close(dropped)
				defer func() { _ = conn.Close() }()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
				<-idle
				_ = conn.CloseWrite()
				_, _ = io.Copy(io.Discard, conn)
			})
			c := newClient(t, srv.Server, func(o *httpx.Options) { o.Retry = httpx.NoRetry() })
			got, err := c.Get(t.Context(), "/first", nil)
			close(idle)
			if err != nil || string(got) != "ok" {
				t.Fatalf("第一次请求 body=%q err=%v", got, err)
			}
			select {
			case <-dropped:
			case <-time.After(faultSlack):
				t.Fatal("服务端断开后，客户端没有关闭空闲连接")
			}

			start := time.Now()
			got, err = c.Do(t.Context(), httpx.RequestSpec{Method: m.method, Path: "/second", Body: m.body})
			assertElapsed(t, time.Since(start), c.HTTPClient.Timeout, false)
			if err != nil || string(got) != "again" {
				t.Fatalf("第二次请求 body=%q err=%v", got, err)
			}
			assertTrace(t, srv, "1 GET /first", "2 "+m.method+" /second")
		})
	}
}

func TestDo_复用的连接收到请求后断开时只有GET自动重发(t *testing.T) {
	// 空闲连接的关闭与新请求赛跑时，服务端可能已经处理过请求；本库不重试时，会不会重发只由标准库决定。
	get := httpx.RequestSpec{Path: "/again"}
	post := httpx.RequestSpec{Method: http.MethodPost, Path: "/again", Body: "amount=1"}
	cases := []struct {
		name  string
		spec  httpx.RequestSpec
		reset bool // 断开方式：true 为 RST，false 为 FIN
		want  []string
		ok    bool
	}{
		{
			name: "GET 遇到 FIN", spec: get,
			want: []string{"1 GET /first", "1 GET /again", "2 GET /again"}, ok: true,
		},
		{
			name: "GET 遇到 RST", spec: get, reset: true,
			want: []string{"1 GET /first", "1 GET /again", "2 GET /again"}, ok: true,
		},
		{
			name: "POST 遇到 FIN", spec: post,
			want: []string{"1 GET /first", "1 POST /again"},
		},
		{
			name: "POST 遇到 RST", spec: post, reset: true,
			want: []string{"1 GET /first", "1 POST /again"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkFaultCleanup(t)
			var cut atomic.Bool
			srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/first" || cut.Swap(true) {
					_, _ = w.Write([]byte("ok"))
					return
				}
				conn := hijack(t, w)
				if tc.reset {
					_ = conn.SetLinger(0)
				}
				_ = conn.Close()
			})
			c := newClient(t, srv.Server, func(o *httpx.Options) { o.Retry = httpx.NoRetry() })
			if _, err := c.Get(t.Context(), "/first", nil); err != nil {
				t.Fatalf("第一次请求失败: %v", err)
			}
			start := time.Now()
			got, err := c.Do(t.Context(), tc.spec)
			assertElapsed(t, time.Since(start), c.HTTPClient.Timeout, false)
			t.Logf("body=%q err=%v (%T)", got, err, err)
			assertTrace(t, srv, tc.want...)
			if (err == nil) != tc.ok || (string(got) == "ok") != tc.ok {
				t.Fatalf("body=%q err=%v, want 成功=%v", got, err, tc.ok)
			}
			if _, retryable := errors.AsType[*kiterrors.RetryableError](err); retryable == tc.ok {
				t.Fatalf("err = %v (%T), want 失败时是 *RetryableError", err, err)
			}
		})
	}
}

// —— HTTP/2 的连接级与流级故障。

func TestDo_HTTP2收到GOAWAY后下一次请求换新连接(t *testing.T) {
	for _, m := range replayMethods {
		t.Run(m.method, func(t *testing.T) {
			srv := newH2RecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/first" {
					w.Header().Set("connection", "close") // 标准库的 HTTP/2 服务端据此发 GOAWAY
				}
				_, _ = w.Write([]byte(r.Proto + r.URL.Path))
			})
			c := newClient(t, srv.Server, func(o *httpx.Options) {
				o.Transport = trustingTransport(t, srv.Server)
				o.Retry = httpx.NoRetry()
			})
			for _, path := range []string{"/first", "/second"} {
				got, err := c.Do(t.Context(), httpx.RequestSpec{Method: m.method, Path: path, Body: m.body})
				if err != nil || string(got) != "HTTP/2.0"+path {
					t.Fatalf("%s: body=%q err=%v", path, got, err)
				}
			}
			assertTrace(t, srv, "1 "+m.method+" /first", "2 "+m.method+" /second")
		})
	}
}

// TestDo_HTTP2对端发过GOAWAY再断开不重发 GOAWAY 声明已收到第一个请求，重发可能让写请求执行两遍；没发 GOAWAY 的照旧重试。
func TestDo_HTTP2对端发过GOAWAY再断开不重发(t *testing.T) {
	// 错误码见 RFC 9113 §7
	const (
		noError         = 0x0
		protocolError   = 0x1
		enhanceYourCalm = 0xb
	)
	cases := []struct {
		name      string
		goAway    string // 断开之前发的 GOAWAY 帧，空表示直接断开
		retryable bool
		sent      int32  // 响应头之前断开时服务端应收到的次数；沿用 newClient 的三次重试
		text      string // 底层原因的文案
	}{
		{"没发 GOAWAY 直接断开", "", true, 4, "unexpected EOF"},
		{"GOAWAY 不带错误码", h2GoAway(noError, ""), false, 1, "ErrCode=NO_ERROR"},
		{"GOAWAY 带 PROTOCOL_ERROR", h2GoAway(protocolError, ""), false, 1, "ErrCode=PROTOCOL_ERROR"},
		{"GOAWAY 带 ENHANCE_YOUR_CALM", h2GoAway(enhanceYourCalm, "too_many_pings"), false, 1, "ErrCode=ENHANCE_YOUR_CALM"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"，响应头之前", func(t *testing.T) {
			srv, received := newRawH2Server(t, tc.goAway)
			c := newClient(t, srv, func(o *httpx.Options) { o.Transport = trustingTransport(t, srv) })

			_, err := c.PostForm(t.Context(), "/x", "amount=1")
			t.Logf("服务端收到 %d 次 err=%v (%T)", received.Load(), err, err)
			if err == nil || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err = %v, want 原因含 %q", err, tc.text)
			}
			if _, ok := errors.AsType[*kiterrors.RetryableError](err); ok != tc.retryable {
				t.Fatalf("err = %v (%T), want 可重试=%v", err, err, tc.retryable)
			}
			if got := received.Load(); got != tc.sent {
				t.Fatalf("服务端收到 %d 次, want %d", got, tc.sent)
			}
		})
		t.Run(tc.name+"，正文中途", func(t *testing.T) {
			srv, received := newRawH2Server(t, h2PartialResponse+tc.goAway)
			c := newClient(t, srv, func(o *httpx.Options) { o.Transport = trustingTransport(t, srv) })

			body, err := c.PostForm(t.Context(), "/x", "amount=1")
			t.Logf("服务端收到 %d 次 body=%q err=%v (%T)", received.Load(), body, err, err)
			if err == nil || body != nil || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("body=%q err=%v, want 没有正文且原因含 %q", body, err, tc.text)
			}
			_, retryable := errors.AsType[*kiterrors.RetryableError](err)
			_, readFailed := errors.AsType[*httpx.ReadResponseBodyError](err)
			if retryable != tc.retryable || readFailed == tc.retryable {
				t.Fatalf("err = %v (%T), want 可重试=%v，否则是 *ReadResponseBodyError", err, err, tc.retryable)
			}
			if got := received.Load(); got != 1 {
				t.Fatalf("服务端收到 %d 次, want 1（读体失败不在本次调用内重发）", got)
			}
		})
	}
}

func TestDo_HTTP2单条流被重置时不重发且不影响同连接的其它流(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		assert func(t *testing.T, err error)
	}{
		{"响应头之前重置", "/reset", func(t *testing.T, err error) { assertSendFailure(t, err, false) }},
		{"响应体中途重置", "/reset-body", func(t *testing.T, err error) {
			if _, ok := errors.AsType[*httpx.ReadResponseBodyError](err); !ok {
				t.Fatalf("err = %v (%T), want *ReadResponseBodyError", err, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			srv := newH2RecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/slow":
					close(started)
					<-release
					_, _ = w.Write([]byte("slow done"))
				case "/reset-body":
					_, _ = w.Write([]byte("partial"))
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler) // 标准库据此发 RST_STREAM(INTERNAL_ERROR)
				default:
					panic(http.ErrAbortHandler)
				}
			})
			// 沿用 newClient 的三次重试：不可重试的归类要靠「没有重发」证明。
			c := newClient(t, srv.Server, func(o *httpx.Options) { o.Transport = trustingTransport(t, srv.Server) })

			type result struct {
				body []byte
				err  error
			}
			slow := make(chan result, 1)
			go func() {
				body, err := c.Get(t.Context(), "/slow", nil)
				slow <- result{body, err}
			}()
			<-started
			_, err := c.PostForm(t.Context(), tc.path, "amount=1")
			close(release)
			other := <-slow
			t.Logf("被重置的流 err=%v (%T)；另一条流 body=%q err=%v", err, err, other.body, other.err)
			if err == nil || !strings.Contains(err.Error(), "INTERNAL_ERROR") {
				t.Fatalf("err = %v, want 带上对端的 INTERNAL_ERROR", err)
			}
			tc.assert(t, err)
			if other.err != nil || string(other.body) != "slow done" {
				t.Fatalf("同连接的另一条流 body=%q err=%v, want slow done", other.body, other.err)
			}
			assertTrace(t, srv, "1 GET /slow", "1 POST "+tc.path)
		})
	}
}
