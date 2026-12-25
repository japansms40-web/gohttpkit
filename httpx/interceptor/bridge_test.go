package interceptor_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/httpx/interceptor"
)

func TestBridge_创建请求失败(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, nil)
	_, err := c.Do(t.Context(), httpx.RequestSpec{Method: "BAD METHOD", Path: "/x"})
	var cre *httpx.CreateHTTPRequestError
	if !errors.As(err, &cre) || cre.Method != "BAD METHOD" || cre.Err == nil {
		t.Fatalf("err = %v (%T), want *CreateHTTPRequestError Method=BAD METHOD", err, err)
	}
	t.Logf("CreateHTTPRequestError Method=%q unwrap=%v", cre.Method, cre.Err)
	if srv.count() != 0 {
		t.Fatal("请求都没建出来，不该发出去")
	}
}

type nilHeaders struct{ base string }

func (n nilHeaders) BuildHeaders(context.Context) map[string]string { return nil }

func (n nilHeaders) BaseURL() string { return n.base }

// 与 httpx/characterization_test.go 的 TestBuildHeaders返回nil时请求不发出 重复是有意的：
// 本条是 bridge 拦截器的单元测试，那条是整个 Client 的行为锚点。
//
//goland:noinspection DuplicatedCode
func TestBridge_构头返回nil不发请求(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.Headers = httpx.HeaderProviderFunc{Base: srv.URL, Build: func(context.Context) map[string]string { return nil }}
	})
	_, err := c.Get(t.Context(), "/x", nil)
	assertNilBuildHeaders(t, err, "httpx.HeaderProviderFunc")
	if srv.count() != 0 {
		t.Fatal("构头失败时不应发出网络请求")
	}
}

func TestBridge_自定义Provider构头nil带类型名(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.Headers = nilHeaders{base: srv.URL}
	})
	_, err := c.Get(t.Context(), "/x", nil)
	assertNilBuildHeaders(t, err, "interceptor_test.nilHeaders")
	if srv.count() != 0 {
		t.Fatal("构头失败时不应发出网络请求")
	}
}

func TestBridge_POST体与白名单与空ExtraHeaders(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.Interceptors = interceptor.DefaultChain()
	})
	_, err := c.Do(t.Context(), httpx.RequestSpec{
		Method:          http.MethodPost,
		Path:            "/x",
		Body:            []byte("hello!!"),
		HeaderWhitelist: map[string]string{"accept": "", "content-length": "7"},
		ExtraHeaders:    map[string]string{"x-skip": "", "x-keep": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-srv.mu
	last := srv.requests[len(srv.requests)-1]
	gotBody := srv.bodies[len(srv.bodies)-1]
	srv.mu <- struct{}{}
	t.Logf("method=%s body=%q cl=%d ua=%q accept=%q skip=%q keep=%q origin=%q",
		last.Method, gotBody, last.ContentLength, last.Header.Get("user-agent"), last.Header.Get("accept"),
		last.Header.Get("x-skip"), last.Header.Get("x-keep"), last.Header.Get("origin"))
	if last.Method != http.MethodPost || string(gotBody) != "hello!!" {
		t.Fatalf("POST 体没发出: method=%s body=%q", last.Method, gotBody)
	}
	if last.ContentLength != 7 {
		t.Fatalf("合法 content-length 应写入 Request.ContentLength，got %d", last.ContentLength)
	}
	if ua := last.Header.Get("User-Agent"); ua != "" && ua != "kit-test/1.0" {
		// 严格模式应抑制 Go 默认 UA（Go-http-client/1.1）
		if strings.Contains(ua, "Go-http-client") {
			t.Fatalf("严格白名单泄漏了 Go 默认 UA: %q", ua)
		}
	}
	if last.Header.Get("x-skip") != "" {
		t.Fatal("ExtraHeaders 空值应跳过")
	}
	if last.Header.Get("x-keep") != "1" {
		t.Fatalf("x-keep=%q", last.Header.Get("x-keep"))
	}
}

func TestBridge_DisableOriginReferer不注入(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.DisableOriginReferer = true
	})
	if _, err := c.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	<-srv.mu
	last := srv.requests[len(srv.requests)-1]
	srv.mu <- struct{}{}
	t.Logf("origin=%q referer=%q", last.Header.Get("origin"), last.Header.Get("referer"))
	if last.Header.Get("origin") != "" || last.Header.Get("referer") != "" {
		t.Fatal("DisableOriginReferer 后不应注入 origin/referer")
	}
}

