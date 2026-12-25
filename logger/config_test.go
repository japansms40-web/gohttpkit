package logger

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	stdlog "log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// mustInit 调 Init 并在用例结束时 Close，保证进程级日志状态不泄漏到别的用例。
func mustInit(t *testing.T, c Config, attrs ...slog.Attr) {
	t.Helper()
	if err := Init(c, attrs...); err != nil {
		t.Fatalf("Init(%+v) 失败: %v", c, err)
	}
	t.Cleanup(Close)
}

// processLogState 是 Init / Close 会改动的进程级状态，用来断言「没变」或「已还原」。
type processLogState struct {
	current     *slog.Logger
	slogDefault *slog.Logger
	stdOut      io.Writer
	stdFlags    int
	live        *session
}

// failingWriter 是写不进去的输出，模拟终端已关闭或磁盘写满。
type failingWriter struct{ err error }

// Write 一个字节都不写，返回固定错误。
func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func snapshotLogState() processLogState {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	return processLogState{current: current.Load(), slogDefault: slog.Default(), stdOut: stdlog.Writer(), stdFlags: stdlog.Flags(), live: live}
}

func TestDefaultConfig_单点默认值(t *testing.T) {
	c := DefaultConfig()
	t.Logf("DefaultConfig = %+v", c)
	want := Config{Level: LevelInfo, Format: FormatJSON, Output: OutputConsole, Filename: "./logs/app.log"}
	if c != want {
		t.Fatalf("DefaultConfig() = %+v, want %+v", c, want)
	}
}

func TestParseLevel_非法值回落info(t *testing.T) {
	cases := []struct {
		name string
		in   Level
		want slog.Level
	}{
		{"debug", LevelDebug, slog.LevelDebug},
		{"info", LevelInfo, slog.LevelInfo},
		{"warn", LevelWarn, slog.LevelWarn},
		{"error", LevelError, slog.LevelError},
		{"空串兜底", "", slog.LevelInfo},
		{"大写不当debug", "DEBUG", slog.LevelInfo},
		{"大写不当info", "INFO", slog.LevelInfo},
		{"未知值兜底", "verbose", slog.LevelInfo},
		{"带空白不trim", " warn ", slog.LevelInfo},
		{"尾部空格不trim", "info ", slog.LevelInfo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseLevel(c.in)
			t.Logf("parseLevel(%q) → %v", c.in, got)
			if got != c.want {
				t.Errorf("parseLevel(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestInit_file写入指定路径并建目录(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "app.log")
	var console bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Format: FormatJSON, Output: OutputFile, Filename: path, Writer: &console})

	Info(t.Context(), "to-file-unique-xyz")

	data, err := os.ReadFile(path)
	t.Logf("path=%s err=%v body=%s", path, err, data)
	if err != nil {
		t.Fatalf("读日志文件失败(目录或文件未创建): %v", err)
	}
	if !strings.Contains(string(data), "to-file-unique-xyz") {
		t.Fatalf("日志未写入文件: %s", data)
	}
	if console.Len() != 0 {
		t.Fatalf("Output=file 不应写控制台: %s", console.String())
	}
}

func TestInit_启动时就创建日志文件(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eager", "app.log")
	mustInit(t, Config{Level: LevelError, Output: OutputFile, Filename: path})

	info, err := os.Stat(path)
	t.Logf("stat err=%v", err)
	if err != nil {
		t.Fatalf("Init 应当场建目录并创建日志文件，不等第一条日志: %v", err)
	}
	if info.Size() != 0 {
		t.Fatalf("探测写入应是零长度，文件大小 = %d", info.Size())
	}
}

func TestInit_both同时写控制台与文件(t *testing.T) {
	path := filepath.Join(t.TempDir(), "both.log")
	var console bytes.Buffer
	mustInit(t, Config{Level: "info", Format: "console", Output: "both", Filename: path, Writer: &console})

	Info(t.Context(), "both-unique-abc")

	fileData, err := os.ReadFile(path)
	t.Logf("console=%s file=%s err=%v", console.String(), fileData, err)
	if !strings.Contains(console.String(), "both-unique-abc") {
		t.Fatalf("both 模式未写入控制台: %s", console.String())
	}
	if err != nil || !strings.Contains(string(fileData), "both-unique-abc") {
		t.Fatalf("both 模式未写入文件: err=%v data=%s", err, fileData)
	}
}

func TestInit_both控制台写失败时文件仍收到日志(t *testing.T) {
	path := filepath.Join(t.TempDir(), "both.log")
	mustInit(t, Config{Level: LevelInfo, Output: OutputBoth, Filename: path, Writer: failingWriter{err: syscall.EIO}})

	Info(t.Context(), "console-broken-first")
	Info(t.Context(), "console-broken-second")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("file=%s", data)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("控制台不可写时文件仍应有 2 行，实际 %d 行: %s", len(lines), data)
	}
	for i, want := range []string{"console-broken-first", "console-broken-second"} {
		if !json.Valid([]byte(lines[i])) || !strings.Contains(lines[i], want) {
			t.Fatalf("第 %d 行应是含 %s 的完整 JSON: %s", i, want, lines[i])
		}
	}
}

func TestTeeWriter_两路都写完再返回第一个错误(t *testing.T) {
	consoleErr := errors.New("控制台不可写")
	fileErr := errors.New("磁盘写满")
	const line = "one full line\n"
	cases := []struct {
		name        string
		consoleErr  error
		fileErr     error
		wantN       int
		wantErr     error
		wantConsole string
		wantFile    string
	}{
		{"两路都成功", nil, nil, len(line), nil, line, line},
		{"控制台失败，文件仍写入", consoleErr, nil, 0, consoleErr, "", line},
		{"文件失败，控制台仍写入", nil, fileErr, 0, fileErr, line, ""},
		{"两路都失败，返回先写的控制台的错误", consoleErr, fileErr, 0, consoleErr, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var console, file bytes.Buffer
			w := teeWriter{console: writerOrFailure(&console, c.consoleErr), file: writerOrFailure(&file, c.fileErr)}

			n, err := w.Write([]byte(line))

			if n != c.wantN || !errors.Is(err, c.wantErr) {
				t.Fatalf("Write() = (%d, %v), want (%d, %v)", n, err, c.wantN, c.wantErr)
			}
			if console.String() != c.wantConsole || file.String() != c.wantFile {
				t.Fatalf("控制台 %q、文件 %q，want %q、%q", console.String(), file.String(), c.wantConsole, c.wantFile)
			}
		})
	}
}

