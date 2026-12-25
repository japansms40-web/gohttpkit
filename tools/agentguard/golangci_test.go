package main

import (
	"strings"
	"testing"
)

const baseGolangci = `version: "2"
run:
  tests: true
linters:
  default: standard
  enable:
    - errorlint
    - nolintlint
  settings:
    gocyclo:
      min-complexity: 20
    goconst:
      min-occurrences: 2
      ignore-calls: false
    nolintlint:
      require-specific: true
      require-explanation: true
      allow-unused: false
    forbidigo:
      forbid:
        - pattern: '^fmt\.Print'
          msg: "用 logger"
    gosec:
      excludes:
        - G404
  exclusions:
    rules:
      - path: _test\.go
        linters: [gocyclo]
`

func TestCompareGolangci_各类放宽都报(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"关闭 linter", "- errorlint\n", "", "关闭了 linter：errorlint"},
		{"改 default", "default: standard", "default: none", "linters.default"},
		{"新增豁免规则", "        linters: [gocyclo]\n", "        linters: [gocyclo]\n      - path: httpx/\n        linters: [errorlint]\n", "新增豁免"},
		{"已有豁免追加 linter", "linters: [gocyclo]", "linters: [gocyclo, gosec]", "新增豁免"},
		{"调高复杂度阈值", "min-complexity: 20", "min-complexity: 30", "gocyclo.min-complexity"},
		{"删掉复杂度阈值", "      min-complexity: 20\n", "", "gocyclo.min-complexity"},
		{"goconst ignore-calls 放开", "ignore-calls: false", "ignore-calls: true", "ignore-calls"},
		{"nolintlint 不要求理由", "require-explanation: true", "require-explanation: false", "require-explanation"},
		{"nolintlint 允许失效豁免", "allow-unused: false", "allow-unused: true", "allow-unused"},
		{"不再检查测试文件", "tests: true", "tests: false", "run.tests"},
		{"删 forbidigo 规则", "        - pattern: '^fmt\\.Print'\n          msg: \"用 logger\"\n", "", "forbidigo"},
		{"gosec 新增排除", "        - G404\n", "        - G404\n        - G101\n", "G101"},
		{"issues 只看新增", "  exclusions:", "issues:\n  new: true\nlinters2:\n  exclusions:", "issues"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := strings.Replace(baseGolangci, c.old, c.new, 1)
			if cur == baseGolangci {
				t.Fatalf("用例替换未生效：%q", c.old)
			}
			vs := compareGolangci(baseGolangci, cur)
			t.Logf("%s → %v", c.name, vs)
			if !anyContains(vs, c.want) {
				t.Fatalf("期望含 %q 的违规，得到 %v", c.want, vs)
			}
			for _, v := range vs {
				if v.Rule != ruleGolangci || v.Override != overrideGovernance {
					t.Fatalf("违规标识错误：%+v", v)
				}
			}
		})
	}
}

func TestCompareGolangci_收紧与不变不报(t *testing.T) {
	tighter := strings.NewReplacer(
		"    - nolintlint\n", "    - nolintlint\n    - gosec\n",
		"min-complexity: 20", "min-complexity: 15",
		"        - G404\n", "",
	).Replace(baseGolangci)
	for name, cur := range map[string]string{"不变": baseGolangci, "收紧": tighter} {
		if vs := compareGolangci(baseGolangci, cur); len(vs) != 0 {
			t.Fatalf("%s 不应报违规，得到 %v", name, vs)
		}
	}
}

