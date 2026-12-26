# 更新日志

格式参照 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [`docs/VERSIONING.md`](docs/VERSIONING.md)，
发布流程见 [`docs/RELEASE.md`](docs/RELEASE.md)。每个版本按「破坏 / 新增 / 变更 / 修复 / 弃用 / 安全」分组，空组省略。

## [Unreleased]

## [v0.20.0] - 2026-12-26

> `go` 指令上调、`deflate` 的返回时机有变化，升 minor。

### 变更

- `go.mod` 的 `go` 指令从 1.27.1 上调到 1.27.5（含标准库漏洞修复），下游须使用 Go 1.27.5 及以上。
- `httpx`：`deflate` 响应要等整个响应结束才返回，与 gzip、br、zstd 一致；对端发完压缩流却不结束响应时，
  原来直接成功，现在等到调用方 ctx 或 `Options.Timeout` 到期后报错。压缩流后面的多余字节仍然忽略。

### 修复

- `httpx`：压缩流本身完整、但响应没收齐时（少于 `Content-Length`、缺分块结束块、多个 zstd 帧只到了前几个），`deflate` 与 `zstd`
  不再把残缺正文当成功返回，改报 `*errors.RetryableError`（`Attempts` 为 1，包着 `io.ErrUnexpectedEOF` 等读错），与 gzip、br 一致；库内不重发。
- `httpx`：读 `deflate`（zlib 封装）的预置字典标识时调用方 ctx 结束，返回 `*ReadResponseBodyError`，不再报成 `*ContentEncodingError`。

## [v0.19.0] - 2026-12-25

### 新增

- `geo`：`IANATimezoneForNewProfile` 按国家查 IANA 时区名，覆盖 `TimezoneOffsetForCountry` 认识的全部 216 国，给第一次为账号定画像的场景用；
  结果要随账号存下来。`IANATimezoneForCountry` 仍只收原来的 78 国、取值不变，已有账号没存过时区时继续用它，免得换时区。

## [v0.18.0] - 2026-12-25

> 默认行为有变化，升 minor。agentguard 随 `tools/agentguard/v0.3.0` 发布。

### 变更

- `httpx`：交易日志的 `proxy` 字段只留协议、主机、端口，不再带用户名口令；代理 URL 无法可靠解析时写 `invalid_proxy_url`。
- `httpx`：SOCKS5 代理一次拨号（含握手）最长 30 秒，`Options.Timeout` 设得更长也不放宽。
- `httpx`：自动跟随重定向时不再由标准库补 `Referer`，上一跳的完整 URL（含查询串）不会带给目标站；
  `HTTPClient.CheckRedirect` 默认不再是 nil，次数上限仍是 10，错误文案不变。
- `httpx`：`Path` 是绝对 URL 时 `referer` 等于 `BaseURL`，不再把两个 URL 拼在一起。
- `httpx`：`Path` 自带查询串或片段时，`referer` 只取前面的路径，不再把查询参数带给目标站。
- `httpx`：严格白名单的头名一律以小写发出；同名多种写法时小写优先，大写的 `Host`、`Content-Length` 覆盖现在生效。
- `httpx`：读响应体时调用方 ctx 结束，返回 `*ReadResponseBodyError`，不再归为可重试；带自定义 cause 的取消同样不重试。
- `errors.IsRetryableNetworkError`：请求 URL 不参与关键词匹配，主机名或路径里碰巧含 `timeout`、`eof` 等字样时不再被误判为可重试。
- `httpx`：SOCKS5 代理拒绝凭据（用户名口令被拒、没有可接受的认证方式）默认不再重试，返回 `*errors.Error`，
  与 HTTP 代理的 407 一致；连不上代理、代理回复目标不可达等仍可重试。自带 `RetryPolicy.IsRetryable` 的不受影响。