// writerOrFailure 返回用例要的那一路输出：err 非 nil 时是写不进去的输出，否则就是 w。
func writerOrFailure(w io.Writer, err error) io.Writer {
	if err != nil {
		return failingWriter{err: err}
	}
	return w
}

func TestInit_Writer为nil且未知Output时写stdout(t *testing.T) {
	origStdout := os.Stdout
	t.Cleanup(func() { os.Stdout = origStdout })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	mustInit(t, Config{Level: LevelInfo, Format: FormatJSON, Output: "syslog"})
	Info(t.Context(), "unknown-output-stdout")

	os.Stdout = origStdout
	_ = w.Close()
	stdoutData, _ := io.ReadAll(r)
	t.Logf("stdout=%s", stdoutData)
	if !strings.Contains(string(stdoutData), "unknown-output-stdout") {
		t.Fatalf("Writer 为 nil、Output 未知时应回落 stdout: %s", stdoutData)
	}
}

func TestInit_空Filename回落默认路径(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	mustInit(t, Config{Level: LevelInfo, Format: FormatJSON, Output: OutputFile})

	Info(t.Context(), "default-path-msg")

	data, err := os.ReadFile(filepath.Join(dir, "logs", "app.log"))
	t.Logf("default path body=%s err=%v", data, err)
	if err != nil {
		t.Fatalf("空 Filename 应回落 ./logs/app.log: %v", err)
	}
	if !strings.Contains(string(data), "default-path-msg") {
		t.Fatalf("默认路径未写入: %s", data)
	}
}

