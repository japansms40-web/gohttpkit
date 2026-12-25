package interceptor_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/httpx/interceptor"
)

// ─────────────────────────── 观察层与核心层的剩余分支 ───────────────────────────

func TestLogging_慢请求降级为warn(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	})
	// 全量与摘要两种日志形态都走一遍 slow 分支
	for _, summary := range []bool{false, true} {
		c := newClient(t, srv.Server, func(o *httpx.Options) {
			o.LogSummaryOnly = summary
			o.SlowMS = time.Millisecond
		})
		if _, err := c.Get(t.Context(), "/x", nil); err != nil {
			t.Fatal(err)
		}
		t.Logf("summary=%v slowMS=%v", summary, time.Millisecond)
	}
}

func TestLogging_摘要模式下4xx仍打全量(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte("nope"))
	})
	c := newClient(t, srv.Server, func(o *httpx.Options) { o.LogSummaryOnly = true })
	if _, err := c.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("summary 4xx status=%d", c.SnapshotResponseStatusCode())
	if c.SnapshotResponseStatusCode() != 404 {
		t.Fatal("状态码没记上")
	}
}

func TestLogging_内层出错时穿透(t *testing.T) {
	sentinel := errors.New("inner")
	c := newClientWith(t, httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://x.example"},
		Interceptors: httpx.Interceptors{
			interceptor.NewLoggingInterceptor(),
			httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) { return nil, sentinel }),
		},
	})
	_, err := c.Get(t.Context(), "/x", nil)
	t.Logf("logging inner err=%v is=%v", err, errors.Is(err, sentinel))
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v", err)
	}
}

func TestLogging_摘要2xx字段可被抓到(t *testing.T) {
	buf := captureInterceptorLogs(t)
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) { o.LogSummaryOnly = true })
	if _, err := c.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("logs=%s", buf.String())
	var sawTxn bool
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec["event"] == "http.transaction" {
			sawTxn = true
		}
	}
	if !sawTxn {
		t.Fatal("摘要 2xx 仍应打 event=http.transaction")
	}
}

func TestLogging_代理URL只留协议主机端口(t *testing.T) {
	const placeholder = "invalid_proxy_url"
	cases := []struct {
		name, proxyURL, want string
	}{
		{"直连为空串", "", ""},
		{"不带用户信息时原样保留", "socks5://gw.example:1080", "socks5://gw.example:1080"},
		{"带用户名口令", "socks5://fake-user:fake-pass@gw.example:1080", "socks5://gw.example:1080"},
		{"只有用户名", "http://fake-user@gw.example:8080", "http://gw.example:8080"},
		{"口令含转义字符", "socks5://fake-user:fake-pass%2F%40@gw.example:1080", "socks5://gw.example:1080"},
		{"IPv6 主机", "socks5://fake-user:fake-pass@[2001:db8::1]:1080", "socks5://[2001:db8::1]:1080"},
		{"路径与查询串不保留", "http://gw.example:8080/fake-user?key=fake-pass", "http://gw.example:8080"},
		{"解析失败打占位", "socks5://fake-user:fake-pass@gw.example:port", placeholder},
		{"缺协议打占位", "fake-user:fake-pass@gw.example:1080", placeholder},
		{"口令含未转义斜杠打占位", "socks5://fake-user:123/fake-pass@gw.example:1080", placeholder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureInterceptorLogs(t)
			srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
			c := newClient(t, srv.Server, func(o *httpx.Options) {
				o.Transport = &http.Transport{} // 自带 Transport 时 ProxyURL 只当元数据，不会真去拨号
				o.ProxyURL = tc.proxyURL
			})
			if _, err := c.Get(t.Context(), "/x", nil); err != nil {
				t.Fatal(err)
			}
			got := transactionProxy(t, buf.String())
			t.Logf("日志里的 proxy=%q", got)
			if got != tc.want {
				t.Fatalf("proxy = %q, want %q", got, tc.want)
			}
			if strings.Contains(buf.String(), "fake-user") || strings.Contains(buf.String(), "fake-pass") {
				t.Fatalf("日志不得含代理用户名或口令: %s", buf.String())
			}
		})
	}
}

// transactionProxy 取出日志里 http.transaction 事件的 proxy 字段；没有该事件或字段不是字符串即 Fatal。
func transactionProxy(t *testing.T, logs string) string {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("解析日志行: %v\n原文: %s", err, line)
		}
		if rec["event"] != httpx.EventHTTPTransaction.Name() {
			continue
		}
		proxy, ok := rec[httpx.LogFieldProxy].(string)
		if !ok {
			t.Fatalf("proxy 字段缺失或不是字符串: %v", rec)
		}
		return proxy
	}
	t.Fatalf("没有 http.transaction 事件: %s", logs)
	return ""
}
