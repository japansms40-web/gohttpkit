package interceptor_test

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	kiterrors "github.com/japansms40-web/gohttpkit/errors"
	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/httpx/interceptor"
	"github.com/klauspost/compress/zstd"
)

func TestBodyDecode_Raw为nil时原样放过(t *testing.T) {
	// 回放层 / 自定义终端可能已经把 Body 填好了，此时解压层无事可做。
	c := newClientWith(t, httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://x.example"},
		Interceptors: httpx.Interceptors{
			interceptor.NewBodyDecodeInterceptor(),
			httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
				return &httpx.Response{StatusCode: 200, Header: http.Header{}, Body: []byte("replayed")}, nil
			}),
		},
	})
	body, err := c.Get(t.Context(), "/x", nil)
	t.Logf("raw=nil body=%q err=%v", body, err)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "replayed" {
		t.Fatalf("body = %q", body)
	}
}

func TestBodyDecode_压缩流损坏时报错(t *testing.T) {
	t.Run("gzip", func(t *testing.T) {
		srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-encoding", "gzip")
			_, _ = w.Write([]byte("this is not compressed at all"))
		})
		c := newClient(t, srv.Server, nil)
		_, err := c.Get(t.Context(), "/x", nil)
		var ce *httpx.ContentEncodingError
		if !errors.As(err, &ce) || ce.Encoding != httpx.EncodingGzip {
			t.Fatalf("err = %v (%T), want *ContentEncodingError Encoding=gzip", err, err)
		}
		t.Logf("gzip construct err Encoding=%q unwrap=%v", ce.Encoding, ce.Err)
	})
	t.Run("zstd", func(t *testing.T) {
		srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-encoding", "zstd")
			_, _ = w.Write([]byte("this is not compressed at all"))
		})
		c := newClient(t, srv.Server, nil)
		_, err := c.Get(t.Context(), "/x", nil)
		if err == nil {
			t.Fatal("zstd 流损坏应报错")
		}
		var re *httpx.ReadResponseBodyError
		if ce, ok := errors.AsType[*httpx.ContentEncodingError](err); ok {
			if ce.Encoding != httpx.EncodingZstd {
				t.Fatalf("Encoding = %q, want zstd", ce.Encoding)
			}
			t.Logf("zstd construct err Encoding=%q unwrap=%v", ce.Encoding, ce.Err)
			return
		}
		if !errors.As(err, &re) || re.Encoding != httpx.EncodingZstd {
			t.Fatalf("err = %v (%T), want ContentEncodingError 或 ReadResponseBodyError Encoding=zstd", err, err)
		}
		t.Logf("zstd read err Encoding=%q unwrap=%v", re.Encoding, re.Err)
	})
}

type failReadCloser struct{ err error }

func (f failReadCloser) Read([]byte) (int, error) { return 0, f.err }

func (f failReadCloser) Close() error { return nil }

func TestBodyDecode_读体失败分流(t *testing.T) {
	t.Run("普通读错", func(t *testing.T) {
		cause := errors.New("disk read failed")
		c := newClientWith(t, httpx.Options{
			Headers: httpx.StaticHeaders{Base: "https://x.example"},
			Interceptors: httpx.Interceptors{
				interceptor.NewBodyDecodeInterceptor(),
				httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
					return &httpx.Response{
						StatusCode: 200,
						Header:     http.Header{},
						Raw:        &http.Response{Body: failReadCloser{err: cause}},
					}, nil
				}),
			},
		})
		_, err := c.Get(t.Context(), "/x", nil)
		assertReadResponseBody(t, err, httpx.EncodingIdentity, cause)
		if _, ok := errors.AsType[*kiterrors.RetryableError](err); ok {
			t.Fatal("普通读错不该变成 RetryableError")
		}
	})
	t.Run("未识别编码保留原文", func(t *testing.T) {
		cause := errors.New("disk read failed")
		header := http.Header{}
		header.Set("content-encoding", "compress") // 本库不解压 compress，Encoding 会收成 Identity
		c := newClientWith(t, httpx.Options{
			Headers: httpx.StaticHeaders{Base: "https://x.example"},
			Interceptors: httpx.Interceptors{
				interceptor.NewBodyDecodeInterceptor(),
				httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
					return &httpx.Response{
						StatusCode: 200,
						Header:     header,
						Raw:        &http.Response{Body: failReadCloser{err: cause}},
					}, nil
				}),
			},
		})
		_, err := c.Get(t.Context(), "/x", nil)
		var got *httpx.ReadResponseBodyError
		if !errors.As(err, &got) {
			t.Fatalf("err = %v (%T), want *httpx.ReadResponseBodyError", err, err)
		}
		t.Logf("Encoding=%q RawEncoding=%q", got.Encoding, got.RawEncoding)
		if got.Encoding != httpx.EncodingIdentity {
			t.Fatalf("Encoding = %q, want EncodingIdentity（未登记编码归一化为 Identity）", got.Encoding)
		}
		if got.RawEncoding != "compress" {
			t.Fatalf("RawEncoding = %q, want %q（未识别编码原文必须保留供排障）", got.RawEncoding, "compress")
		}
	})
	t.Run("可重试网络读错", func(t *testing.T) {
		cause := errors.New("connection reset by peer")
		c := newClientWith(t, httpx.Options{
			Headers: httpx.StaticHeaders{Base: "https://x.example"},
			Interceptors: httpx.Interceptors{
				interceptor.NewBodyDecodeInterceptor(),
				httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
					return &httpx.Response{
						StatusCode: 200,
						Header:     http.Header{},
						Raw:        &http.Response{Body: failReadCloser{err: cause}},
					}, nil
				}),
			},
		})
		_, err := c.Get(t.Context(), "/x", nil)
		var re *kiterrors.RetryableError
		if !errors.As(err, &re) {
			t.Fatalf("err = %v (%T), want *errors.RetryableError", err, err)
		}
		if _, ok := errors.AsType[*httpx.ReadResponseBodyError](err); ok {
			t.Fatal("可重试网络读错不该变成 ReadResponseBodyError")
		}
		t.Logf("RetryableError Attempts=%d err=%v", re.Attempts, err)
	})
}

