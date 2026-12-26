package geo

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// frozenIANATimezones 基础表定稿时的全部取值。老账号的画像由它决定，这里另抄一份，改表时用例必须失败
var frozenIANATimezones = map[string]string{
	"US": "America/New_York", "CA": "America/Toronto", "MX": "America/Mexico_City",
	"BR": "America/Sao_Paulo", "AR": "America/Argentina/Buenos_Aires", "CL": "America/Santiago",
	"CO": "America/Bogota", "PE": "America/Lima", "VE": "America/Caracas", "EC": "America/Guayaquil",
	"BO": "America/La_Paz", "PY": "America/Asuncion", "UY": "America/Montevideo",
	"GB": "Europe/London", "IE": "Europe/Dublin", "FR": "Europe/Paris", "DE": "Europe/Berlin",
	"NL": "Europe/Amsterdam", "BE": "Europe/Brussels", "ES": "Europe/Madrid", "PT": "Europe/Lisbon",
	"IT": "Europe/Rome", "CH": "Europe/Zurich", "AT": "Europe/Vienna", "SE": "Europe/Stockholm",
	"NO": "Europe/Oslo", "DK": "Europe/Copenhagen", "FI": "Europe/Helsinki",
	"PL": "Europe/Warsaw", "CZ": "Europe/Prague", "HU": "Europe/Budapest", "RO": "Europe/Bucharest",
	"BG": "Europe/Sofia", "GR": "Europe/Athens", "UA": "Europe/Kyiv", "RU": "Europe/Moscow",
	"TR": "Europe/Istanbul",
	"IN": "Asia/Kolkata", "PK": "Asia/Karachi", "BD": "Asia/Dhaka", "LK": "Asia/Colombo",
	"NP": "Asia/Kathmandu", "ID": "Asia/Jakarta", "MY": "Asia/Kuala_Lumpur", "SG": "Asia/Singapore",
	"TH": "Asia/Bangkok", "VN": "Asia/Ho_Chi_Minh", "PH": "Asia/Manila", "KH": "Asia/Phnom_Penh",
	"LA": "Asia/Vientiane", "MM": "Asia/Yangon", "JP": "Asia/Tokyo", "KR": "Asia/Seoul",
	"CN": "Asia/Shanghai", "HK": "Asia/Hong_Kong", "TW": "Asia/Taipei", "MO": "Asia/Macau",
	"AE": "Asia/Dubai", "SA": "Asia/Riyadh", "IL": "Asia/Jerusalem", "IQ": "Asia/Baghdad",
	"JO": "Asia/Amman", "KW": "Asia/Kuwait", "QA": "Asia/Qatar", "LB": "Asia/Beirut",
	"NG": "Africa/Lagos", "EG": "Africa/Cairo", "ZA": "Africa/Johannesburg", "KE": "Africa/Nairobi",
	"GH": "Africa/Accra", "MA": "Africa/Casablanca", "DZ": "Africa/Algiers", "TN": "Africa/Tunis",
	"ET": "Africa/Addis_Ababa", "TZ": "Africa/Dar_es_Salaam", "UG": "Africa/Kampala",
	"AU": "Australia/Sydney", "NZ": "Pacific/Auckland",
}

// TestIANATimezoneForNewProfile_基础表取值不变 守护老账号的画像：基础表的国家与取值都不能动，两个入口对这些国家返回同一个值
func TestIANATimezoneForNewProfile_基础表取值不变(t *testing.T) {
	t.Logf("基础表 %d 国，定稿 %d 国", len(countryToIANATimezone), len(frozenIANATimezones))
	if !maps.Equal(countryToIANATimezone, frozenIANATimezones) {
		t.Errorf("基础表与定稿取值不同，新国家应加进 countryToIANATimezoneExtended")
	}
	for _, country := range slices.Sorted(maps.Keys(frozenIANATimezones)) {
		want := frozenIANATimezones[country]
		base, ok := IANATimezoneForCountry(country)
		full, err := IANATimezoneForNewProfile(country)
		t.Logf("%s → 原入口 %q ok=%v，新画像入口 %q err=%v", country, base, ok, full, err)
		if !ok || base != want {
			t.Errorf("%s 原入口得到 (%q, %v)，应为 (%q, true)", country, base, ok, want)
		}
		if err != nil || full != want {
			t.Errorf("%s 新画像入口得到 (%q, %v)，应为 (%q, nil)", country, full, err, want)
		}
	}
}

