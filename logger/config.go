package logger

import (
	"io"
	stdlog "log"
	"log/slog"
	"os"
	"slices"
	"sync"
	"syscall"

	"gopkg.in/natefinch/lumberjack.v2"
)

// config.go —— 进程日志的配置与唯一初始化入口：Config、Init、Close，以及输出、轮转与处理器的构造。
// 独立成文件：配置 / 落盘 / 级别解析和门面 Debug/Info 分开。

// Level 日志级别枚举。合法值见下列常量；其它值（空串、大小写、带空格）由 parseLevel 回落 LevelInfo。
type Level string

// Level 的合法取值，由低到高。parseLevel 只认这四个，其它一律回落 LevelInfo。
const (
	LevelDebug Level = "debug"
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

// Format 输出格式枚举。FormatConsole 用文本 handler，其它值一律按 JSON。
type Format string

// Format 的合法取值。仅 FormatConsole 走文本 handler，其余一律按 JSON。
const (
	FormatJSON    Format = "json"
	FormatConsole Format = "console"
)

// Output 输出目标枚举。
type Output string

// Output 的合法取值。OutputBoth 同时写控制台与文件。
const (
	OutputConsole Output = "console"
	OutputFile    Output = "file"
	OutputBoth    Output = "both"
)

// Config 进程日志的全部配置，交给 Init。
// 非法 Level / Format / Output 按缺省处理，不报错（运维旋钮，打错字母不该让进程起不来）。
type Config struct {
	// Level 日志级别，取 Level* 常量之一。非法值回落 LevelInfo。
	Level Level
	// Format 输出格式，取 Format* 常量之一。非 FormatConsole 一律按 JSON。
	Format Format
	// Output 输出目标，取 Output* 常量之一。非 OutputFile / OutputBoth 一律按控制台。
	Output Output
	// Filename 日志文件路径，Output 为 OutputFile / OutputBoth 时使用；空则回落 ./logs/app.log。
	Filename string
	// MaxSize 单个日志文件的大小上限，单位 MB；不大于 0 时用轮转库的缺省值 100。
	MaxSize int
	// MaxBackups 保留的历史文件个数；不大于 0 时不按个数清理。
	MaxBackups int
	// MaxAge 历史文件的保留天数；不大于 0 时不按天数清理。
	MaxAge int
	// Compress 是否用 gzip 压缩历史文件。
	Compress bool
	// Writer 控制台这一路的去向；nil 用 os.Stdout。不属于配置文件项，给测试和特殊接入用。
	Writer io.Writer
}

// DefaultConfig 返回没有调用 Init 时使用的缺省配置。
// 输入：无。
// 返回：Level=info、Format=json、Output=console、Filename=./logs/app.log，轮转四项为零值。
// 例：DefaultConfig().Level == "info"。
// 缺省值只在这里写一次，openLogFile 的空路径从这里抄。
func DefaultConfig() Config {
	return Config{
		Level:    LevelInfo,
		Format:   FormatJSON,
		Output:   OutputConsole,
		Filename: "./logs/app.log",
	}
}

// session 是一次 Init 留下的可撤销状态：Close 按它把进程日志还原到那次 Init 之前。
// 并发：只在持有 lifecycleMu 时读写。
type session struct {
	// parent 上一次还没撤销的 Init；nil 表示本次是最外层。
	parent *session
	// file 本次 Init 打开的日志文件；没有落盘时为 nil。
	file *logFile
	// prevCurrent 本次 Init 之前生效的 logger，非 nil。
	prevCurrent *slog.Logger
	// prevDefault 本次 Init 之前的 slog 默认 logger。
	prevDefault *slog.Logger
	// prevOut 本次 Init 之前标准库 log 的输出。
	prevOut io.Writer
	// prevFlags 本次 Init 之前标准库 log 的标志。
	prevFlags int
}

var (
	// lifecycleMu 串行化 Init 与 Close，保护 live 与 idleFiles。打日志不拿这把锁。
	lifecycleMu sync.Mutex
	// live 最近一次还没撤销的 Init；nil 表示没有。
	live *session
	// idleFiles 已关闭、等着被复用的轮转文件。轮转库第一次打开文件时会启动一个协程清理历史文件，
	// 上游没有停止它的接口；复用实例就是复用那个协程，反复 Init 与 Close 时协程数才不会一直涨。
	// 同一组参数可以有多个：嵌套的 Init 同时活动，各占一个。
	idleFiles []*lumberjack.Logger
)

// logFile 是一次 Init 打开的日志文件，关闭之后收到的写入一律丢弃。
// Close 之前取到的旧 logger（正在打日志的协程、第三方用 slog.With 存下的）在 Close 之后仍可能写日志，
// 而轮转库遇到已关闭的文件会重新打开它，那个句柄再没有人关，所以由本类型记住「已关闭」。
// 并发：同一次 Init 派生的全部 logger 共享一个实例，与 Close 并发；mu 保护 closed，并让写入与关闭互斥，
// 保证 Close 返回之后不再有写入落到文件。写文件放在锁内是为了这个互斥，轮转库自己也是整次写入持锁，不增加争用。
type logFile struct {
	mu sync.Mutex
	// closed 是否已关闭；只会从 false 变成 true。
	closed bool
	// rotating 真正写盘的轮转文件，非 nil。
	rotating *lumberjack.Logger
}

// Write 实现 io.Writer，写入轮转文件。
// 输入 p：一行完整日志。
// 返回：未关闭时是轮转库的结果；已关闭时丢弃 p 并按写成功返回，因为收尾之后的日志丢掉是约定，不是故障。
func (f *logFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return len(p), nil
	}
	return f.rotating.Write(p)
}