func TestBodyDecode_读体时对端发GOAWAY后断开不算可重试(t *testing.T) {
	// 文案取自 net/http 的 HTTP/2 实现；与真实连接是否一致，由 httpx 的 client_test.go 里手写帧的用例保证。
	const goAway = "http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode="
	cases := []struct {
		name      string
		cause     error
		retryable bool
	}{
		{"不带错误码", errors.New(goAway + `NO_ERROR, debug=""`), false},
		{"带错误码", errors.New(goAway + `PROTOCOL_ERROR, debug=""`), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClientWith(t, httpx.Options{
				Headers: httpx.StaticHeaders{Base: "https://x.example"},
				Interceptors: httpx.Interceptors{
					interceptor.NewBodyDecodeInterceptor(),
					httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
						raw := &http.Response{Body: failReadCloser{err: tc.cause}}
						return &httpx.Response{StatusCode: 200, Header: http.Header{}, Raw: raw}, nil
					}),
				},
			})
			_, err := c.Get(t.Context(), "/x", nil)
			t.Logf("err=%v (%T)", err, err)
			_, retryable := errors.AsType[*kiterrors.RetryableError](err)
			_, readFailed := errors.AsType[*httpx.ReadResponseBodyError](err)
			if !errors.Is(err, tc.cause) || retryable != tc.retryable || readFailed == tc.retryable {
				t.Fatalf("err = %v (%T), want 可重试=%v，否则是 *ReadResponseBodyError", err, err, tc.retryable)
			}
		})
	}
}

func TestBodyDecode_Close失败仍返回体(t *testing.T) {
	buf := captureInterceptorLogs(t)
	closeErr := errors.New("close pipe")
	c := newClientWith(t, httpx.Options{
		Headers: httpx.StaticHeaders{Base: "https://x.example"},
		Interceptors: httpx.Interceptors{
			interceptor.NewBodyDecodeInterceptor(),
			httpx.InterceptorFunc(func(*httpx.Chain) (*httpx.Response, error) {
				return &httpx.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Raw:        &http.Response{Body: eofCloseFail{closeErr: closeErr}},
				}, nil
			}),
		},
	})
	// InterceptorFunc 不是终端……但 Proceed 会调用它并返回，不需要终端如果它是最后一层？
	// Chain.Proceed: 如果 index >= len，ChainExhausted。所以最后一层必须自己不 Proceed，或是终端。
	// InterceptorFunc 会作为最后一层被调用，只要它不 Proceed 就行。OK。
	body, err := c.Get(t.Context(), "/x", nil)
	t.Logf("Close 失败 body=%q err=%v logs=%s", body, err, buf.String())
	if err != nil {
		t.Fatalf("Close 失败不应淹没已读体，err=%v", err)
	}
	if string(body) != "" {
		t.Fatalf("EOF 体应为空，got %q", body)
	}
	var line map[string]any
	for raw := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil && m["event"] == httpx.EventHTTPBodyClose.Name() {
			line = m
		}
	}
	t.Logf("close 事件行=%v", line)
	if line == nil {
		t.Fatalf("Close 失败应打 %s 事件，logs=%s", httpx.EventHTTPBodyClose.Name(), buf.String())
	}
	if line["level"] != "ERROR" || line["msg"] != httpx.EventHTTPBodyClose.Name() || line["error"] != closeErr.Error() {
		t.Fatalf("close 事件应为 error 级、msg 与 event 同值、带 error 字段: %v", line)
	}
}