- `netproxy.ApplyProxyToTransport`：接 SOCKS5 时清空 Transport 已有的 `Proxy`，环境里配了 `HTTPS_PROXY` 也不会再经 SOCKS5 去连它；
  接 HTTP / HTTPS 代理时仍不动已有的 `DialContext`。
- `logger`：`Output=both` 时控制台与文件两路各自写入，一路失败不影响另一路；`Close` 之后迟到的写入直接丢弃，不会重新打开日志文件。
- agentguard：治理守卫多认几种间接放宽：`.golangci.yml` 里没有专门规则的 linter 设置有新增或变更就报；
  覆盖率门禁除 `?=` 外也认 `=`、`:=`、`::=` 与带 `override`、`export` 前缀的赋值；新增跳过用例的检查包含 `tb.Skip`。
- agentguard：豁免标记收紧：「治理豁免」的理由必须与标记写在同一行；「行为变更」只认行首，后接冒号加说明，或单独一行，
  句中提到（如「不涉及行为变更」）不再算标记。
- agentguard：收尾检查在工作区干净时也跑治理守卫；已提交的放宽认提交说明里的标记，未提交的不认。
- agentguard：`check-errors` 禁止点导入 gohttpkit 的 `errors` 包，并跳过 `testdata/`；`check-style` 的 lock-defer 识别带标签的加锁语句。
- agentguard：命令检查补齐漏拦：组合短选项（`-uf`、`-qd`）、子模块 tag、反斜杠续行、控制语句与 `timeout` / `sudo` / `xargs` 之后的命令、
  `cd` 之后的相对路径删除、`bash -ec` 一类写法、粘连的重定向、仓库外的 `.git` 与放行标记；参数数组形式的命令按词检查，
  提交说明里的撇号不再吞掉后面的选项。
- agentguard：命令检查继续补齐漏拦：任意位置的重定向（`echo A=1>.env`、`>log git push --force`）；`选项=值`、`@文件`、粘连短选项
  与经管道进 xargs / shell 的凭据；`pushd` / `popd` 之后的相对路径删除、嵌套仓库的 `.git`；从仓库外写仓库内的 `.git` 与凭据、
  从仓库外切进仓库执行的 git 命令。
- agentguard：命令检查再补几处漏拦：git 长选项的无歧义缩写（`--no-verif`、`--force-w` 等）与 `rm --recursive` 的缩写；
  命令替换（`$(…)` 与反引号，含双引号里的）中的命令，以及没加引号的命令替换之后的选项（`git push origin $(echo a) --force`），
  单引号里的与转义的仍放行；`git commit` / `git merge` 用 `-F`、`--file` 给的说明文件，以及 `git merge -m` 的说明里自写的「治理豁免」
  （说明文件只读仓库与系统临时目录里的前 1 MiB，读不到的放行）；经管道或 here-string 进 `tar -T -`、`zip -@` 的凭据文件名。
  说明的双引号里没转义的反引号会被 shell 执行，里面是被禁命令或凭据文件时现在会拒绝，只当文字写请改用单引号。
- agentguard：减少误拦：没加引号的命令替换之后的打印文字不再当成另一条命令（如 `echo $(date) .env`）；`grep -v .env` 筛过的清单
  可以交给 `xargs`、`tar -T -`、`zip -@`；`$'…'` 里的 `\'` 不再当成引号结束（如 `git commit -m $'fix: don\'t commit .env'`）。
- agentguard：减少误拦：jq / `gh --jq` 过滤器、忽略规则、grep / rg / `git ls-files` 的模式、公钥与提交说明里的凭据文件名，粘连取值的短选项（`-uno`、`-mfix`），
  只是提到「治理豁免」的提交说明，git 自己生成的 `Reapply "…"` 与复数形式的 `Merge …` 标题。

### 修复