// Close 标记已关闭并关闭轮转文件；等正在进行的写入结束后才执行。
// 输入：无。
// 返回：关闭文件的错误。返回之后本实例不再碰 rotating，包级 Close 才能把它交给下一次 Init 复用。
func (f *logFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return f.rotating.Close()
}

// teeWriter 把同一行日志写到控制台与文件两路，两路互不影响。
// 不用 io.MultiWriter：它在第一路出错时提前返回，控制台不可写（终端已关闭、重定向到的磁盘写满）时文件也收不到日志，
// 而落盘正是为这种情况准备的。
// 并发：自身没有可变状态，串行化由上层处理器与 logFile 负责。
type teeWriter struct {
	// console 控制台一路，先写。
	console io.Writer
	// file 日志文件一路，后写。
	file io.Writer
}

// Write 实现 io.Writer，两路都写完才返回。
// 输入 p：一行完整日志。
// 返回：两路都成功时是 len(p)；有失败时是第一个失败的那一路的字节数与错误。
func (w teeWriter) Write(p []byte) (int, error) {
	consoleN, consoleErr := w.console.Write(p)
	fileN, fileErr := w.file.Write(p)
	if consoleErr != nil {
		return consoleN, consoleErr
	}
	return fileN, fileErr
}

// Init 按 c 接管进程日志，是唯一的初始化入口，进程启动时调用一次。
// 一次做完：按 Output 建输出（落盘走轮转）、按 Format 与 Level 建处理器、把 attrs 挂成每行都带的固定字段、
// 装成当前生效的输出，并把同一个处理器设成 slog 的默认处理器——标准库 log 的输出随之并入同一条通道。
// 输入 c：见 Config，零值等于控制台 JSON、info 级。attrs：固定字段（服务名、环境等），可为空，不得与保留字段重名。
// 返回：成功为 nil。日志文件建不出来或打不开时返回 *FileSetupError（Op=open），此时进程日志状态完全不变。
// 例：Init(Config{Level: LevelInfo, Output: OutputBoth, Filename: "./logs/app.log", MaxSize: 200}, slog.String("app", "svc"))。
// 可以嵌套：每次 Init 都记下之前的状态，由对应的那次 Close 还原，后进先出。
// 落盘可以反复 Init：路径与轮转参数都不变时复用上次关闭的轮转文件，不会多出后台协程，例外见 Close。
func Init(c Config, attrs ...slog.Attr) error {
	w, file, err := openOutput(c)
	if err != nil {
		return err
	}
	l := slog.New(buildHandler(w, c, attrs))

	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	live = &session{
		parent:      live,
		file:        file,
		prevCurrent: current.Load(),
		prevDefault: slog.Default(),
		prevOut:     stdlog.Writer(),
		prevFlags:   stdlog.Flags(),
	}
	current.Store(l)
	// net/http 等标准库在出错路径直接用 log.Printf，第三方库也可能直接用 slog 默认 logger；
	// 把默认 logger 换成同一个处理器，这些输出才不会绕过本通道、破坏结构化日志采集。
	// 它们不经门面的 output，所以不带 ctx 里的 trace_id、span_id 与 WithAttrs 字段。
	slog.SetDefault(l)
	return nil
}