func TestInit_落盘失败返回FileSetupError且进程日志状态不变(t *testing.T) {
	dir := t.TempDir()
	notDir := filepath.Join(dir, "afile")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		path string
	}{
		{"父路径是普通文件", filepath.Join(notDir, "sub", "app.log")},
		{"路径本身是目录", dir},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := snapshotLogState()
			for _, output := range []Output{OutputFile, OutputBoth} {
				err := Init(Config{Level: LevelInfo, Output: output, Filename: c.path})
				assertFileSetup(t, err, "open", c.path)
				var fe *FileSetupError
				if !errors.As(err, &fe) || fe.Err == nil {
					t.Fatal("应带底层 Err")
				}
			}
			if after := snapshotLogState(); after != before {
				t.Fatalf("Init 失败后进程日志状态变了:\nbefore=%+v\nafter=%+v", before, after)
			}
		})
	}
	// 路径是目录时不能交给轮转库：它会把这个目录改名成备份再新建同名文件。
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("调用方的目录应原样保留: info=%v err=%v", info, err)
	}
	var pathErr *fs.PathError
	if err := Init(Config{Output: OutputFile, Filename: dir}); !errors.As(err, &pathErr) {
		t.Fatalf("路径是目录时内层应是 *fs.PathError: %v", err)
	}
}

func TestInit_零值回落info且走JSON(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Writer: &buf})

	Debug(t.Context(), "zero-debug-should-drop")
	Info(t.Context(), "zero-info-keep")

	t.Logf("zero config body=%s", buf.String())
	if strings.Contains(buf.String(), "zero-debug-should-drop") {
		t.Fatal("空 Level 应回落 info，debug 不应写出")
	}
	if !strings.Contains(buf.String(), `"msg":"zero-info-keep"`) {
		t.Fatalf("空 Format 应按 JSON 写出 info: %s", buf.String())
	}
}

func TestInit_非法Format按JSON(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Format: "XML", Writer: &buf})

	Info(t.Context(), "xml-as-json")

	t.Logf("illegal format body=%s", buf.String())
	if !json.Valid(bytes.TrimSpace(buf.Bytes())) {
		t.Fatalf("非 console 的 Format 应按 JSON: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `"msg":"xml-as-json"`) {
		t.Fatalf("JSON 行缺少 msg: %s", buf.String())
	}
}

func TestInit_FormatConsole走文本(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Format: FormatConsole, Writer: &buf})

	Info(t.Context(), "console-line")

	t.Logf("console body=%s", buf.String())
	if json.Valid(bytes.TrimSpace(buf.Bytes())) {
		t.Fatalf("FormatConsole 不应产出 JSON: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "console-line") {
		t.Fatalf("文本行缺少消息: %s", buf.String())
	}
}

func TestInit_LevelError过滤低级别(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelError, Format: FormatJSON, Writer: &buf})

	Debug(t.Context(), "drop-debug")
	Info(t.Context(), "drop-info")
	Warn(t.Context(), "drop-warn")
	Error(t.Context(), "keep-error")

	body := buf.String()
	t.Logf("error-level body=%s", body)
	for _, drop := range []string{"drop-debug", "drop-info", "drop-warn"} {
		if strings.Contains(body, drop) {
			t.Fatalf("LevelError 不应写出 %s: %s", drop, body)
		}
	}
	if !strings.Contains(body, `"msg":"keep-error"`) {
		t.Fatalf("LevelError 应写出 error: %s", body)
	}
}

func TestInit_LevelDebug放行Debug(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelDebug, Format: FormatJSON, Writer: &buf})

	Debug(t.Context(), "debug-ok")

	t.Logf("debug body=%s", buf.String())
	if !strings.Contains(buf.String(), `"msg":"debug-ok"`) {
		t.Fatalf("LevelDebug 应写出 debug: %s", buf.String())
	}
}

func TestInit_AddSource指向业务调用点(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Format: FormatJSON, Writer: &buf})

	Info(t.Context(), "src-line")

	t.Logf("source body=%s", buf.String())
	if !strings.Contains(buf.String(), "config_test.go") {
		t.Fatalf("处理器应 AddSource 到测试调用点: %s", buf.String())
	}
}

func TestInit_固定字段出现在每一行且自动带trace_id(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Writer: &buf}, slog.String("app", "svc"), slog.Int64("job_id", 42))

	Info(WithTraceID(t.Context(), "fixed-trace"), "first")
	Named("mod").Info("second")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	t.Logf("lines=%v", lines)
	if len(lines) != 2 {
		t.Fatalf("应有 2 行，实际 %d 行: %s", len(lines), buf.String())
	}
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("第 %d 行不是 JSON: %v", i, err)
		}
		if m["app"] != "svc" || m["job_id"] != float64(42) {
			t.Fatalf("第 %d 行缺固定字段: %v", i, m)
		}
	}
	if !strings.Contains(lines[0], `"trace_id":"fixed-trace"`) {
		t.Fatalf("Init 安装的处理器应自动带 trace_id: %s", lines[0])
	}
}