// TestIANATimezoneForNewProfile_允许的国家都有时区 偏移表的国家就是代理允许的 215 国加 CN（execkit 有用例核对），
// 每一国都要有能加载的 IANA 名，且与偏移表对得上，否则同一份画像自相矛盾
func TestIANATimezoneForNewProfile_允许的国家都有时区(t *testing.T) {
	const checkYear = 2026 // 固定年份，避免跨年后用例自己变红
	for _, country := range slices.Sorted(maps.Keys(countryToTimezoneOffset)) {
		t.Run(country, func(t *testing.T) {
			name, err := IANATimezoneForNewProfile(country)
			t.Logf("%s → %q err=%v", country, name, err)
			if err != nil {
				t.Fatalf("没有 IANA 时区: %v", err)
			}
			if !strings.Contains(name, "/") || strings.HasPrefix(name, "Etc/") {
				t.Errorf("时区 %q 不是 Area/Location 形式，真实浏览器不会报这种值", name)
			}
			loc, err := time.LoadLocation(name)
			if err != nil {
				t.Fatalf("加载时区 %s 失败: %v", name, err)
			}
			if want, seen := countryToTimezoneOffset[country], yearOffsets(loc, checkYear); !slices.Contains(seen, want) {
				t.Errorf("偏移表的 %d 在 %s 的 %d 年内没有出现过，实际取值 %v", want, name, checkYear, seen)
			}
		})
	}
}

// TestIANATimezoneForNewProfile_扩展表的国家在原入口仍未收录 原入口多返回一个国家，
// 按「未收录就回落」建好的老账号下次打开就会换时区
func TestIANATimezoneForNewProfile_扩展表的国家在原入口仍未收录(t *testing.T) {
	t.Logf("扩展表 %d 国", len(countryToIANATimezoneExtended))
	for _, country := range slices.Sorted(maps.Keys(countryToIANATimezoneExtended)) {
		got, ok := IANATimezoneForCountry(country)
		t.Logf("%s → 原入口 %q ok=%v", country, got, ok)
		if ok || got != "" {
			t.Errorf("%s 原入口得到 (%q, %v)，应为 (\"\", false)", country, got, ok)
		}
		if _, known := countryToTimezoneOffset[country]; !known {
			t.Errorf("扩展表含未知国家码 %q（不在 countryToTimezoneOffset 中）", country)
		}
	}
}

func TestIANATimezoneForNewProfile(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		want       string
		wantErr    bool
		errCountry string
	}{
		{"基础表的国家", "US", "America/New_York", false, ""},
		{"扩展表的国家", "KZ", "Asia/Almaty", false, ""},
		{"扩展表小写带空白", " kz ", "Asia/Almaty", false, ""},
		{"IANA 没有单列的科索沃", "XK", "Europe/Belgrade", false, ""},
		{"跨时区取首都金沙萨", "CD", "Africa/Kinshasa", false, ""},
		{"未知国家", "zz", "", true, "ZZ"},
		{"空串", "", "", true, ""},
		{"只空白", "  ", "", true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := IANATimezoneForNewProfile(c.in)
			t.Logf("in=%q → %q err=%v", c.in, got, err)
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if c.wantErr {
				assertUnknownCountry(t, err, c.errCountry)
				return
			}
			if err != nil {
				t.Errorf("unexpected err %v", err)
			}
		})
	}
}

// TestIANATimezoneForNewProfile_同偏移地区仍取本地名称 偏移检查区分不了首都和同偏移的其他地区，旧入口仍应回落
func TestIANATimezoneForNewProfile_同偏移地区仍取本地名称(t *testing.T) {
	cases := []struct {
		name    string
		country string
		want    string
	}{
		{"安提瓜不合并到波多黎各", " ag ", "America/Antigua"},
		{"塞浦路斯取首都尼科西亚", "cy", "Asia/Nicosia"},
		{"巴勒斯坦取约旦河西岸", "Ps", "Asia/Hebron"},
		{"乌兹别克斯坦取首都塔什干", "uz", "Asia/Tashkent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := IANATimezoneForNewProfile(tc.country)
			old, ok := IANATimezoneForCountry(tc.country)
			t.Logf("国家=%q 新画像=%q 旧入口=%q 命中=%v", tc.country, got, old, ok)
			if err != nil || got != tc.want {
				t.Errorf("新画像时区=%q 错误=%v，应为 %q", got, err, tc.want)
			}
			if ok || old != "" {
				t.Errorf("旧入口不应命中扩展国家，得到 (%q, %v)", old, ok)
			}
		})
	}
}