// Close 撤销最近一次 Init：关闭那次打开的日志文件，并把当前输出、slog 默认 logger、
// 标准库 log 的输出与标志都还原到那次 Init 之前。
// 输入：无。
// 返回：无。没有可撤销的 Init 时什么都不做。关闭日志文件的错误被丢掉——收尾阶段的日志故障不该反向打爆业务，也没有人能处理它。
// 例：Init(a); Init(b); Close() → 回到 a；再 Close() → 回到缺省输出；再 Close() → 无事发生。
// 之后再用那次 Init 期间取到的旧 logger 写日志，文件这一路丢弃，不会重新打开文件；控制台一路照写。
// 已知残留：每组不同的路径与轮转参数会留下一个协程，嵌套几层就留几个，之后参数相同的 Init 复用它们，不再增加；
// 打开失败的 Init 每次也会留下一个。它们来自轮转库 lumberjack，上游没有提供停止的接口，协程泄漏检查要把它们算进去。
func Close() {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	s := live
	if s == nil {
		return
	}
	live = s.parent
	current.Store(s.prevCurrent)
	// 上一个默认 logger 若是标准库原生的那个，SetDefault 不会动标准库 log 的输出，所以输出与标志要显式写回。
	slog.SetDefault(s.prevDefault)
	stdlog.SetOutput(s.prevOut)
	stdlog.SetFlags(s.prevFlags)
	if s.file != nil {
		_ = s.file.Close()
		idleFiles = append(idleFiles, s.file.rotating)
	}
}

// takeIdleFile 从空闲表里取出一个与 want 轮转参数完全相同的轮转文件。
// 输入 want：刚按配置构造、还没打开过的轮转文件，非 nil。
// 返回：取到的那个，取出后不再留在表里，同时活动的两次 Init 因此不会共用一个；没有相同的就返回 want 本身。
// 不改旧实例的参数去凑：它的后台协程正在不加锁地读这些字段。
func takeIdleFile(want *lumberjack.Logger) *lumberjack.Logger {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	i := slices.IndexFunc(idleFiles, func(idle *lumberjack.Logger) bool { return sameRotation(idle, want) })
	if i < 0 {
		return want
	}
	idle := idleFiles[i]
	idleFiles = slices.Delete(idleFiles, i, i+1)
	return idle
}

// sameRotation 判断两个轮转文件的路径与轮转参数是否完全相同。
// 输入 a、b：非 nil。只比 openLogFile 会设置的字段，那里新增参数时这里要跟着加，否则会按旧参数轮转。
// 返回：全部相同为 true。路径按原文比，同一文件的两种写法算不同。
func sameRotation(a, b *lumberjack.Logger) bool {
	return a.Filename == b.Filename &&
		a.MaxSize == b.MaxSize &&
		a.MaxBackups == b.MaxBackups &&
		a.MaxAge == b.MaxAge &&
		a.Compress == b.Compress
}