func TestInit_已有文件追加不覆盖(t *testing.T) {
	path := filepath.Join(t.TempDir(), "append.log")
	for _, msg := range []string{"first-line", "second-line"} {
		if err := Init(Config{Level: LevelInfo, Output: OutputFile, Filename: path}); err != nil {
			t.Fatal(err)
		}
		Info(t.Context(), msg)
		Close()
	}

	data, err := os.ReadFile(path)
	t.Logf("append body=%s err=%v", data, err)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "first-line") || !strings.Contains(string(data), "second-line") {
		t.Fatalf("应追加而不是覆盖: %s", data)
	}
}

func TestInit_新日志文件权限600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "perm.log")
	mustInit(t, Config{Output: OutputFile, Filename: path})

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got := info.Mode().Perm()
	t.Logf("perm=%o", got)
	if got != 0o600 {
		t.Fatalf("日志文件权限 = %o, want 0600", got)
	}
}

func TestOpenLogFile_轮转参数传给轮转库且负数按0(t *testing.T) {
	cases := []struct {
		name         string
		in           Config
		wantSize     int
		wantBackups  int
		wantAge      int
		wantCompress bool
	}{
		{"原样传递", Config{MaxSize: 200, MaxBackups: 20, MaxAge: 7, Compress: true}, 200, 20, 7, true},
		{"零值交给轮转库缺省", Config{}, 0, 0, 0, false},
		{"负数按0", Config{MaxSize: -1, MaxBackups: -2, MaxAge: -3}, 0, 0, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Filename = filepath.Join(t.TempDir(), "rotate.log")
			file, err := openLogFile(c.in)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = file.Close() })
			t.Logf("Filename=%s MaxSize=%d MaxBackups=%d MaxAge=%d Compress=%v", file.Filename, file.MaxSize, file.MaxBackups, file.MaxAge, file.Compress)
			if file.Filename != c.in.Filename || file.MaxSize != c.wantSize || file.MaxBackups != c.wantBackups || file.MaxAge != c.wantAge || file.Compress != c.wantCompress {
				t.Fatalf("轮转参数与期望不符")
			}
		})
	}
}

func TestInit_超过MaxSize时切出历史文件(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rotate.log")
	mustInit(t, Config{Level: LevelInfo, Output: OutputFile, Filename: path, MaxSize: 1})

	chunk := strings.Repeat("x", 64*1024)
	for range 20 {
		Info(t.Context(), "big", slog.String("payload", chunk))
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("写入约 1.3MB 后目录里有 %d 个文件", len(entries))
	if len(entries) < 2 {
		t.Fatalf("单文件上限 1MB，写入约 1.3MB 后应切出历史文件，目录里只有 %d 个文件", len(entries))
	}
}

func TestInit_标准库log与slog默认logger并入同一通道(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Writer: &buf}, slog.String("app", "svc"))

	// 与 net/http 在 idle 连接上读到脏字节时打的那行同构：它走标准库全局 log，不经过本门面。
	stdlog.Printf("Unsolicited response received on idle HTTP channel starting with %q", "\x05\x03")
	slog.Default().Info("third-party-slog-line")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	t.Logf("lines=%v", lines)
	if len(lines) != 2 {
		t.Fatalf("标准库 log 与 slog 默认 logger 各应产生 1 行，实际 %d 行: %s", len(lines), buf.String())
	}
	wantMsgs := []string{"Unsolicited response received on idle HTTP channel", "third-party-slog-line"}
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("第 %d 行不是 JSON（裸文本会破坏结构化采集）: %v\n%s", i, err, line)
		}
		msg, _ := m["msg"].(string)
		if !strings.Contains(msg, wantMsgs[i]) || m["level"] != "INFO" || m["app"] != "svc" {
			t.Fatalf("第 %d 行 = %v", i, m)
		}
	}
}