- `errors`：`IsKind` 遇到接口字段里装着切片等不可比较值的 Kind 时返回 false，不再 panic。
- `errors`：值为 nil 的 `*RetryableError` 可以安全调用 `Error`、`Unwrap`；`IsHTTPStatus` 遇到错误链上值为 nil 的 `*HTTPStatusError` 返回 false。
- `httpx`：带 `content-encoding` 头的空响应体（HEAD、204、304 等）返回空体，不再报解码错误；被截断的 zstd 响应不再当成空体成功。
- `httpx`：`deflate` 支持标准的 zlib 封装，裸流照旧可用。
- `httpx`：`Path` 已带查询串时，`Params` 用 `&` 接在后面，不再出现两个问号。
- `geo`：巴拉圭（PY）时区偏移改为全年 UTC-3（-10800 秒）。
- `logger`：路径与轮转参数不变时，反复 `Init` / `Close` 不再每次多留一个后台协程。
- `logger`：同一路径嵌套 `Init` 且日志文件由外层新建时，外层的日志不再覆盖内层写的行。

## [v0.17.0] - 2026-10-11

> 含破坏性变更。agentguard 随 `tools/agentguard/v0.2.0` 发布。

### 破坏

- `logger`：删除 `SetConfig`、`SetHandler`、`SetLogger`、`Default`，全进程只留 `Init` 一个初始化入口，不走弃用周期（维护者决定）。
  迁移见 [`docs/VERSIONING.md`](docs/VERSIONING.md) 的 v0.17.0 段落。
- `logger.Config`：`FilePath` 改名 `Filename`。
- `logger`：落盘失败不再 panic，由 `Init` 返回 `*FileSetupError`（`Op` 只有 `open`），失败时进程日志状态不变。
- `logger` 不再是「只依赖标准库」：新增直接依赖 `gopkg.in/natefinch/lumberjack.v2`，下游间接带上。
- `logger`：ctx 里的 `trace_id` / `span_id` / `WithAttrs` 字段只写进门面日志；经 `slog.Default()` 或标准库 `log` 打出的日志
  仍并入同一条通道，但不再带这些字段（内部的 handler 包装已删除，字段改在门面出口写入）。

### 新增

- `logger.Init(Config, attrs...)`：唯一的初始化入口。按配置建输出（落盘走轮转，启动时即探测能否打开）、挂每行都带的固定字段，
  并把标准库 `log` 与 `slog` 默认 logger 的输出并入同一条通道。
- `logger.Close()`：撤销最近一次 `Init`，关闭日志文件并还原进程日志状态；`Init` / `Close` 可嵌套，后进先出。
- `logger.Enabled(ctx, level)`：在拼装昂贵字段前判断该级别是否会写出。
- `logger.Config` 新增 `MaxSize`、`MaxBackups`、`MaxAge`、`Compress`（轮转）与 `Writer`（控制台一路的去向）。
- `logger/loggertest`：`Capture(tb, level, attrs...)` 走 `Init` 把日志接进内存，返回结构化记录，用例结束自动还原。
- agentguard v0.2.0：新增 `check-style`（lock-defer / event-decl / panic-placement / root-ctx / helper-placement）、
  `check-agents-docs`（共享段正本、Cursor glob）、`check-commit-msg`（标题 / scope / 测试行 / 会话尾注，支持 `--range`）。
- `.agentguard.yml` 新增 `commit.scopes`、`style.helper_placement`、`style.helper_placement_exempt`、`style.root_ctx_allow`（静态检查读 HEAD 上的配置）。

### 变更

- 治理守卫覆盖全部 `MIN_*COVERAGE`，逐包覆盖率门禁下调不再漏拦。
- `.golangci.yml` 启用 modernize、usetesting，并新增 forbidigo 规则禁 `logger.Debug/Info/Warn/Error`。

### 修复

- agentguard：`repoRoot` 不再受钩子导出的 `GIT_DIR` 影响。

## [v0.15.0] - 2026-09-28

> 含新增导出 API，升 minor。agentguard 的 `check-pkg-doc` 修复随 `tools/agentguard/v0.1.6` 发布。

