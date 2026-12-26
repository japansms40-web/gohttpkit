package interceptor_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/httpx/interceptor"
)

func TestTransactionInterceptor_sink为nil与出错不回调(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.Interceptors = httpx.Prepend(interceptor.DefaultChain(), interceptor.NewTransactionInterceptor(nil))
	})
	if _, err := c.Get(t.Context(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("sink=nil ok")

	var called int
	c2 := newClientWith(t, httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://x.example"},
		Interceptors: httpx.Interceptors{
			interceptor.NewTransactionInterceptor(func(*httpx.Transaction) { called++ }),
			httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) { return nil, errors.New("boom") }),
		},
	})
	_, err := c2.Get(t.Context(), "/x", nil)
	t.Logf("resp=nil err=%v called=%d", err, called)
	if err == nil {
		t.Fatal("want error")
	}
	if called != 0 {
		t.Fatal("resp 为 nil 时不该回调")
	}
}

func TestTransaction_成功sink字段与Clone隔离(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-server", "kit")
		w.Header().Add("set-cookie", "a=1")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("created"))
	})
	var txn *httpx.Transaction
	var liveHeader http.Header
	c := newClient(t, srv.Server, func(o *httpx.Options) {
		o.Transport = &http.Transport{}
		o.ProxyURL = "socks5://gw.example:1080"
		o.ExitIP = "203.0.113.10"
		o.ASN = "AS64500"
		o.Interceptors = httpx.Prepend(interceptor.DefaultChain(),
			interceptor.NewTransactionInterceptor(func(tx *httpx.Transaction) { txn = tx }),
			httpx.InterceptorFunc(func(ch *httpx.Chain) (*httpx.Response, error) {
				resp, err := ch.Proceed()
				if resp != nil {
					liveHeader = resp.Header
				}
				return resp, err
			}))
	})
	if _, err := c.PostForm(t.Context(), "/create", "a=1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(liveHeader.Values("X-Server"), []string{"kit"}) {
		t.Fatal("未捕获原始响应头，无法验证快照隔离")
	}
	// 直接改值切片才能检出只复制了 map 的浅拷贝
	liveHeader.Values("X-Server")[0] = "mutated-after-sink"
	liveHeader.Set("X-Server", "replaced-after-sink")
	if txn == nil {
		t.Fatal("成功路径 sink 必须回调")
	}
	t.Logf("方法=%s 状态=%d 请求字节=%d 响应字节=%d 耗时=%dms",
		txn.Method, txn.Status, txn.ReqBodyLen, txn.RespBodyLen, txn.DurationMS)
	if txn.Method != http.MethodPost || txn.Status != http.StatusCreated {
		t.Fatalf("method/status = %s/%d", txn.Method, txn.Status)
	}
	if txn.ReqBody != "a=1" || txn.ReqBodyLen != 3 {
		t.Fatalf("ReqBody=%q len=%d", txn.ReqBody, txn.ReqBodyLen)
	}
	if txn.RespBody != "created" || txn.RespBodyLen != 7 {
		t.Fatalf("RespBody=%q len=%d", txn.RespBody, txn.RespBodyLen)
	}
	if txn.Proxy != "socks5://gw.example:1080" || txn.ExitIP != "203.0.113.10" || txn.ASN != "AS64500" {
		t.Fatal("出口元数据与客户端配置不一致")
	}
	if txn.DurationMS < 0 {
		t.Fatalf("DurationMS=%d", txn.DurationMS)
	}
	gotServer := ""
	for k, vs := range txn.RespHeaders {
		if strings.EqualFold(k, "x-server") && len(vs) > 0 {
			gotServer = vs[0]
		}
	}
	if gotServer != "kit" {
		t.Fatalf("后续改响应头污染了快照，X-Server=%q", gotServer)
	}
}