func TestInit_slog默认logger不带ctx字段而门面带(t *testing.T) {
	var buf bytes.Buffer
	mustInit(t, Config{Level: LevelInfo, Writer: &buf})

	ctx := WithAttrs(WithTraceID(t.Context(), "tid-default"), slog.String("account_id", "u1"))
	slog.Default().InfoContext(ctx, "third-party-with-ctx")
	Info(ctx, "via-facade")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	t.Logf("lines=%v", lines)
	if len(lines) != 2 {
		t.Fatalf("应有 2 行，实际 %d 行: %s", len(lines), buf.String())
	}
	if strings.Contains(lines[0], FieldTraceID) || strings.Contains(lines[0], "account_id") {
		t.Fatalf("slog 默认 logger 不经门面，不应带 ctx 字段: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"trace_id":"tid-default"`) || !strings.Contains(lines[1], `"account_id":"u1"`) {
		t.Fatalf("门面日志应带 ctx 里的 trace_id 与通用字段: %s", lines[1])
	}
}

func TestClose_还原进程日志状态(t *testing.T) {
	before := snapshotLogState()
	path := filepath.Join(t.TempDir(), "close.log")
	if err := Init(Config{Level: LevelInfo, Output: OutputFile, Filename: path}); err != nil {
		t.Fatal(err)
	}
	during := snapshotLogState()
	if during.current == before.current || during.slogDefault == before.slogDefault || during.live == nil {
		t.Fatalf("Init 应替换当前输出与 slog 默认 logger: %+v", during)
	}

	Close()

	if after := snapshotLogState(); after != before {
		t.Fatalf("Close 应把进程日志状态还原到 Init 之前:\nbefore=%+v\nafter=%+v", before, after)
	}
	Info(t.Context(), "after-close-should-not-reach-file")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("file after close=%q", data)
	if strings.Contains(string(data), "after-close-should-not-reach-file") {
		t.Fatalf("Close 之后不应再写入那次 Init 的日志文件: %s", data)
	}
}

func TestClose_之后旧logger的写入不重新打开文件(t *testing.T) {
	for _, output := range []Output{OutputFile, OutputBoth} {
		t.Run(string(output), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "stale.log")
			var console bytes.Buffer
			if err := Init(Config{Level: LevelInfo, Output: output, Filename: path, Writer: &console}); err != nil {
				t.Fatal(err)
			}
			stale := slog.Default()
			derived := stale.With(slog.String("module", "third-party"))
			Close()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}

			stale.Info("stale-after-close")
			derived.Info("derived-after-close")

			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Close 之后的写入应丢弃，不应重新创建日志文件: err=%v", err)
			}
		})
	}
}

func TestClose_与旧logger的写入并发时返回后文件不再增长(t *testing.T) {
	path := filepath.Join(t.TempDir(), "race.log")
	if err := Init(Config{Level: LevelInfo, Output: OutputFile, Filename: path}); err != nil {
		t.Fatal(err)
	}
	stale := slog.Default()
	stop := make(chan struct{})
	var started, done sync.WaitGroup
	for range 4 {
		started.Add(1)
		done.Go(func() {
			stale.Info("before-close")
			started.Done()
			for {
				select {
				case <-stop:
					stale.Info("after-close")
					return
				default:
					stale.Info("racing-close")
				}
			}
		})
	}
	started.Wait()

	Close()

	atClose, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	close(stop)
	done.Wait()
	final, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Close 返回时 %d 字节，写入全部结束后 %d 字节", len(atClose), len(final))
	if strings.Count(string(atClose), "before-close") != 4 {
		t.Fatal("Close 之前的写入应已落盘")
	}
	if len(final) != len(atClose) {
		t.Fatalf("Close 返回后文件还在增长: %d → %d 字节", len(atClose), len(final))
	}
}

// liveFiles 返回还没撤销的各层 Init 正在写的轮转文件，由内到外；没有落盘的层不出现。
func liveFiles() []*lumberjack.Logger {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	var files []*lumberjack.Logger
	for s := live; s != nil; s = s.parent {
		if s.file != nil {
			files = append(files, s.file.rotating)
		}
	}
	return files
}