### 新增

- `logger.DebugEvent` / `logger.ErrorEvent` 与 `(*logger.Logger).DebugEvent` / `ErrorEvent`：补齐 debug、error 两级的事件日志，
  语义同 `InfoEvent` / `WarnEvent`（Name 只求值一次，msg 与 event 同值，attrs 不被修改）。此前只有 info / warn 两级，
  「只打事件」的规则下 error 级日志没有合规写法。
- `httpx.EventHTTPBodyClose`（`http.body_close_failed`）：关闭响应体失败的机器事件。

### 修复

- `tools/agentguard check-pkg-doc`：紧贴 `package` 子句、只含指令的注释（如文件级 `//nolint:goconst // 理由`）不再被当成包注释报违规。
  这类指令必须紧贴 `package` 才对整个文件生效，`go/ast` 的 `CommentGroup.Text()` 与 `go doc` 也都不把它当文档。

### 变更

- 解压层关闭响应体失败的日志由自由文案 `msg="failed to close response body"` 改为 `ErrorEvent`：
  级别仍为 error，`error` 字段不变，`msg` 与 `event` 均为 `http.body_close_failed`。按旧 msg 文案过滤的接入方改按 `event` 过滤。

## [v0.14.0] - 2026-09-28

> 含一项导出 API 删除（`geo.MobileLocaleForCountry`），升 minor。agentguard 的 `check-pkg-doc` 随 `tools/agentguard/v0.1.5` 发布。

### 破坏

- 删除 `geo.MobileLocaleForCountry`（及 `geo/locale_mobile.go` 的 Android 下划线 locale 表）：它与子包 `localemobile` 的
  `DeviceLocaleForCountry` 是同一事实的两份数据（去 script、旧语言码换新码后相同），且已在 MO 上不一致（`zh_HK` vs `zh_MO_#Hant`）。
  按维护者决定未经弃用周期直接删除。迁移：Android locale 取值改用 `localemobile` 的五个 `XxxForCountry`；
  需要无 script 的 `zh_CN` 形态时由调用方从 `DeviceLocaleForCountry` 裁剪。

### 新增

- `geo.LookupCountry(table, country)`：按本包统一语义（trim + 大写归一化、空或未命中返回 `*geo.UnknownCountryError`）查任意「国家码 → 值」表，
  供子包与下游自建国家表复用。
- `make check-pkg-doc`（`tools/agentguard check-pkg-doc`）：每个 Go 包目录必须有 `doc.go`，包注释只写在 `doc.go`，
  且末尾「文件结构：」树与本目录非测试 `.go` 文件及子包目录一一对应。已接入 `make check`、pre-commit 与 CI。
  下游升级 agentguard 后如在 Makefile 接入需先整改。

### 变更

- 各包包注释迁入 `doc.go`（`errors`、`httpx`、`httpx/interceptor`、`netproxy`、`traffic`、`versionreg`、`examples/*`、`tools/agentguard`），
  全部 13 个包的 `doc.go` 补上文件结构树；`go doc` 输出只多出文件树，原有文字不变（`geo` 精简了一条与树重复的逐文件说明）。
- `localemobile` 删除自带的 `lookupCountry` 副本，改走 `geo.LookupCountry`，行为不变；原 `lookup_test.go` 中的跨表用例移入 `characterization_test.go`。

## [v0.13.0] - 2026-09-28

> 本版只涉及测试与仓库工具，不影响库的导出 API。agentguard 的 `check-test-layout` 随 `tools/agentguard/v0.1.4` 发布。

### 新增

- `make check-test-layout`（`tools/agentguard check-test-layout`）：测试文件必须与源文件一一对应（`foo.go` ↔ `foo_test.go`），
  声明了函数的源文件必须有同名测试；独立存在的只允许 `characterization_test.go`、`helpers_test.go`、`export_test.go`，
  后两者不得声明测试函数。已接入 `make check`、pre-commit 与 CI。下游升级 agentguard 后如在 Makefile 接入需先整改。

