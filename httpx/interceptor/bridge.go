package interceptor

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/japansms40-web/gohttpkit/httpx"
)

type bridgeInterceptor struct{}

// NewBridgeInterceptor 每次尝试重建 *http.Request 并构建/过滤请求头（OkHttp BridgeInterceptor 对位）。
// 给默认链：必须位于 retry 之内，否则重试时用的是过期的头（比如已经轮转过的 token）。
// 输入：无。返回可放入链的 Interceptor。
func NewBridgeInterceptor() httpx.Interceptor { return &bridgeInterceptor{} }

// Intercept 重建 HTTPReq、构头、过滤后再 Proceed。
// 输入 ch：写入 Request.HTTPReq；不改 Client。
// 返回：建请求失败 → *httpx.CreateHTTPRequestError（服务器计数为 0）；
// BuildHeaders 返回 nil → *httpx.NilBuildHeadersError；否则是内层 Proceed 的结果。
func (i *bridgeInterceptor) Intercept(ch *httpx.Chain) (*httpx.Response, error) {
	req := ch.Request()
	c := ch.Client()

	var reqBody io.Reader
	if len(req.Body) > 0 {
		reqBody = bytes.NewReader(req.Body)
	}

	httpReq, err := http.NewRequestWithContext(req.Ctx, req.Method, req.FullURL, reqBody)
	if err != nil {
		return nil, &httpx.CreateHTTPRequestError{Method: req.Method, Err: err}
	}

	built := c.Headers().BuildHeaders(req.Ctx)
	if built == nil {
		return nil, &httpx.NilBuildHeadersError{ProviderType: fmt.Sprintf("%T", c.Headers())}
	}

	allHeaders := make(map[string]string, len(built)+2)
	for k, v := range built {
		allHeaders[strings.ToLower(k)] = v
	}

	if !c.Options().DisableOriginReferer {
		origin, referer := httpx.BuildOriginAndReferer(req.BaseURL, refererPath(req.Path))
		allHeaders[httpx.HeaderOrigin] = origin
		allHeaders[httpx.HeaderReferer] = referer
	}

	strict := req.HeaderWhitelist != nil
	final := allHeaders
	if strict {
		final = httpx.FilterHeadersByWhitelist(allHeaders, req.HeaderWhitelist)
		lowerHeaderNames(final)
	}

	for key, value := range req.ExtraHeaders {
		if value == "" {
			continue
		}
		final[strings.ToLower(key)] = value
	}

	applySpecialHeaders(httpReq, final, strict)

	for key, value := range final {
		httpReq.Header[key] = []string{value}
	}

	req.HTTPReq = httpReq
	return ch.Proceed()
}

// refererPath 返回拼进 referer 的路径部分。
// 输入 path：Request.Path，相对路径或绝对 URL，可能自带查询串。
// 返回：相对路径去掉第一个 ? 或 # 起的部分，查询参数可能含令牌，不随 referer 外发；
// 绝对 URL → 空串，referer 只剩发起站点，否则会拼成两个 URL 相连。
func refererPath(path string) string {
	if u, err := url.Parse(path); err == nil && u.IsAbs() {
		return ""
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		return path[:i]
	}
	return path
}

// lowerHeaderNames 把 headers 的头名就地统一成小写。
// 给 bridge 的严格白名单分支：过滤结果保留白名单里的写法，而后面的附加头合并与特殊头处理只认小写，
// 不统一会把同一个头发两份，或让 Host / Content-Length 覆盖静默失效。
// 输入 headers：会被改写；头名全小写时不改也不分配内存。
// 返回：无。同一个头有多种写法时小写写法优先，其余取字典序第一个，不随 map 遍历顺序变化。
func lowerHeaderNames(headers map[string]string) {
	var mixed []string
	for name := range headers {
		if name != strings.ToLower(name) {
			mixed = append(mixed, name)
		}
	}
	slices.Sort(mixed)
	for _, name := range mixed {
		lower := strings.ToLower(name)
		if _, exists := headers[lower]; !exists {
			headers[lower] = headers[name]
		}
		delete(headers, name)
	}
}

// applySpecialHeaders 处理标准库特殊对待的头，使「全小写写头」在 HTTP/1.1 与 HTTP/2 下
// 都产生同一份、且不重复的线上字节。
// 给 bridge：final 里被本函数消化掉的条目会被删除。
func applySpecialHeaders(httpReq *http.Request, final map[string]string, strict bool) {
	if v, ok := final[httpx.HeaderHost]; ok {
		httpReq.Host = v
		delete(final, httpx.HeaderHost)
	}
	if v, ok := final[httpx.HeaderContentLength]; ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			httpReq.ContentLength = n
		}
		delete(final, httpx.HeaderContentLength)
	}
	_, hasUA := final[httpx.HeaderUserAgent]
	if hasUA || strict {
		httpReq.Header[httpx.HeaderUserAgentCanonical] = []string{""}
	}
}
