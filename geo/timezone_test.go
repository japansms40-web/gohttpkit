package geo

import (
	"maps"
	"slices"
	"testing"
	"time"
	_ "time/tzdata" // 测试环境可能没装系统时区库，内嵌一份兜底
)

func TestTimezoneOffsetForCountry(t *testing.T) {
	cases := []struct {
		name       string
		country    string
		wantOffset int
		wantErr    bool
		errCountry string
	}{
		{"乌拉圭 UTC-3", "UY", -10800, false, ""},
		{"中国 UTC+8", "CN", 28800, false, ""},
		{"美国东部标准", "US", -18000, false, ""},
		{"日本 UTC+9", "JP", 32400, false, ""},
		{"GMT+0 是合法偏移不是错误", "GB", 0, false, ""},
		{"跨日界正向极端", "WS", 46800, false, ""},
		{"反向极端 GMT-10", "PF", -36000, false, ""},
		{"巴拉圭全年 UTC-3", "PY", -10800, false, ""},
		{"未知国家", "XX", 0, true, "XX"},
		{"空串", "", 0, true, ""},
		{"只空白", "  ", 0, true, ""},
		{"小写", "uy", -10800, false, ""},
		{"首尾空白", " jp ", 32400, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotOffset, err := TimezoneOffsetForCountry(c.country)
			t.Logf("country=%q → offset=%d err=%v", c.country, gotOffset, err)
			if c.wantErr {
				if gotOffset != 0 {
					t.Errorf("offset = %d, want 0 on error", gotOffset)
				}
				assertUnknownCountry(t, err, c.errCountry)
				return
			}
			if err != nil {
				t.Fatalf("unexpected err %v", err)
			}
			if gotOffset != c.wantOffset {
				t.Errorf("got %d, want %d", gotOffset, c.wantOffset)
			}
		})
	}
}

func TestTimezoneTableKeysetMatchesLocaleTable(t *testing.T) {
	assertSameKeys := func(name string, a, b map[string]string) {
		t.Helper()
		for cc := range a {
			if _, ok := b[cc]; !ok {
				t.Errorf("%s 缺少 country %q", name, cc)
			}
		}
	}
	tz := make(map[string]string, len(countryToTimezoneOffset))
	for cc := range countryToTimezoneOffset {
		tz[cc] = ""
	}
	t.Logf("key 数 web=%d tz=%d", len(countryToWebAcceptTag), len(countryToTimezoneOffset))
	assertSameKeys("countryToTimezoneOffset", countryToWebAcceptTag, tz)
	assertSameKeys("countryToWebAcceptTag", tz, countryToWebAcceptTag)
}

// TestTimezoneOffsetForCountry_与IANA时区一致 守护偏移表不过期：同一个国家的偏移与 IANA 名会一起写进设备资料，
// 两者对不上就是自相矛盾。各国偶尔会改法定时间，所以拿时区库的实际取值核对，不靠人记。
// 只要求偏移在那一年里出现过：本表按约定取标准时间，不区分夏令时。
func TestTimezoneOffsetForCountry_与IANA时区一致(t *testing.T) {
	const checkYear = 2026 // 固定年份，避免跨年后用例自己变红
	countries := slices.Sorted(maps.Keys(countryToIANATimezone))
	t.Logf("核对 %d 个有 IANA 名的国家", len(countries))
	for _, country := range countries {
		t.Run(country, func(t *testing.T) {
			name, ok := IANATimezoneForCountry(country)
			if !ok {
				t.Fatalf("%s 查不到 IANA 名", country)
			}
			loc, err := time.LoadLocation(name)
			if err != nil {
				t.Fatalf("加载时区 %s 失败: %v", name, err)
			}
			got, err := TimezoneOffsetForCountry(country)
			if err != nil {
				t.Fatalf("查偏移失败: %v", err)
			}
			if seen := yearOffsets(loc, checkYear); !slices.Contains(seen, got) {
				t.Errorf("偏移 %d 在 %s 的 %d 年内没有出现过，实际取值 %v", got, name, checkYear, seen)
			}
		})
	}
}

// yearOffsets 列出时区 loc 在当地 year 年内用过的全部 UTC 偏移（秒），按出现顺序，可能重复。
// 按时区规则的切换点逐段走，不按天采样，短于一天的切换也不会漏。
func yearOffsets(loc *time.Location, year int) []int {
	var offsets []int
	at := time.Date(year, time.January, 1, 0, 0, 0, 0, loc)
	next := time.Date(year+1, time.January, 1, 0, 0, 0, 0, loc)
	for !at.IsZero() && at.Before(next) {
		_, offset := at.Zone()
		offsets = append(offsets, offset)
		_, at = at.ZoneBounds()
	}
	return offsets
}