type eofCloseFail struct{ closeErr error }

func (e eofCloseFail) Read([]byte) (int, error) { return 0, io.EOF }

func (e eofCloseFail) Close() error { return e.closeErr }

func gzipBytes(t *testing.T, p []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(p)
	_ = w.Close()
	return b.Bytes()
}

func TestBodyDecode_四种编码roundtrip(t *testing.T) {
	payload := []byte(`{"msg":"你好 world","n":42}`)
	enc := map[string]func() []byte{
		"gzip": func() []byte { return gzipBytes(t, payload) },
		"deflate": func() []byte {
			var b bytes.Buffer
			w, _ := flate.NewWriter(&b, flate.DefaultCompression)
			_, _ = w.Write(payload)
			_ = w.Close()
			return b.Bytes()
		},
		"br": func() []byte {
			var b bytes.Buffer
			w := brotli.NewWriter(&b)
			_, _ = w.Write(payload)
			_ = w.Close()
			return b.Bytes()
		},
		"zstd": func() []byte {
			var b bytes.Buffer
			w, _ := zstd.NewWriter(&b)
			_, _ = w.Write(payload)
			_ = w.Close()
			return b.Bytes()
		},
	}
	for name, mk := range enc {
		body := mk()
		srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-encoding", name)
			_, _ = w.Write(body)
		})
		c := newClient(t, srv.Server, func(o *httpx.Options) { o.Interceptors = interceptor.DefaultChain() })
		got, err := c.Get(t.Context(), "/x", nil)
		t.Logf("encoding=%s → 解压 %d 字节 err=%v", name, len(got), err)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("%s: 解压结果=%q，应为原文", name, got)
		}
	}
}

func TestBodyDecode_损坏gzip报ContentEncodingError(t *testing.T) {
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-encoding", "gzip")
		_, _ = w.Write([]byte("这不是合法的 gzip 流")) // 头就非法，gzip.NewReader 立即失败
	})
	c := newClient(t, srv.Server, func(o *httpx.Options) { o.Interceptors = interceptor.DefaultChain() })
	_, err := c.Get(t.Context(), "/x", nil)
	t.Logf("损坏 gzip → err=%v", err)
	var ce *httpx.ContentEncodingError
	if !errors.As(err, &ce) {
		t.Fatalf("err=%v，应为 *ContentEncodingError", err)
	}
	if ce.Encoding != httpx.EncodingGzip {
		t.Fatalf("Encoding=%q，应为 gzip", ce.Encoding)
	}
}

// compressBytes 按 content-encoding 名压缩 p；deflate 为裸流。
func compressBytes(t *testing.T, encoding string, p []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.WriteCloser
	var err error
	switch encoding {
	case "gzip":
		w = gzip.NewWriter(&b)
	case "deflate":
		w, err = flate.NewWriter(&b, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&b)
	case "zstd":
		w, err = zstd.NewWriter(&b)
	default:
		t.Fatalf("未知编码 %q", encoding)
	}
	if err != nil {
		t.Fatal(err)
	}
	writeAndClose(t, w, p)
	return b.Bytes()
}

// zlibBytes 用 zlib 封装压缩 p；dict 非空时写入预置字典标识。
func zlibBytes(t *testing.T, level int, dict, p []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := zlib.NewWriterLevelDict(&b, level, dict)
	if err != nil {
		t.Fatal(err)
	}
	writeAndClose(t, w, p)
	return b.Bytes()
}

// writeAndClose 写完 p 并关闭压缩器，任一步失败即 Fatal。
func writeAndClose(t *testing.T, w io.WriteCloser, p []byte) {
	t.Helper()
	if _, err := w.Write(p); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBodyDecode_有编码头但体为空时返回空体(t *testing.T) {
	cases := []struct {
		name   string
		method string
		status int
		chain  func() httpx.Interceptors
	}{
		{"200 空体", http.MethodGet, http.StatusOK, interceptor.DefaultChain},
		{"HEAD", http.MethodHead, http.StatusOK, interceptor.DefaultChain},
		{"204", http.MethodGet, http.StatusNoContent, interceptor.DefaultChain},
		{"304", http.MethodGet, http.StatusNotModified, interceptor.DefaultChain},
		{"禁重定向的 302", http.MethodGet, http.StatusFound, interceptor.NoRedirectChain},
	}
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		for _, tc := range cases {
			t.Run(encoding+" "+tc.name, func(t *testing.T) {
				srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("content-encoding", encoding)
					w.Header().Set("location", "/to")
					w.WriteHeader(tc.status)
				})
				c := newClient(t, srv.Server, func(o *httpx.Options) { o.Interceptors = tc.chain() })
				body, err := c.Do(t.Context(), httpx.RequestSpec{Method: tc.method, Path: "/x"})
				t.Logf("body=%q err=%v status=%d", body, err, c.SnapshotResponseStatusCode())
				if err != nil {
					t.Fatalf("空体不该报错: %v", err)
				}
				if body == nil || len(body) != 0 {
					t.Fatalf("body = %#v, want 非 nil 空切片", body)
				}
				if got := c.SnapshotResponseStatusCode(); got != tc.status {
					t.Fatalf("status = %d, want %d", got, tc.status)
				}
			})
		}
	}
}