func TestApplySpecialHeaders_host头消化(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) { o.Interceptors = interceptor.DefaultChain() })
	_, err := c.Do(t.Context(), httpx.RequestSpec{
		Path:         "/x",
		ExtraHeaders: map[string]string{"host": "custom.example.test", "content-length": "not-a-number"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 取服务器实际收到的请求，Host 应被 applySpecialHeaders 写进 Request.Host。
	<-srv.mu
	last := srv.requests[len(srv.requests)-1]
	srv.mu <- struct{}{}
	t.Logf("服务器收到 Host=%q（非法 content-length 已被静默丢弃、不崩）", last.Host)
	if last.Host != "custom.example.test" {
		t.Fatalf("Host=%q，应被 host 头覆盖为 custom.example.test", last.Host)
	}
}

// bridgedRequest 只跑 bridge、不出网，返回它交给终端的 *http.Request。
func bridgedRequest(t *testing.T, spec httpx.RequestSpec) *http.Request {
	t.Helper()
	var got *http.Request
	c := newClientWith(t, httpx.Options{
		Headers: httpx.StaticHeaders{
			Base:    "https://api.example.com",
			Headers: map[string]string{"accept": "application/json", "cookie": "built"},
		},
		Interceptors: httpx.Interceptors{
			interceptor.NewBridgeInterceptor(),
			httpx.InterceptorFunc(func(ch *httpx.Chain) (*httpx.Response, error) {
				got = ch.Request().HTTPReq
				return &httpx.Response{StatusCode: http.StatusOK}, nil
			}),
		},
	})
	if _, err := c.Do(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestBridge_referer按Path形态构建(t *testing.T) {
	cases := []struct {
		name, path, want string
	}{
		{"相对路径拼在发起站点后", "/v1/x", "https://api.example.com/v1/x"},
		{"相对路径自带查询串时去掉", "/v1/x?token=a&n=1", "https://api.example.com/v1/x"},
		{"相对路径只有片段时去掉", "/v1/x#frag?a=1", "https://api.example.com/v1/x"},
		{"相对路径只有查询串时等于发起站点", "?a=1", "https://api.example.com"},
		{"绝对 URL 时只有发起站点", "https://other.example.com/x", "https://api.example.com"},
		{"绝对 URL 带查询串时只有发起站点", "https://other.example.com/x?a=1", "https://api.example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := bridgedRequest(t, httpx.RequestSpec{Path: tc.path}).Header
			// 按小写原样取值，不用 Get：发头契约是小写键，规范写法取不到
			for name, want := range map[string]string{"origin": "https://api.example.com", "referer": tc.want} {
				got := header[name]
				t.Logf("%s=%q", name, got)
				if !reflect.DeepEqual(got, []string{want}) {
					t.Fatalf("%s = %q, want %q", name, got, want)
				}
			}
		})
	}
}

// FuzzBridgeReferer 对抗任意 Request.Path。建不出请求的输入允许报错，发得出去的都要满足不变量：
// referer 不含 ? 与 #；以发起站点开头；站点之后的部分只会是 Path 去掉第一个 ? 或 # 起的内容，
// 或者 Path 是绝对 URL 时的空串；origin 恒为发起站点。
func FuzzBridgeReferer(f *testing.F) {
	const base = "https://api.example.com"
	for _, path := range []string{
		"", "/v1/x", "/v1/x?token=a", "/v1/x#frag?a=1", "?a=1", "#", "//other.example/x?t=1", "/a%3Fb%23c",
		"https://other.example/x?token=a", "HTTPS://u:p@other.example#t", "https://other.example/%zz?token=a", "a:b?c",
	} {
		f.Add(path)
	}
	var sent map[string][]string // 发头契约是小写键，按普通 map 取，不走规范写法
	c, err := httpx.New(httpx.Options{
		Headers: httpx.StaticHeaders{Base: base},
		Interceptors: httpx.Interceptors{
			interceptor.NewBridgeInterceptor(),
			httpx.InterceptorFunc(func(ch *httpx.Chain) (*httpx.Response, error) {
				sent = ch.Request().HTTPReq.Header
				return &httpx.Response{StatusCode: http.StatusOK}, nil
			}),
		},
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, path string) {
		if _, err := c.Get(t.Context(), path, nil); err != nil {
			if _, ok := errors.AsType[*httpx.CreateHTTPRequestError](err); !ok {
				t.Fatalf("path=%q err=%v (%T), want *CreateHTTPRequestError", path, err, err)
			}
			return
		}
		origin, referer := sent["origin"], sent["referer"]
		if !reflect.DeepEqual(origin, []string{base}) || len(referer) != 1 {
			t.Fatalf("path=%q origin=%q referer=%q", path, origin, referer)
		}
		rest, ok := strings.CutPrefix(referer[0], base)
		if !ok || strings.ContainsAny(referer[0], "?#") {
			t.Fatalf("path=%q referer=%q 不以发起站点开头，或带出了查询、片段", path, referer[0])
		}
		if u, parseErr := url.Parse(path); parseErr == nil && u.IsAbs() {
			if rest != "" {
				t.Fatalf("path=%q 是绝对 URL，referer 应只有发起站点，got %q", path, referer[0])
			}
			return
		}
		if tail, ok := strings.CutPrefix(path, rest); !ok || (tail != "" && !strings.ContainsAny(tail[:1], "?#")) {
			t.Fatalf("path=%q referer 的路径是 %q，与查询之前的部分不一致", path, rest)
		}
	})
}

func TestBridge_白名单头名统一成小写(t *testing.T) {
	const baseHost = "api.example.com"
	cases := []struct {
		name       string
		whitelist  map[string]string
		extra      map[string]string
		wantHeader http.Header // 不含抑制默认 UA 用的空 User-Agent
		wantHost   string
		wantLength int64
	}{
		{
			name:       "全小写白名单不受影响",
			whitelist:  map[string]string{"accept": "", "cookie": "fixed"},
			wantHeader: http.Header{"accept": {"application/json"}, "cookie": {"fixed"}},
			wantHost:   baseHost,
		},
		{
			name:       "大写白名单取构建值",
			whitelist:  map[string]string{"Cookie": ""},
			wantHeader: http.Header{"cookie": {"built"}},
			wantHost:   baseHost,
		},
		{
			name:       "大写白名单加小写附加头只发附加值",
			whitelist:  map[string]string{"Cookie": ""},
			extra:      map[string]string{"cookie": "new"},
			wantHeader: http.Header{"cookie": {"new"}},
			wantHost:   baseHost,
		},
		{
			name:       "大小写两种写法并存时小写优先",
			whitelist:  map[string]string{"Cookie": "upper", "cookie": "lower"},
			wantHeader: http.Header{"cookie": {"lower"}},
			wantHost:   baseHost,
		},
		{
			name:       "多种大写写法并存时取字典序第一个",
			whitelist:  map[string]string{"Cookie": "second", "COOKIE": "first"},
			wantHeader: http.Header{"cookie": {"first"}},
			wantHost:   baseHost,
		},
		{
			name:       "大写 Host 改写请求的 Host",
			whitelist:  map[string]string{"Host": "virtual.example.com"},
			wantHeader: http.Header{},
			wantHost:   "virtual.example.com",
		},
		{
			name:       "大写 Content-Length 写入请求长度",
			whitelist:  map[string]string{"Content-Length": "5"},
			wantHeader: http.Header{},
			wantHost:   baseHost,
			wantLength: 5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := bridgedRequest(t, httpx.RequestSpec{Path: "/x", HeaderWhitelist: tc.whitelist, ExtraHeaders: tc.extra})
			t.Logf("header=%v host=%q length=%d", got.Header, got.Host, got.ContentLength)
			if ua := got.Header["User-Agent"]; !reflect.DeepEqual(ua, []string{""}) {
				t.Fatalf("严格白名单应写空 User-Agent 抑制默认值，got %q", ua)
			}
			header := got.Header.Clone()
			delete(header, "User-Agent")
			if !reflect.DeepEqual(header, tc.wantHeader) {
				t.Fatalf("header = %v, want %v", header, tc.wantHeader)
			}
			if got.Host != tc.wantHost || got.ContentLength != tc.wantLength {
				t.Fatalf("host=%q length=%d, want %q / %d", got.Host, got.ContentLength, tc.wantHost, tc.wantLength)
			}
		})
	}
}
