package httpx_test

// html_test.go —— ExtractHTMLText 的单元契约。

import (
	"html"
	"strings"
	"testing"

	"github.com/japansms40-web/gohttpkit/httpx"
)

// ─────────────────────────────── html.go ───────────────────────────────

func TestExtractHTMLText_忽略脚本样式并压缩空白(t *testing.T) {
	in := `<html><head><style>p{color:red}</style><script>var a=1</script></head>
	       <body><p>  Hello  </p><noscript>NO</noscript><iframe>IF</iframe><p>World</p></body></html>`
	got := httpx.ExtractHTMLText(in)
	t.Logf("in → %q", got)
	if got != "Hello World" {
		t.Fatalf("got %q", got)
	}
}

func TestExtractHTMLText_空输入(t *testing.T) {
	got := httpx.ExtractHTMLText("")
	t.Logf("empty → %q", got)
	if got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestExtractHTMLText_畸形不panic(t *testing.T) {
	in := "<<<>}{{{not-html"
	got := httpx.ExtractHTMLText(in)
	t.Logf("畸形 → %q", got)
	// x/net/html 解析器极宽，几乎不返回 error；此用例锁「不 panic、有确定输出」。
	_ = got
}

func TestExtractHTMLText_嵌套过深解析失败时原样返回(t *testing.T) {
	// 解析器拒绝超过 512 层的嵌套；取远离上限的两侧，不锁第三方库的确切层数。
	nested := func(depth int) string {
		return strings.Repeat("<div>", depth) + "deep" + strings.Repeat("</div>", depth)
	}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"一百层仍能提取", nested(100), "deep"},
		{"一千层原样返回", nested(1000), nested(1000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := httpx.ExtractHTMLText(tc.in)
			t.Logf("输入 %d 字节 → 输出 %d 字节", len(tc.in), len(got))
			if got != tc.want {
				t.Fatalf("got %.60q（%d 字节）, want %.60q（%d 字节）", got, len(got), tc.want, len(tc.want))
			}
		})
	}
}

// FuzzExtractHTMLText 对抗任意页面片段。
// 不变量：绝不 panic；放在 script、style 里的内容一个字都不外泄；转义过的纯文本放进段落，取回的就是去掉首尾空白的原文。
func FuzzExtractHTMLText(f *testing.F) {
	for _, s := range []string{
		"", "hello", "  前后空白\t", "a < b && c > d", "var token = \"secret\"", "<!--<script>", "p{color:red}",
		"<<<>}{{{not-html", "&amp;&#0;&#x110000;", "\x00\r\n", "\xff\xfe",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		httpx.ExtractHTMLText(s) // 任意片段不得 panic

		for _, tag := range []string{"script", "style"} {
			if strings.Contains(strings.ToLower(s), "</"+tag) {
				continue // 内容自己闭合了标签，后面的部分本来就是正文
			}
			if got := httpx.ExtractHTMLText("<" + tag + ">" + s + "</" + tag + ">"); got != "" {
				t.Fatalf("%s 里的内容 %q 外泄为 %q", tag, s, got)
			}
		}

		text := strings.NewReplacer("\x00", "", "\r", "").Replace(s) // 解析器丢弃 NUL、归一化回车，不属于本函数的规则
		got := httpx.ExtractHTMLText("<p>" + html.EscapeString(text) + "</p>")
		if want := strings.TrimSpace(text); got != want {
			t.Fatalf("段落 %q 取回 %q, want %q", text, got, want)
		}
	})
}