### 变更

- 全仓测试文件按源文件归并：`*_more_test.go`、`*_fuzz_test.go`、`*_internal_test.go`、`angle_*`、interceptor 的
  `core/obs/opt_test.go` 等并入被测源文件对应的 `_test.go`；测试函数名不变，fuzz 语料目录不受影响。
  netproxy 删除一条内外测试包重复的等价用例 `TestApplyProxyToTransport_ftp是UnsupportedScheme`（保留 `errors_test.go` 中的一份）。
- 补齐此前无同名测试的源文件：interceptor 的 `call_server` / `do_http` / `tracing`，`geo/locale_mobile` 四张表，
  agentguard 的 `main` / `paths`。

## [v0.12.0] - 2026-09-28

> 以 `tools/agentguard` 开头的条目只涉及仓库工具（独立子模块，按 `tools/agentguard/vX.Y.Z` 单独打 tag），不影响库的导出 API；
> 本版与 v0.11.0 的 agentguard 变更（`check-errors` 子命令及新规则）随 `tools/agentguard/v0.1.4` 发布（未发布过 `v0.2.0`）。

### 新增

- `versionreg` 导出 `KindRegisterInvalid`、`KindRegisterEmptyID`、`KindRegisterDuplicate`，
  recover `MustRegister` 的 panic 后可直接 `errors.IsKind(err, versionreg.KindRegisterDuplicate)`，不必手写分类名；名称与 v0.11.0 一致。
- `make check-errors`（`tools/agentguard`）新增三条规则，落实 `docs/CODE_STANDARDS.md` §5.1：
  `errors.Error` 字面量的 `Op` 须引用具名 const；`errors.NewKind` 只能出现在包级 `var` 声明里；
  Kind 名须为 `<包>.<分类>` 小写点分字符串字面量。测试文件豁免。下游升级 agentguard 前需先按此整改。

### 变更

- 外层 `*errors.Error` 的 `Op` 统一为 `<包>.<步骤>`：`httpx.New` 自建 transport 失败由 `"httpx: build transport"`
  改为 `"httpx.build_transport"`；重试拦截器发送失败由 `"failed to send request"` 改为 `"interceptor.send_request"`。
  `Error()` 前缀随之变化；错误类型、内层原因与 `errors.As` / `errors.Is` 判定不变。按文案前缀匹配的调用方需改为按错误链判定。

### 安全

- 示例 `examples/quickstart` 的 `-url` 解析失败时不再保留 `url.Parse` 的错误：原错误会带出原始 URL，
  漏写 `@` 时还会把密码当端口回显（`invalid port ":secret"`）。现只返回 `quickstart.invalid_url` 分类与 `reason=parse`。

## [v0.11.0] - 2026-09-28

### 破坏

- `versionreg.Registry.MustRegister` 的校验失败、空标识、重复注册现在均 panic `*errors.Error`，分别带
  `versionreg.register.invalid`、`versionreg.register.empty_id`、`versionreg.register.duplicate` 分类。
  原来对空标识或重复注册使用 `recover().(string)` 的调用方，改为将恢复值断言为 `error`，再用
  `errors.As` / `errors.IsKind` 判定；校验失败仍可通过 `errors.Is` / `errors.As` 找到内层原因。
- `httpx.NewClient` 构建 transport 失败及重试拦截器发送失败时，外层错误改为 `*errors.Error`。
  内层原因仍可通过 `errors.Is` / `errors.As` 找到；依赖旧外层具体类型的调用方应改按错误链判定。
- 示例 `examples/customchain` 删除 `ErrAccountBanned` 变量，改用
  `errors.IsKind(err, errors.NewKind("customchain.account_banned"))` 判断封禁。该示例是 `main` 包；
  API 对比工具仍会将变量移除报告为不兼容变化。

### 变更

