package interceptor

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/binary"
	"io"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/japansms40-web/gohttpkit/errors"
	"github.com/japansms40-web/gohttpkit/httpx"
	"github.com/japansms40-web/gohttpkit/logger"
)

// zlib 封装的两字节头（RFC 1950 §2.2），用来与裸 deflate 流区分。
const (
	zlibHeaderLen     = 2    // 头长度（字节）
	zlibMethodMask    = 0x0f // 首字节低 4 位是压缩方法
	zlibMethodDeflate = 8    // 压缩方法 deflate
	zlibHeaderCheck   = 31   // 两字节按大端读出的数必须是它的倍数
)

type bodyDecodeInterceptor struct{}

// NewBodyDecodeInterceptor 读取响应体并按 content-encoding 解码（zstd / gzip / deflate / br）。
// 给默认链：解码能力必须覆盖 accept-encoding 声明的集合，否则下游拿到乱码。
// 输入：无。返回可放入链的 Interceptor。
// 位置：在 retry 之外（解码错误不触发重试），在 statusCodeCache 之外。
func NewBodyDecodeInterceptor() httpx.Interceptor { return &bodyDecodeInterceptor{} }

// Intercept 先 Proceed，再读体并解压。
// 输入 ch：不改 Request；总是 Close Raw.Body（gzip reader 也会关）。
// 返回：内层错误原样穿透；Raw==nil 视为已填好体，原样返回；
// 体为空（HEAD、204、304、禁重定向的 302 等）→ 空体成功，不管有没有编码头；
// reader 初始化失败 → *httpx.ContentEncodingError；
// 调用方 ctx 在读体时结束 → *httpx.ReadResponseBodyError，不算可重试；
// 压缩流已完整但响应没收齐（少于声明长度、缺结束块）→ 与读体中途断开同样归类，不交出内容；
// 可重试读错 → *errors.RetryableError；普通读错 → *httpx.ReadResponseBodyError。
func (i *bodyDecodeInterceptor) Intercept(ch *httpx.Chain) (*httpx.Response, error) {
	resp, err := ch.Proceed()
	if err != nil {
		return nil, err
	}
	if resp.Raw == nil {
		return resp, nil
	}

	raw := resp.Raw
	defer func() {
		if cerr := raw.Body.Close(); cerr != nil {
			logger.ErrorEvent(ch.Request().Ctx, httpx.EventHTTPBodyClose, logger.Err(cerr))
		}
	}()

	rawEncoding := resp.Header.Get(httpx.HeaderContentEncoding)
	encoding, _ := httpx.ParseContentEncoding(rawEncoding)
	src := bufio.NewReader(&stickyErrorReader{r: raw.Body})
	_, probeErr := src.Peek(1)
	// 只认 io.EOF 本身：体被截断时标准库给的是 io.ErrUnexpectedEOF，不能当成空体。
	if probeErr == io.EOF {
		resp.Body = []byte{}
		resp.Raw = nil
		return resp, nil
	}

	ctx := ch.Request().Ctx
	var reader io.Reader = src
	switch encoding {
	case httpx.EncodingZstd:
		if probeErr != nil {
			// zstd 把首帧之前的 io.ErrUnexpectedEOF 当成正常结束，交给它会把截断读成空体。
			return nil, readBodyError(ctx, encoding, rawEncoding, probeErr)
		}
		zr, zerr := zstd.NewReader(src)
		if zerr != nil {
			// coverage:ignore  klauspost/zstd.NewReader 无 option 时构造失败不可达，损坏流走 ReadAll
			return nil, &httpx.ContentEncodingError{Encoding: httpx.EncodingZstd, Err: zerr}
		}
		defer zr.Close()
		reader = zr
	case httpx.EncodingGzip:
		gz, gerr := gzip.NewReader(src)
		if gerr != nil {
			if causedByContext(ctx, gerr) {
				return nil, readBodyError(ctx, encoding, rawEncoding, gerr)
			}
			return nil, &httpx.ContentEncodingError{Encoding: httpx.EncodingGzip, Err: gerr}
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	case httpx.EncodingDeflate:
		fr, ferr := newDeflateReader(src)
		if ferr != nil {
			if causedByContext(ctx, ferr) {
				return nil, readBodyError(ctx, encoding, rawEncoding, ferr)
			}
			return nil, &httpx.ContentEncodingError{Encoding: httpx.EncodingDeflate, Err: ferr}
		}
		defer func() { _ = fr.Close() }()
		reader = fr
	case httpx.EncodingBr:
		reader = brotli.NewReader(src)
	}

	body, rerr := io.ReadAll(reader)
	if rerr != nil {
		return nil, readBodyError(ctx, encoding, rawEncoding, rerr)
	}
	// 解压成功不等于响应收齐：deflate 读完自己的流就停，zstd 把帧边界上的 io.ErrUnexpectedEOF 当成正常结束。
	// 所以再读到响应结束，多余字节照旧忽略，被 zstd 吞掉的错误由 stickyErrorReader 再给一次。
	// 只等本次响应结束，不等长连接断开；gzip、br、zstd 解压成功时已读到结束，会多等的只有 deflate：
	// 对端发完 deflate 流却不结束响应，要等到调用方 ctx 或 Client 超时才报错，与 gzip 一致。
	// 边读边丢，不随多余字节的长度占内存；不设字节上限，没读到结束就判断不了是否收齐，耗时由上面两个超时兜底。
	if _, derr := io.Copy(io.Discard, src); derr != nil {
		return nil, readBodyError(ctx, encoding, rawEncoding, derr)
	}

	resp.Body = body
	resp.Raw = nil
	return resp, nil
}

// readBodyError 把读体失败归类成返回给调用方的错误。
// 输入 ctx：本次请求的 ctx；encoding / rawEncoding：归一化后的编码与响应头原文；cause：失败原因，非 nil。
// 返回：可重试网络错 → *errors.RetryableError；其余 → *httpx.ReadResponseBodyError。
// 调用方 ctx 结束引起的先排除：文案会命中可重试关键词，但那是调用方自己的时间用完了，换出口重试没有意义。
func readBodyError(ctx context.Context, encoding httpx.ContentEncoding, rawEncoding string, cause error) error {
	if errors.IsRetryableNetworkError(cause) && !causedByContext(ctx, cause) {
		return &errors.RetryableError{Err: cause, Attempts: 1, LastError: cause}
	}
	return &httpx.ReadResponseBodyError{Encoding: encoding, RawEncoding: rawEncoding, Err: cause}
}

// newDeflateReader 按流的头两个字节选 deflate 解压器：zlib 封装（RFC 9110 的标准写法）或裸流。
// 输入 src：响应体；探测只看不取，两种解压器都从第一个字节读起。
// 返回：zlib 头完整但需要预置字典 → zlib 的错误；其余构造不失败，流损坏在读取时报错。
// 不会误判裸流：裸流首字节低 4 位为 8 表示「stored 块且填充位非零」，编码器的填充位都写零。
func newDeflateReader(src *bufio.Reader) (io.ReadCloser, error) {
	// 不足两个字节或读错时按裸流处理，由 flate 读到同一个错误并报出。
	head, _ := src.Peek(zlibHeaderLen)
	if len(head) < zlibHeaderLen ||
		head[0]&zlibMethodMask != zlibMethodDeflate ||
		binary.BigEndian.Uint16(head)%zlibHeaderCheck != 0 {
		return flate.NewReader(src), nil
	}
	return zlib.NewReader(src)
}

// stickyErrorReader 记住底层第一次返回的错误，之后的读取都返回它。
// 给 Intercept 的探测：bufio 的 Peek 会取走错误，而标准库的响应体只在第一次读错时给出 ctx 的结束原因，
// 再读得到的是底层连接错误，就判断不出是调用方结束了请求。解压后的收齐检查也靠它取回被 zstd 吞掉的读错。
// 只在一次 Intercept 内顺序使用，不并发。
type stickyErrorReader struct {
	r   io.Reader
	err error // 第一次读错，nil 表示还没出错
}

// Read 实现 io.Reader。
// 输入 p：读缓冲。
// 返回：还没出错时同底层；出过错后恒为 (0, 第一次的错误)。
func (s *stickyErrorReader) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	s.err = err
	return n, err
}