func TestBodyDecode_体被截断仍报错(t *testing.T) {
	payload := []byte(strings.Repeat("截断用例的原文 truncated body ", 40))
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		full := compressBytes(t, encoding, payload)
		half := len(full) / 2
		cases := []struct {
			name           string
			sent, declared int // 实际发出的字节数与 content-length
		}{
			{"声明了长度但一个字节都没到", 0, len(full)},
			{"声明了长度但只到一个字节", 1, len(full)},
			{"声明了长度但只到一半", half, len(full)},
			{"压缩流完整但比声明的少一个字节", len(full), len(full) + 1},
			{"响应完整但只有一个字节", 1, 1},
			{"响应完整但压缩流只有一半", half, half},
		}
		for _, tc := range cases {
			t.Run(encoding+" "+tc.name, func(t *testing.T) {
				srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("content-encoding", encoding)
					w.Header().Set("content-length", strconv.Itoa(tc.declared))
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(full[:tc.sent])
				})
				body, err := newClient(t, srv.Server, nil).Get(t.Context(), "/x", nil)
				t.Logf("body=%d 字节 err=%v (%T)", len(body), err, err)
				if err == nil || body != nil {
					t.Fatalf("截断的体必须报错: body=%q err=%v", body, err)
				}
			})
		}
	}
}