- 生产 Go 代码统一使用专用类型错误或 `errors.Error`，以 `Err` 保留内层原因；示例改用 `Kind` 判断业务错误。

### 新增

- `make check-errors` 扫描核心库、示例与独立 `agentguard` 子模块，并在提交钩子和 CI 拦截生产代码直接 `errors.New`、`fmt.Errorf` 与字符串 panic；测试夹具豁免。

## [v0.10.1] - 2026-09-28

### 新增

- `(*errors.Error).As(any) bool`：只响应包内遍历探针，其余目标返回 false，不改变标准 `errors.As` 语义；
  供 `KindOf` / `IsKind` / `AttrsOf` 借 `errors.As` 遍历整棵错误树。

### 修复

- `errors.KindOf` / `IsKind` / `AttrsOf` 遍历整棵错误树：原实现只沿 `*Error.Err` 单链向内走，
  `fmt.Errorf` 多个 `%w` 或 `errors.Join` 的后续分支上的 `*Error` 会被漏判（例：`fmt.Errorf("%w: %w", a, b)` 判不到 `b` 的分类）。
  现按前序深度优先遍历（同 `errors.Is` / `errors.As`），`KindOf` 取前序第一个非 nil 分类。v0.10.0 用户请直接升级。

## [v0.10.0] - 2026-09-27

### 新增

- `errors.Error{Op, Kind, Attrs, Err}`：统一的结构化错误类型。`Op` 记录发生在哪一步（取代 `fmt.Errorf` 文本前缀），
  `Kind` 记录分类，`Attrs`（`[]slog.Attr`）记录结构化附加信息，`Err` 经 `Unwrap` 保留内层错误；
  `Error()` 输出 `op: kind: k=v: 内层`，空段跳过，nil 接收者可用。构造直接写字面量。
- `errors.Kind` 接口（`Name() string`）与默认实现 `errors.NewKind(name)`：写法同 `logger.Event`，
  各系统维护自己的分类常量；默认实现可比较、可作 map 键。
- `errors.KindOf(err)`（从外到内第一个非 nil 分类）、`errors.IsKind(err, k)`（链上任意一层命中）、
  `errors.AttrsOf(err)`（从外到内合并附加信息）：穿过 `%w`、`errors.Join`、`RetryableError` 等任意包装；
  不可比较的 Kind 实现判为不相等，不 panic。

## [v0.9.0] - 2026-09-27

### 新增

- `Logger.InfoEvent(e, attrs...)` / `Logger.WarnEvent(e, attrs...)`：具名 Logger 的事件日志，语义同包级 `InfoEvent` / `WarnEvent`
  （`Name` 只求值一次、msg 与 event 同值、不改调用方 attrs），另带 `module` 固定字段；nil 接收者与 nil 事件可用。

## [v0.8.0] - 2026-09-26

> tag `v0.8.0` 指向 `3924fc6`；本段定版在 tag 之后补提交，故 tag 内的 CHANGELOG 仍把这些条目记在 `[Unreleased]` 下。

### 新增

- `logger.Named(name) *Logger`：不需要 ctx 的具名日志句柄，`Debug/Info/Warn/Error(msg, attrs...)` 直接打，
  name 非空时每条带 `module=name`；`Logger.With(attrs...)` 追加固定字段（copy-on-write）。每次调用才读当前全局 handler，
  包级 var 先于 `SetHandler` / `SetConfig` 创建也生效；零值与 nil 接收者可用。不带 trace_id / span_id，要同链仍用 `logger.Info(ctx, ...)`。
- `logger.FieldModule`（`"module"`）：`Named` 写入的字段 key，列入保留字段。

## [v0.7.0] - 2026-09-26

> 以 `tools/agentguard` 开头的条目只涉及仓库工具（独立子模块，按 `tools/agentguard/vX.Y.Z` 单独打 tag），不影响库的导出 API；
> 本版的 agentguard 修复随 `tools/agentguard/v0.1.3` 发布。