// initFile 按 c 落盘初始化，返回这次 Init 用的轮转文件；由调用方负责 Close。
func initFile(t *testing.T, c Config) *lumberjack.Logger {
	t.Helper()
	c.Output = OutputFile
	if err := Init(c); err != nil {
		t.Fatalf("Init(%+v) 失败: %v", c, err)
	}
	return liveFiles()[0]
}

func TestInitClose_同参数反复落盘协程数不增长(t *testing.T) {
	const (
		rounds    = 30
		waitLimit = 3 * time.Second // 别的用例留下的协程可能还在退出，轮询的上限
	)
	cases := []struct {
		name  string
		depth int // 每轮嵌套几层同参数的 Init
	}{
		{"单层", 1},
		{"嵌套两层", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := Config{Level: LevelInfo, Filename: filepath.Join(t.TempDir(), "churn.log"), MaxSize: 1, MaxBackups: 2}
			round := func() {
				for range c.depth {
					initFile(t, cfg)
				}
				Info(t.Context(), "churn")
				for range c.depth {
					Close()
				}
			}
			round() // 第一轮留下的协程是上限，之后不能再多
			before := runtime.NumGoroutine()

			for range rounds {
				round()
			}

			deadline := time.Now().Add(waitLimit)
			for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			after := runtime.NumGoroutine()
			t.Logf("协程数 第一轮之后=%d 再跑 %d 轮之后=%d", before, rounds, after)
			if after > before {
				t.Fatalf("协程数从 %d 增长到 %d", before, after)
			}
			data, err := os.ReadFile(cfg.Filename)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), `"msg":"churn"`); got != rounds+1 {
				t.Fatalf("文件里有 %d 行, want %d", got, rounds+1)
			}
		})
	}
}

func TestInitClose_并发落盘时同一个轮转文件不被两次Init同时拿到(t *testing.T) {
	const workers = 8
	cfg := Config{Level: LevelInfo, Output: OutputFile, Filename: filepath.Join(t.TempDir(), "parallel.log")}
	initFile(t, cfg) // 先把文件建好：轮转库的几个实例同时新建同一个文件会互相改名，那是它自己的限制，不是这里要测的
	Close()
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range 20 {
				if err := Init(cfg); err != nil {
					t.Error(err)
					return
				}
				Info(t.Context(), "parallel")
				Close()
			}
		})
	}
	wg.Wait()

	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	seen := map[*lumberjack.Logger]bool{}
	for _, idle := range idleFiles {
		if idle.Filename != cfg.Filename {
			continue
		}
		if seen[idle] {
			t.Fatal("同一个轮转文件在空闲表里出现两次，说明曾被两次 Init 同时使用")
		}
		seen[idle] = true
	}
	t.Logf("%d 个协程跑完后，空闲表里有 %d 个该路径的轮转文件", workers, len(seen))
	if len(seen) == 0 || len(seen) > workers {
		t.Fatalf("空闲的轮转文件有 %d 个, want 1 到 %d 个", len(seen), workers)
	}
}

func TestInit_嵌套同路径时两层各用各的文件(t *testing.T) {
	cfg := Config{Level: LevelInfo, Filename: filepath.Join(t.TempDir(), "nested.log")}
	for _, round := range []string{"新建", "复用"} { // 第二轮两层都从空闲表取，仍不能取到同一个
		t.Run(round, func(t *testing.T) {
			outer := initFile(t, cfg)
			inner := initFile(t, cfg)
			Info(t.Context(), round+"-inner")
			Close()
			Info(t.Context(), round+"-outer")
			Close()

			if inner == outer {
				t.Fatal("同时活动的两次 Init 共用了一个轮转文件，内层 Close 会关掉外层正在写的句柄")
			}
			data, err := os.ReadFile(cfg.Filename)
			t.Logf("body=%s err=%v", data, err)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{round + "-inner", round + "-outer"} {
				if strings.Count(string(data), want) != 1 {
					t.Fatalf("文件里应恰好有一行 %s: %s", want, data)
				}
			}
		})
	}
}