// openOutput 按 c.Output 建输出。
// 输入 c：Output 认 file / both，其余当控制台；控制台一路取 c.Writer，nil 用 os.Stdout。
// 返回：写入目标；本次打开的日志文件（没有落盘时为 nil）；落盘失败时前两项为 nil，error 是 *FileSetupError。
func openOutput(c Config) (io.Writer, *logFile, error) {
	console := c.Writer
	if console == nil {
		console = os.Stdout
	}
	if c.Output != OutputFile && c.Output != OutputBoth {
		return console, nil, nil
	}
	rotating, err := openLogFile(c)
	if err != nil {
		return nil, nil, err
	}
	file := &logFile{rotating: rotating}
	if c.Output == OutputBoth {
		return teeWriter{console: console, file: file}, file, nil
	}
	return file, file, nil
}

// openLogFile 构造带轮转的日志文件（有参数相同的空闲实例就用它），并立即做零长度写入，让轮转库当场建目录、打开文件。
// 输入 c：Filename 为空回落 DefaultConfig().Filename；MaxSize / MaxBackups / MaxAge 为负按 0（交给轮转库缺省）。
// 返回：已打开的日志文件。路径是目录、目录建不出来或文件打不开时返回 nil 和 *FileSetupError（Op=open），不留半开的句柄；
// 打开失败的实例直接丢弃，不进空闲表。
// 已有文件以追加方式打开，不覆盖；新文件权限 0600、新目录权限 0755，由轮转库决定。
// 启动时就探测，是为了把「日志落不了盘」变成启动失败，而不是运行中静默丢日志。
// 路径是目录要自己先挡：轮转库遇到打不开的同名路径会把它改名成备份再新建文件，等于把调用方的目录挪走。
func openLogFile(c Config) (*lumberjack.Logger, error) {
	path := c.Filename
	if path == "" {
		path = DefaultConfig().Filename
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil, &FileSetupError{Path: path, Op: "open", Err: &os.PathError{Op: "open", Path: path, Err: syscall.EISDIR}}
	}
	file := takeIdleFile(&lumberjack.Logger{
		Filename:   path,
		MaxSize:    max(c.MaxSize, 0),
		MaxBackups: max(c.MaxBackups, 0),
		MaxAge:     max(c.MaxAge, 0),
		Compress:   c.Compress,
	})
	_, err := file.Write(nil)
	if err == nil {
		// 轮转库新建文件时拿到的句柄不是追加模式，同一路径上另一层 Init 写的行会被它覆盖；关掉重开一次就是追加模式。
		_ = file.Close()
		_, err = file.Write(nil)
	}
	if err != nil {
		return nil, &FileSetupError{Path: path, Op: "open", Err: err}
	}
	return file, nil
}

// buildHandler 按 c 的格式与级别构造处理器，并挂上固定字段。
// 输入 w：写入目标，非 nil；c：Format=="console" 用文本，否则 JSON，Level 经 parseLevel；attrs：固定字段，可为空。
// 返回：非 nil slog.Handler，带调用位置（AddSource）。
func buildHandler(w io.Writer, c Config, attrs []slog.Attr) slog.Handler {
	opts := &slog.HandlerOptions{Level: parseLevel(c.Level), AddSource: true}
	var h slog.Handler
	if c.Format == FormatConsole {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	if len(attrs) > 0 {
		h = h.WithAttrs(attrs)
	}
	return h
}

// parseLevel 把 Level 收成 slog.Level。
// 输入 level：只认 LevelDebug/LevelWarn/LevelError；LevelInfo 以及其它值（空串、大小写、空白）都回落 LevelInfo。
// 返回：对应级别。不做 trim——带空格视为非法，避免「看起来设了 warn 其实没设」。
// 例：parseLevel(LevelDebug) → slog.LevelDebug；parseLevel("DEBUG") → slog.LevelInfo。
func parseLevel(level Level) slog.Level {
	switch level {
	case LevelDebug:
		return slog.LevelDebug
	case LevelWarn:
		return slog.LevelWarn
	case LevelError:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