// TestBodyDecode_响应收齐时交出完整正文 确认「响应必须收齐」不误伤正常响应：
// 服务端发完后不关连接，客户端只等到这次响应结束，不等连接断开；deflate 流后面的多余字节仍然忽略。
func TestBodyDecode_响应收齐时交出完整正文(t *testing.T) {
	first := []byte(strings.Repeat("第一帧原文 ", 40))
	second := []byte(strings.Repeat("第二帧原文 ", 40))
	both := slices.Concat(first, second)
	raw := compressBytes(t, "deflate", first)
	wrapped := zlibBytes(t, zlib.DefaultCompression, nil, first)
	zstdFrame := compressBytes(t, "zstd", first)
	zstdFrames := slices.Concat(zstdFrame, compressBytes(t, "zstd", second))
	extra := []byte("多余字节")
	largeExtra := bytes.Repeat([]byte{0xff}, 1<<20) // 远超各级读缓冲，读尽它要多次读连接

	cases := []struct {
		name     string
		encoding string
		body     []byte
		chunked  bool // true 不声明长度、分块发送，false 声明的长度等于 body
		want     []byte
	}{
		{"deflate 裸流，长度正好", "deflate", raw, false, first},
		{"deflate 裸流，分块", "deflate", raw, true, first},
		{"deflate zlib 封装，长度正好", "deflate", wrapped, false, first},
		{"deflate zlib 封装，分块", "deflate", wrapped, true, first},
		{"deflate 裸流后有多余字节，长度正好", "deflate", slices.Concat(raw, extra), false, first},
		{"deflate 裸流后有多余字节，分块", "deflate", slices.Concat(raw, extra), true, first},
		{"deflate zlib 封装后有多余字节，长度正好", "deflate", slices.Concat(wrapped, extra), false, first},
		{"deflate 裸流后有 1 MiB 多余字节，长度正好", "deflate", slices.Concat(raw, largeExtra), false, first},
		{"zstd 单帧，长度正好", "zstd", zstdFrame, false, first},
		{"zstd 单帧，分块", "zstd", zstdFrame, true, first},
		{"zstd 两帧，长度正好", "zstd", zstdFrames, false, both},
		{"zstd 两帧，分块", "zstd", zstdFrames, true, both},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("content-encoding", tc.encoding)
				if !tc.chunked {
					w.Header().Set("content-length", strconv.Itoa(len(tc.body)))
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
				_ = http.NewResponseController(w).Flush() // 没声明长度时，先发响应头才会用分块
			})
			got, err := newClient(t, srv.Server, nil).Get(t.Context(), "/x", nil)
			t.Logf("响应体 %d 字节，解出 %d 字节 err=%v", len(tc.body), len(got), err)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Fatalf("解压结果=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestBodyDecode_deflate裸流与zlib封装都能解(t *testing.T) {
	payload := []byte(strings.Repeat("deflate 用例原文 ", 40))
	var stored bytes.Buffer // 不压缩的裸流：首块是 stored 块，首字节形态最接近 zlib 头
	w, err := flate.NewWriter(&stored, flate.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	writeAndClose(t, w, payload)

	cases := []struct {
		name string
		body []byte
		want []byte
	}{
		{"裸流", compressBytes(t, "deflate", payload), payload},
		{"裸流不压缩", stored.Bytes(), payload},
		{"裸流解出空内容", compressBytes(t, "deflate", nil), []byte{}},
		{"zlib 不压缩", zlibBytes(t, zlib.NoCompression, nil, payload), payload},
		{"zlib 最快", zlibBytes(t, zlib.BestSpeed, nil, payload), payload},
		{"zlib 默认", zlibBytes(t, zlib.DefaultCompression, nil, payload), payload},
		{"zlib 最高压缩", zlibBytes(t, zlib.BestCompression, nil, payload), payload},
		{"zlib 解出空内容", zlibBytes(t, zlib.DefaultCompression, nil, nil), []byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := getDeflate(t, tc.body)
			t.Logf("首两字节=% x 解出 %d 字节 err=%v", tc.body[:2], len(got), err)
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Fatalf("解压结果=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

// getDeflate 让服务器以 content-encoding: deflate 返回 body，经默认链取回解码结果。
func getDeflate(t *testing.T, body []byte) ([]byte, error) {
	t.Helper()
	srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-encoding", "deflate")
		_, _ = w.Write(body)
	})
	return newClient(t, srv.Server, nil).Get(t.Context(), "/x", nil)
}

func TestBodyDecode_zlib封装无法解时报错(t *testing.T) {
	payload := []byte(strings.Repeat("deflate 用例原文 ", 40))
	t.Run("需要预置字典", func(t *testing.T) {
		_, err := getDeflate(t, zlibBytes(t, zlib.DefaultCompression, []byte("dict"), payload))
		t.Logf("err=%v (%T)", err, err)
		ce, ok := errors.AsType[*httpx.ContentEncodingError](err)
		if !ok || ce.Encoding != httpx.EncodingDeflate || !errors.Is(ce, zlib.ErrDictionary) {
			t.Fatalf("err = %v (%T), want *ContentEncodingError{deflate, ErrDictionary}", err, err)
		}
	})
	t.Run("校验和不符", func(t *testing.T) {
		body := zlibBytes(t, zlib.DefaultCompression, nil, payload)
		body[len(body)-1] ^= 0xff
		_, err := getDeflate(t, body)
		t.Logf("err=%v (%T)", err, err)
		assertReadResponseBody(t, err, httpx.EncodingDeflate, zlib.ErrChecksum)
	})
}

// stalledReadTimeout 读体挂住用例的截止时间：响应头必须在它之前到，否则失败会落在发请求阶段，负载高时留足余量
const stalledReadTimeout = 500 * time.Millisecond

// newStalledServer 起一个发完响应头与 partial 后挂住的服务器，客户端断开后处理函数才返回。
func newStalledServer(t *testing.T, encoding string, partial []byte) *recordingServer {
	t.Helper()
	return newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-encoding", encoding)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(partial)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
}

func TestBodyDecode_读体时调用方ctx结束不算可重试(t *testing.T) {
	payload := []byte(strings.Repeat("读体挂住用例 ", 40))
	gz := compressBytes(t, "gzip", payload)
	deflated := compressBytes(t, "deflate", payload)
	// 带预置字典标记的头，后面本该有 4 字节字典标识
	dictHead := zlibBytes(t, zlib.DefaultCompression, []byte("dict"), payload)[:2]
	loginTimeout := errors.New("login timeout") // 文案命中可重试关键词表

	cases := []struct {
		name     string
		encoding httpx.ContentEncoding
		partial  []byte
	}{
		{"未压缩一个字节都没到", httpx.EncodingIdentity, nil},
		{"未压缩到了一部分", httpx.EncodingIdentity, payload[:10]},
		{"gzip 一个字节都没到", httpx.EncodingGzip, nil},
		{"gzip 头没到齐", httpx.EncodingGzip, gz[:5]},
		{"gzip 数据到了一半", httpx.EncodingGzip, gz[:len(gz)/2]},
		{"deflate 一个字节都没到", httpx.EncodingDeflate, nil},
		{"deflate 只到一个字节", httpx.EncodingDeflate, deflated[:1]},
		{"deflate 只到带字典标记的头", httpx.EncodingDeflate, dictHead},
		{"deflate 流已完整但响应没结束", httpx.EncodingDeflate, deflated},
		{"br 一个字节都没到", httpx.EncodingBr, nil},
		{"zstd 一个字节都没到", httpx.EncodingZstd, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name+"时到截止时间", func(t *testing.T) {
			srv := newStalledServer(t, tc.encoding.String(), tc.partial)
			ctx, cancel := context.WithTimeout(t.Context(), stalledReadTimeout)
			defer cancel()
			_, err := newClient(t, srv.Server, nil).Get(ctx, "/x", nil)
			t.Logf("err=%v (%T)", err, err)
			assertReadResponseBody(t, err, tc.encoding, context.DeadlineExceeded)
			if _, ok := errors.AsType[*kiterrors.RetryableError](err); ok {
				t.Fatalf("调用方自己的截止时间不得包成 *RetryableError: %v", err)
			}
		})
		t.Run(tc.name+"时带 cause 取消", func(t *testing.T) {
			srv := newStalledServer(t, tc.encoding.String(), tc.partial)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			c := newClient(t, srv.Server, func(o *httpx.Options) {
				// 响应头到了才取消，保证失败发生在读体阶段
				o.OnResponseHeaders = func(context.Context, http.Header) {
					time.AfterFunc(20*time.Millisecond, func() { cancel(loginTimeout) })
				}
			})
			_, err := c.Get(ctx, "/x", nil)
			t.Logf("err=%v (%T)", err, err)
			assertReadResponseBody(t, err, tc.encoding, loginTimeout)
			if _, ok := errors.AsType[*kiterrors.RetryableError](err); ok {
				t.Fatalf("调用方取消不得包成 *RetryableError: %v", err)
			}
		})
	}
}

func TestBodyDecode_读体时客户端自身超时归类不变(t *testing.T) {
	payload := []byte(strings.Repeat("读体挂住用例 ", 40))
	gz := compressBytes(t, "gzip", payload)
	get := func(t *testing.T, encoding string, partial []byte) error {
		t.Helper()
		srv := newStalledServer(t, encoding, partial)
		c := newClient(t, srv.Server, func(o *httpx.Options) { o.Timeout = stalledReadTimeout })
		_, err := c.Get(t.Context(), "/x", nil)
		t.Logf("err=%v (%T)", err, err)
		return err
	}
	retryable := []struct {
		name     string
		encoding string
		partial  []byte
	}{
		{"未压缩到了一部分", "", payload[:10]},
		{"gzip 数据到了一半", "gzip", gz[:len(gz)/2]},
		{"deflate 一个字节都没到", "deflate", nil},
	}
	for _, tc := range retryable {
		t.Run(tc.name+"仍为 RetryableError", func(t *testing.T) {
			err := get(t, tc.encoding, tc.partial)
			if _, ok := errors.AsType[*kiterrors.RetryableError](err); !ok {
				t.Fatalf("err = %v (%T), want *errors.RetryableError", err, err)
			}
		})
	}
	t.Run("gzip 一个字节都没到仍为 ContentEncodingError", func(t *testing.T) {
		err := get(t, "gzip", nil)
		ce, ok := errors.AsType[*httpx.ContentEncodingError](err)
		if !ok || !errors.Is(ce, context.DeadlineExceeded) {
			t.Fatalf("err = %v (%T), want *ContentEncodingError{DeadlineExceeded}", err, err)
		}
	})
}

// —— 真实连接上的断开与长度不符。

// cutWait 等对端动作的上限，正常只要几毫秒；到了上限说明场景没有成立。
const cutWait = 3 * time.Second

func TestBodyDecode_连接在正文中途断开归为可重试且不重发(t *testing.T) {
	const chunked = "Transfer-Encoding: chunked\r\n\r\n"
	gz := string(compressBytes(t, "gzip", []byte(strings.Repeat("正文中途断开 ", 40))))
	gzipHead := "Content-Encoding: gzip\r\nContent-Length: " + strconv.Itoa(len(gz)) + "\r\n\r\n"
	// 下面几段的压缩流本身完整，缺的是响应的剩余部分
	deflated := string(compressBytes(t, "deflate", []byte("deflate 原文")))
	deflateHead := "Content-Encoding: deflate\r\nContent-Length: " + strconv.Itoa(len(deflated)+1) + "\r\n\r\n"
	frame := string(compressBytes(t, "zstd", []byte("zstd 单帧原文")))
	zstdHead := "Content-Encoding: zstd\r\nContent-Length: "
	oneChunk := func(encoding, body string) string {
		return "Content-Encoding: " + encoding + "\r\n" + chunked + strconv.FormatInt(int64(len(body)), 16) + "\r\n" + body + "\r\n"
	}
	cases := []struct {
		name  string
		sent  string // 状态行之后实际发出的响应头与正文
		reset bool   // 断开方式：true 为 RST，false 为 FIN
		cause error
	}{
		{"定长一个字节都没到，FIN", "Content-Length: 10\r\n\r\n", false, io.ErrUnexpectedEOF},
		{"定长到了一半，FIN", "Content-Length: 10\r\n\r\nhello", false, io.ErrUnexpectedEOF},
		{"定长到了一半，RST", "Content-Length: 10\r\n\r\nhello", true, syscall.ECONNRESET},
		{"分块停在块中间，FIN", chunked + "a\r\nhello", false, io.ErrUnexpectedEOF},
		{"分块停在块中间，RST", chunked + "a\r\nhello", true, syscall.ECONNRESET},
		{"分块停在块边界、缺结束块，FIN", chunked + "5\r\nhello\r\n", false, io.ErrUnexpectedEOF},
		{"没有长度、靠断开结束，RST", "Connection: close\r\n\r\nhello", true, syscall.ECONNRESET},
		{"gzip 到了一半，FIN", gzipHead + gz[:len(gz)/2], false, io.ErrUnexpectedEOF},
		{"gzip 到了一半，RST", gzipHead + gz[:len(gz)/2], true, syscall.ECONNRESET},
		{"deflate 流完整但差一个字节，FIN", deflateHead + deflated, false, io.ErrUnexpectedEOF},
		{"deflate 流完整但差一个字节，RST", deflateHead + deflated, true, syscall.ECONNRESET},
		{"deflate 流完整、分块缺结束块，FIN", oneChunk("deflate", deflated), false, io.ErrUnexpectedEOF},
		{"zstd 帧完整但差一个字节，FIN", zstdHead + strconv.Itoa(len(frame)+1) + "\r\n\r\n" + frame, false, io.ErrUnexpectedEOF},
		{"zstd 两帧只到第一帧，FIN", zstdHead + strconv.Itoa(2*len(frame)) + "\r\n\r\n" + frame, false, io.ErrUnexpectedEOF},
		{"zstd 帧完整、分块缺结束块，FIN", oneChunk("zstd", frame), false, io.ErrUnexpectedEOF},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			finished := make(chan struct{})   // 劫持的连接不由 Server.Close 等待，单独确认对端退出
			gotHeaders := make(chan struct{}) // 客户端已收到响应头，之后的失败必然落在读体阶段
			// 若误重发，由服务端次数断言报告，避免回调二次关通道引发 panic
			markFinished := sync.OnceFunc(func() { close(finished) })
			markHeaders := sync.OnceFunc(func() { close(gotHeaders) })
			srv := newRecordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
				defer markFinished()
				conn := hijack(t, w)
				if conn == nil {
					return
				}
				defer func() {
					if err := conn.Close(); err != nil {
						t.Errorf("关闭测试连接失败: %v", err)
					}
				}()
				if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n"+tc.sent); err != nil {
					t.Errorf("发送部分响应失败: %v", err)
					return
				}
				select {
				case <-gotHeaders:
				case <-time.After(cutWait):
					t.Error("客户端一直没收到响应头")
				}
				if tc.reset {
					if err := conn.SetLinger(0); err != nil {
						t.Errorf("设置连接复位失败: %v", err)
					}
				}
			})
			// 沿用 newClient 的三次重试：读体在重试层之外，服务端已处理过的 POST 不能再发一次。
			c := newClient(t, srv.Server, func(o *httpx.Options) {
				o.OnResponseHeaders = func(context.Context, http.Header) { markHeaders() }
			})
			t.Cleanup(c.HTTPClient.CloseIdleConnections)
			start := time.Now()
			body, err := c.PostForm(t.Context(), "/x", "amount=1")
			if elapsed := time.Since(start); elapsed > c.HTTPClient.Timeout+cutWait {
				t.Fatalf("断连后返回过慢，耗时=%v", elapsed)
			}
			select {
			case <-finished:
			case <-time.After(cutWait):
				t.Fatal("断连后服务端处理协程没有退出")
			}
			t.Logf("body=%q err=%v (%T) 服务端收到 %d 次", body, err, err, srv.count())
			re, ok := errors.AsType[*kiterrors.RetryableError](err)
			if !ok || re.Attempts != 1 || !errors.Is(err, tc.cause) {
				t.Fatalf("err = %v (%T), want *RetryableError 包着 %v", err, err, tc.cause)
			}
			if body != nil {
				t.Fatalf("正文不完整时不该交出内容: %q", body)
			}
			if srv.count() != 1 {
				t.Fatalf("服务端收到 %d 次, want 1", srv.count())
			}
		})
	}
}