func TestInit_复用轮转文件后新日志写入而旧logger仍被丢弃(t *testing.T) {
	cfg := Config{Level: LevelInfo, Filename: filepath.Join(t.TempDir(), "reuse.log"), MaxSize: 1}
	first := initFile(t, cfg)
	stale := slog.Default()
	Info(t.Context(), "first-session")
	Close()

	second := initFile(t, cfg)
	stale.Info("stale-while-reused")
	Info(t.Context(), "second-session")
	Close()
	stale.Info("stale-after-reuse")

	if second != first {
		t.Fatal("轮转参数完全相同，应复用已关闭的轮转文件")
	}
	data, err := os.ReadFile(cfg.Filename)
	t.Logf("body=%s err=%v", data, err)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "first-session") || !strings.Contains(string(data), "second-session") {
		t.Fatalf("两次 Init 期间的日志都应落盘: %s", data)
	}
	if strings.Contains(string(data), "stale") {
		t.Fatalf("Close 之前取到的旧 logger 不该经复用的文件写进来: %s", data)
	}
}

func TestInit_轮转参数有一项不同就不复用(t *testing.T) {
	dir := t.TempDir()
	base := Config{Filename: filepath.Join(dir, "base.log"), MaxSize: 1, MaxBackups: 2, MaxAge: 3}
	first := initFile(t, base)
	Close()
	cases := []struct {
		name   string
		mutate func(c *Config)
	}{
		{"路径", func(c *Config) { c.Filename = filepath.Join(dir, "other.log") }},
		{"MaxSize", func(c *Config) { c.MaxSize++ }},
		{"MaxBackups", func(c *Config) { c.MaxBackups++ }},
		{"MaxAge", func(c *Config) { c.MaxAge++ }},
		{"Compress", func(c *Config) { c.Compress = true }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			changed := base
			c.mutate(&changed)
			got := initFile(t, changed)
			Close()
			if got == first {
				t.Fatal("参数不同却复用了，日志会按旧参数轮转")
			}
		})
	}
	again := initFile(t, base)
	Close()
	if again != first {
		t.Fatal("参数改回来之后应复用最初的那个")
	}
}

func TestInit_打开失败的轮转文件不再复用(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	cfg := Config{Filename: filepath.Join(dir, "app.log")}
	first := initFile(t, cfg)
	Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // 目录换成同名普通文件，打不开
		t.Fatal(err)
	}
	failing := cfg
	failing.Output = OutputFile
	assertFileSetup(t, Init(failing), "open", cfg.Filename)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	again := initFile(t, cfg)
	Close()
	if again == first {
		t.Fatal("打开失败的轮转文件不该回到空闲表")
	}
}

func TestClose_嵌套后进先出且多调无害(t *testing.T) {
	before := snapshotLogState()
	var outer, inner bytes.Buffer
	if err := Init(Config{Level: LevelInfo, Writer: &outer}); err != nil {
		t.Fatal(err)
	}
	if err := Init(Config{Level: LevelInfo, Writer: &inner}); err != nil {
		t.Fatal(err)
	}

	Info(t.Context(), "to-inner")
	Close()
	Info(t.Context(), "to-outer")
	Close()
	Info(t.Context(), "to-default")
	Close()
	Close()

	t.Logf("outer=%s inner=%s", outer.String(), inner.String())
	if !strings.Contains(inner.String(), "to-inner") || strings.Contains(inner.String(), "to-outer") {
		t.Fatalf("内层应只收到 to-inner: %s", inner.String())
	}
	if !strings.Contains(outer.String(), "to-outer") || strings.Contains(outer.String(), "to-inner") || strings.Contains(outer.String(), "to-default") {
		t.Fatalf("外层应只收到 to-outer: %s", outer.String())
	}
	if after := snapshotLogState(); after != before {
		t.Fatalf("两次 Close 之后应回到最初状态，多余的 Close 不应再改动:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func TestInitClose_并发与打日志混跑不炸(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				if err := Init(Config{Level: LevelDebug, Writer: io.Discard}); err != nil {
					t.Error(err)
					return
				}
				Close()
			}
		}()
		go func() {
			defer wg.Done()
			ctx := WithTraceID(t.Context(), "race")
			for j := range 100 {
				Info(ctx, "concurrent", slog.Int("j", j))
				_ = Enabled(ctx, slog.LevelDebug)
			}
		}()
	}
	wg.Wait()
	if snapshotLogState().live != nil {
		t.Fatal("每次 Init 都配了一次 Close，跑完后不应还有未撤销的 Init")
	}
}