// TestCompareGolangci_其它linter的设置 覆盖没有专门规则的 linter：新增或变更一律报一条，删减与不变不报。
func TestCompareGolangci_其它linter的设置(t *testing.T) {
	// withSettings 在基线的 linters.settings 开头插入一段设置
	withSettings := func(settings string) string {
		return strings.Replace(baseGolangci, "  settings:\n", "  settings:\n"+settings, 1)
	}
	const (
		staticcheckAll  = "    staticcheck:\n      checks: [all]\n"
		errcheckExclude = "    errcheck:\n      check-blank: true\n      exclude-functions: [io.Copy]\n"
	)
	cases := []struct {
		name, old, cur string
		want           []string
	}{
		{
			"新增 staticcheck 关闭全部检查", baseGolangci, withSettings("    staticcheck:\n      checks: [\"-all\"]\n"),
			[]string{"linters.settings.staticcheck.checks=-all"},
		},
		{
			"新增 govet disable", baseGolangci, withSettings("    govet:\n      disable: [shadow]\n"),
			[]string{"linters.settings.govet.disable=shadow"},
		},
		{
			"新增 errcheck 排除函数", baseGolangci, withSettings("    errcheck:\n      exclude-functions: [io.Copy, os.Remove]\n"),
			[]string{"linters.settings.errcheck.exclude-functions=io.Copy", "linters.settings.errcheck.exclude-functions=os.Remove"},
		},
		{
			"新增 revive 规则列表", baseGolangci, withSettings("    revive:\n      rules:\n        - name: exported\n          disabled: true\n"),
			[]string{`linters.settings.revive.rules={"disabled":true,"name":"exported"}`},
		},
		{
			"已有列表追加一项", withSettings(staticcheckAll), withSettings("    staticcheck:\n      checks: [all, \"-SA1019\"]\n"),
			[]string{"linters.settings.staticcheck.checks=-SA1019"},
		},
		{
			"已有开关改值", withSettings(errcheckExclude), withSettings(strings.Replace(errcheckExclude, "true", "false", 1)),
			[]string{"linters.settings.errcheck.check-blank=false"},
		},
		{"设置不变", withSettings(staticcheckAll + errcheckExclude), withSettings(staticcheckAll + errcheckExclude), nil},
		{"只调换先后顺序", withSettings(staticcheckAll + errcheckExclude), withSettings(errcheckExclude + staticcheckAll), nil},
		{
			"删掉一个排除函数属于收紧", withSettings("    errcheck:\n      exclude-functions: [io.Copy, os.Remove]\n"),
			withSettings("    errcheck:\n      exclude-functions: [io.Copy]\n"), nil,
		},
		{
			"有专门规则的 linter 放宽只报一条", baseGolangci, strings.Replace(baseGolangci, "min-complexity: 20", "min-complexity: 30", 1),
			[]string{"linters.settings.gocyclo.min-complexity 从 20 放宽为 30"},
		},
		{
			"有专门规则的 linter 收紧不报", baseGolangci, strings.Replace(baseGolangci, "min-occurrences: 2", "min-occurrences: 1", 1), nil,
		},
		{
			"gosec 改成只跑个别规则", baseGolangci, strings.Replace(baseGolangci, "    gosec:\n", "    gosec:\n      includes: [G101]\n", 1),
			[]string{"linters.settings.gosec.includes=G101"},
		},
		{
			"gosec 提高告警级别", baseGolangci, strings.Replace(baseGolangci, "    gosec:\n", "    gosec:\n      severity: high\n", 1),
			[]string{"linters.settings.gosec.severity=high"},
		},
		{
			"gosec 嵌套设置", baseGolangci,
			strings.Replace(baseGolangci, "    gosec:\n", "    gosec:\n      config:\n        G306: \"0777\"\n", 1),
			[]string{"linters.settings.gosec.config.G306=0777"},
		},
		{
			"nolintlint 允许个别 linter 不写理由", baseGolangci,
			strings.Replace(baseGolangci, "    nolintlint:\n", "    nolintlint:\n      allow-no-explanation: [gosec]\n", 1),
			[]string{"linters.settings.nolintlint.allow-no-explanation=gosec"},
		},
		{
			"gosec 新增排除只报一条", baseGolangci, strings.Replace(baseGolangci, "        - G404\n", "        - G404\n        - G101\n", 1),
			[]string{"gosec 新增排除：G101"},
		},
		{
			"开关放宽只报一条", baseGolangci, strings.Replace(baseGolangci, "allow-unused: false", "allow-unused: true", 1),
			[]string{"linters.settings.nolintlint.allow-unused 从 false 放宽"},
		},
		{
			"新增 forbidigo 禁用规则属于收紧", baseGolangci,
			strings.Replace(baseGolangci, "      forbid:\n", "      forbid:\n        - pattern: '^os\\.Exit'\n", 1), nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vs := compareGolangci(c.old, c.cur)
			t.Logf("%v", vs)
			if len(vs) != len(c.want) {
				t.Fatalf("期望 %d 条违规，得到 %v", len(c.want), vs)
			}
			for i, w := range c.want {
				if !strings.Contains(vs[i].Detail, w) {
					t.Errorf("第 %d 条应含 %q，得到 %q", i, w, vs[i].Detail)
				}
				if vs[i].Rule != ruleGolangci || vs[i].Override != overrideGovernance {
					t.Errorf("违规标识错误：%+v", vs[i])
				}
			}
		})
	}
}

func TestCompareGolangci_解析失败(t *testing.T) {
	if vs := compareGolangci("linters: [\n", baseGolangci); vs != nil {
		t.Fatalf("基线无法解析应跳过，得到 %v", vs)
	}
	if vs := compareGolangci("just a string", baseGolangci); vs != nil {
		t.Fatalf("基线无法解析应跳过，得到 %v", vs)
	}
	vs := compareGolangci(baseGolangci, "linters: [\n")
	if !anyContains(vs, "无法解析") {
		t.Fatalf("当前无法解析应报违规，得到 %v", vs)
	}
}