func TestBodyDecode_正文比声明的长时只取声明长度且多余字节不进下一个响应(t *testing.T) {
	dropped := make(chan struct{}) // 客户端发现多余字节后关掉了这条连接
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/long" {
			_, _ = w.Write([]byte("clean"))
			return
		}
		conn := hijack(t, w)
		defer close(dropped)
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello, extra bytes")
		_, _ = io.Copy(io.Discard, conn)
	})
	c := newClient(t, srv.Server, func(o *httpx.Options) { o.Retry = httpx.NoRetry() })
	body, err := c.Get(t.Context(), "/long", nil)
	t.Logf("多出字节的响应 body=%q err=%v", body, err)
	if err != nil || string(body) != "hello" {
		t.Fatalf("body=%q err=%v, want 只取声明的 5 个字节", body, err)
	}
	select {
	case <-dropped:
	case <-time.After(cutWait):
		t.Fatal("连接上有多余字节，客户端没有丢弃它")
	}
	body, err = c.Get(t.Context(), "/next", nil)
	t.Logf("下一次响应 body=%q err=%v", body, err)
	if err != nil || string(body) != "clean" {
		t.Fatalf("下一次响应被多余字节污染: body=%q err=%v", body, err)
	}
}

// fuzzMaxBody 限制模糊输入的长度：压缩流的展开没有上限，几百字节就可能展开出几百兆。
const fuzzMaxBody = 256