### 变更

- `interceptor.NewRetryInterceptor`：发送失败正由调用方 ctx 结束引起时（`req.Ctx.Err()` 非空且错误链含该 ctx 错误）不再重试、
  不再打 `http.retry` 告警，返回 `failed to send request: %w`（可 `errors.Is` 判 `context.DeadlineExceeded` / `Canceled`），
  不再包成 `*errors.RetryableError`。此前 `"context deadline exceeded"` 命中可重试关键词，调用方超时会被当成网络抖动。
  `http.Client.Timeout` 引起的超时（调用方 ctx 仍存活）照常重试；可重试失败后在退避中取消仍返回 `*errors.RetryableError`，不变。

### 修复

- `tools/agentguard`：git 子命令改用 `exec.CommandContext` 并加 1 分钟超时，git 卡在锁或凭据提示时钩子不再无限等待。

## [v0.6.0] - 2026-09-25

> 以 `tools/agentguard` 开头的条目只涉及仓库工具（独立子模块，按 `tools/agentguard/vX.Y.Z` 单独打 tag），不影响库的导出 API。
> 其中「`.agentguard.yml` 声明」随 `tools/agentguard/v0.1.0` 发布，「`git config` 区分读写」随 `v0.1.1` 发布。

### 新增

- `httpx.StatusRuleContext` 与 `interceptor.NewStatusSemanticsInterceptorContext`：状态语义规则额外拿到本次请求的 ctx，
  命中时可打带 trace_id 的事件日志（原 `StatusRule` 拿不到 ctx，接入方只能自写拦截器）。
  `NewStatusSemanticsInterceptor` 签名与行为不变；nil 规则同样回落 `DefaultStatusRule`。
- `tools/agentguard`：治理基线支持主干不叫 `main` 的仓库：取值顺序改为 `--base` / `$GOVERNANCE_BASE` → `merge-base(HEAD, origin/HEAD)` →
  `merge-base(HEAD, origin/<main_branch>)` → `merge-base(HEAD, origin/main)` → `HEAD`；`.agentguard.yml` 新增 `main_branch`（默认 `main`，从 HEAD 提交读取）。
- `tools/agentguard`：仓库差异改由仓库根 `.agentguard.yml` 声明（`characterization.file` / `func_pattern`，读基线上的配置），
  供其它仓库按版本 `go install` 复用，不再复制源码；char 检查支持只看命中 `func_pattern` 的用例函数（按行号范围判定）。

### 修复

- `tools/agentguard`：`git config` 区分读写，`--get` / `get` / 单键无值读取 `core.hooksPath` 不再被当成改写拦下；
  补拦 `--remove-section core` / `--rename-section core …`（会连带删除 hooksPath）。

## [v0.5.0] - 2026-09-24

### 破坏

- 删除 `interceptor.NewClient`，改用 `httpx.NewClient(httpx.Options{...})`：Interceptors 为 nil 时装默认链，空切片仍视为显式自组链。
  默认链由 `httpx/interceptor` 包在 `init()` 里经 `httpx.RegisterDefaultChain` 注册，程序里需 import 一次该包
  （用到任何拦截器即已满足，否则 blank import）；未注册时 `httpx.NewClient` 返回 `*httpx.NoDefaultChainError`。
  迁移：把 `interceptor.NewClient(` 替换为 `httpx.NewClient(`，确认仍 import 了 `httpx/interceptor`。

### 新增

- `httpx.NewClient`、`httpx.RegisterDefaultChain`、`httpx.NoDefaultChainError`。

## [v0.4.1] - 2026-09-23

### 变更

- 仓库工作流：改代码走 `git worktree`，提交与打 tag 直接在 `main` 上做；agent 钩子不再拒绝 `main` 上的提交，放行新建 tag，
  删除 / 移动 / 推送 tag 仍拒绝（仓库工具，不影响库的导出 API）。

