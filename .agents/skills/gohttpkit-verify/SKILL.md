---
name: gohttpkit-verify
description: gohttpkit 提交前该跑哪些检查、怎么演练真实网络故障、并发与模糊测试。准备提交、声称改完或修好、写提交正文的「测试：」行、不知道一处改动该跑哪些检查时使用；也用于改了 httpx 链、超时与重试、代理拨号、解压、日志、agentguard 之后的验证（「验证一下」「提交前检查」「跑一下测试」「模糊测试」）。
---

# gohttpkit 提交前验证

通用纪律在全局技能 `verify`（`~/.claude/skills/verify/SKILL.md`）：失败一次就算失败、说「既有」要在 BASE 上取证、修三轮不过就停、检查不能被改动修改。用例怎么写看 `docs/TESTING.md`。先读这两份。

## 先列检查

```bash
bash .agents/skills/gohttpkit-verify/scripts/suggest-checks.sh               # 工作树相对 HEAD 的改动，含未跟踪文件
bash .agents/skills/gohttpkit-verify/scripts/suggest-checks.sh main...HEAD   # 一个分支
```

按分支列时，`diff-check` 那条要自己带上范围：`git diff --check main...HEAD`。只打印命令，不执行。列出的每一块都要跑，或在「测试：」行写明没跑和具体原因。前一块失败先修。合入前再跑一次 `make ci`。

脚本用的是 execkit 的 `stacktest` 模块里那份公共实现，只按固定版本下载到模块缓存，不进本仓库的 `go.mod`；下载不到时按 `checks.sh` 自己挑。

## 真实网络上的演练

本库没有数据库和消息队列，不需要起栈：在用例里起本机监听就是真实的 TCP。改了超时、重试、拨号或读体，单测之外要覆盖这几种对端：

| 对端的行为 | 怎么造 |
|---|---|
| 无响应（黑洞） | 监听只 Accept、不回字节；TLS、SOCKS5、CONNECT 各卡在自己的握手上 |
| 响应到一半断开 | 写一部分后关连接（FIN），或 `SetLinger(0)` 后关（RST） |
| 连接复用时对端已关 | 服务端关空闲连接后再发一次请求，GET 与 POST 分开断言 |

每条都断言三件事：错误类型（`errors.As`）、是否可重试、耗时不超过配置的超时加余量。结束后协程数要回落。

## 模糊测试

```bash
make fuzz                # 逐个跑全部 FuzzXxx，每个 30 秒
make fuzz FUZZTIME=2m
```

找到的失败输入会写进 `testdata/fuzz/`，修好后随用例一起提交。

## 影响下游

`insgo`、`execkit` 和六个执行端都依赖本库。改了导出符号、错误文案与类型、日志字段、请求头或重试行为：写进 `CHANGELOG.md`，按 `docs/VERSIONING.md` 判断版本号，发版后到下游跑它们自己的 `*-verify` 技能。