// fuzzEncodings 是模糊测试选用的编码，下标由模糊输入取余得到；空串表示不带编码头，compress 是本库不解压的编码。
var fuzzEncodings = []string{"gzip", "deflate", "br", "zstd", "", "compress"}

// newLoopbackDecoder 返回一个只有解压层的客户端：假终端把请求体与 content-encoding 头当成响应交回，不出网。
func newLoopbackDecoder(f *testing.F) *httpx.Client {
	f.Helper()
	loopback := httpx.InterceptorFunc(func(ch *httpx.Chain) (*httpx.Response, error) {
		header := http.Header{}
		header.Set("content-encoding", ch.Request().ExtraHeaders["content-encoding"])
		raw := &http.Response{Body: io.NopCloser(bytes.NewReader(ch.Request().Body))}
		return &httpx.Response{StatusCode: http.StatusOK, Header: header, Raw: raw}, nil
	})
	c, err := httpx.New(httpx.Options{
		Headers:      httpx.StaticHeaders{Base: "https://x.example"},
		Interceptors: httpx.Interceptors{interceptor.NewBodyDecodeInterceptor(), loopback},
	})
	if err != nil {
		f.Fatal(err)
	}
	return c
}

// FuzzBodyDecode 对抗任意响应体与编码的组合。
// 不变量：绝不 panic；先压缩再解出的是原文；压缩流截断在任何位置都报错，不会当成完整内容交出；
// 任意字节要么解出内容，要么是解压或读体的类型错误，且失败时不交出内容；不解压的编码原样返回。
func FuzzBodyDecode(f *testing.F) {
	gzipHeader := []byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}
	for i := range fuzzEncodings {
		f.Add(uint8(i), []byte("hello hello hello"), uint16(3))
		f.Add(uint8(i), []byte{}, uint16(1))
		f.Add(uint8(i), gzipHeader, uint16(0))
		f.Add(uint8(i), []byte{0x78, 0x9c, 0x03}, uint16(2))             // zlib 封装
		f.Add(uint8(i), []byte{0x28, 0xb5, 0x2f, 0xfd, 0x04}, uint16(5)) // zstd 帧头
	}
	c := newLoopbackDecoder(f)
	f.Fuzz(func(t *testing.T, pick uint8, data []byte, cut uint16) {
		if len(data) > fuzzMaxBody {
			return
		}
		encoding := fuzzEncodings[int(pick)%len(fuzzEncodings)]
		decode := func(body []byte) ([]byte, error) {
			return c.Do(t.Context(), httpx.RequestSpec{
				Body:         body,
				ExtraHeaders: map[string]string{"content-encoding": encoding},
			})
		}

		got, err := decode(data)
		if _, known := httpx.ParseContentEncoding(encoding); !known {
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("编码 %q 应原样返回: got=%x err=%v", encoding, got, err)
			}
			return
		}
		if err != nil {
			assertDecodeFailure(t, got, err)
		}

		packed := compressBytes(t, encoding, data)
		if got, err = decode(packed); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%s 往返不一致: 原文=%x 解出=%x err=%v", encoding, data, got, err)
		}
		prefix := packed[:1+int(cut)%len(packed)]
		if len(prefix) == len(packed) {
			return
		}
		got, err = decode(prefix)
		if err == nil {
			t.Fatalf("%s 流 %d 字节只到了 %d 字节，却当成完整内容交出 %x", encoding, len(packed), len(prefix), got)
		}
		assertDecodeFailure(t, got, err)
	})
}

// assertDecodeFailure 断言解码失败时没有交出内容，且错误是解压、读体或可重试网络错误之一。
func assertDecodeFailure(t *testing.T, body []byte, err error) {
	t.Helper()
	_, construct := errors.AsType[*httpx.ContentEncodingError](err)
	_, read := errors.AsType[*httpx.ReadResponseBodyError](err)
	_, retryable := errors.AsType[*kiterrors.RetryableError](err)
	if body != nil || (!construct && !read && !retryable) {
		t.Fatalf("解码失败应只给出类型错误: body=%x err=%v (%T)", body, err, err)
	}
}