## [v0.4.0] - 2026-09-23

### 破坏

- 最低 Go 版本从 1.25.0 上调到 1.27.1（仓库工具 `tools/agentguard` 从 1.24.0 同步上调）。使用本库的模块须升级到 Go 1.27.1 或更高才能编译。CI 改为 `go-version: stable`，golangci-lint 改用 `latest`（`golangci-lint-action` 升到 v9）。

### 安全

- 直接依赖升级：`golang.org/x/net` v0.55.0 → v0.59.0、`github.com/andybalholm/brotli` v1.2.1 → v1.2.4、`github.com/klauspost/compress` v1.18.6 → v1.20.0。其中 `x/net` 修复经 `httpx.ExtractHTMLText` → `html.Parse` 可达的 HTML 解析漏洞，以及 HTTP/2 相关漏洞。

## [v0.3.3] - 2026-09-23

### 修复

- CI 固定 golangci-lint v2.12.2，兼容 Go 1.25（仓库门禁，不影响库本身）。

## [v0.3.2] - 2026-09-23

> 注：本版本把 `go` 指令从 1.24.0 上调到 1.25.0，按 `docs/VERSIONING.md` 应为 minor；tag 已发布，此处如实补记。

### 破坏

- 最低 Go 版本从 1.24.0 上调到 1.25.0。

### 新增

- 规范：`docs/RELEASE.md`、`SECURITY.md`、本文件；`CODE_STANDARDS` §10–16、`TESTING` §8–11；AI 代理硬性纪律。
- 门禁：`nolintlint`；CI 显式 `make char`；治理守卫 `make governance`（CI / pre-push / agent 收尾）；
  Claude / Cursor / Codex 三家 agent 钩子（`tools/agentguard`，仓库工具，不影响库的导出 API），只有放行 / 拒绝两档。

### 安全

- `golang.org/x/net` v0.50.0 → v0.55.0。

## [v0.3.1] - 2026-09-23

> 注：本版本新增了导出 API，按 `docs/RELEASE.md` §2 应为 minor（`VERSIONING.md` 原计划记为 v0.4.0）。

### 新增

- 子包 `geo/locale_mobile`（package `localemobile`）：`AcceptLanguageForCountry`、`AppLocaleForCountry`、
  `DeviceLocaleForCountry`、`MappedLocaleForCountry`、`DeviceLanguagesForCountry`，未命中返回 `*geo.UnknownCountryError`。

### 修复

- `httpx`：重试退避翻倍时整型溢出会绕过 `MaxBackoff` 封顶，现已钳住。

## [v0.3.0] - 2026-09-22

### 破坏

- `httpx.ContentEncodingError.Encoding`、`httpx.ReadResponseBodyError.Encoding` 由 `string` 改为 `httpx.ContentEncoding`。

### 新增

- `httpx.ContentEncoding` / `ParseContentEncoding`；`httpx.ReadResponseBodyError.RawEncoding`。
- `httpx.Header*` header 名 const、`httpx.LogField*` / `logger.Field*` 日志字段 key const。
- `httpx.StatusClass` / `ClassifyStatus` / `IsSuccessStatus` / `IsErrorStatus`。
- 内建拦截器拆入 `httpx/interceptor` 子包；httpx 类型错误可 `errors.As` 读字段。

### 修复

- `Transaction` 快照深拷贝 Header。

## [v0.2.0] - 2026-08-26

### 破坏

- `Options.Retry` 改为 `*RetryPolicy`：nil 表示走默认策略，非 nil 字面生效（`MaxRetries: 0` 即不重试）。

### 新增

- 全包测试覆盖到 98.1%，加 90% 覆盖率门禁（此后逐步上调，现为 98%）。

## [v0.1.0] - 2026-08-25

### 新增

- 初版：`httpx`、`geo`、`logger`、`netproxy`、`traffic`、`versionreg`、`errors`。
