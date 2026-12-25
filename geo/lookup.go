package geo

import "strings"

// lookup.go —— 国家码查表公用函数。Web / Android / 时区各自一表一函数，归一化与未命中错误在这里共用。

// normalizeCountryKey 把任意国家码收成查表 key。
// 输入 country：原始国家码，可带空白、大小写混用。
// 返回：trim 后的大写串；全空白返回 ""。
func normalizeCountryKey(country string) string {
	return strings.ToUpper(strings.TrimSpace(country))
}

// LookupCountry 在给定静态表里查国家码。
// 给 geo 子包（localemobile）与下游自建「国家码 → 值」表的调用方：归一化规则与未命中错误和本包各 XxxForCountry 保持一致，
// 上层对任何国家表都能用同一个 errors.As(*UnknownCountryError) 判定。
// 输入 table：国家码 → 值的只读表（不会改），key 须是大写 ISO 3166-1 alpha-2；nil 表当全部未命中。
// country：原始国家码，trim 后转大写再查。
// 返回：命中是表值（表值为 "" 也算命中）；空输入或未命中是 ("", *UnknownCountryError)，Country 为归一化码（空输入为 ""）。
// 例：LookupCountry(map[string]string{"ID": "id"}, " id ") → ("id", nil)；
// LookupCountry(table, "xx") → ("", &UnknownCountryError{Country: "XX"})。
func LookupCountry(table map[string]string, country string) (string, error) {
	return lookupCountry(table, country)
}

// lookupCountry 按归一化国家码查任意值类型的静态表。
// 给 LookupCountry 与 TimezoneOffsetForCountry 共用：归一化规则与未命中错误只在这里定义一份。
// 输入 table：国家码 → 值的只读表（不会改），key 须是大写；nil 表当全部未命中。country：原始国家码。
// 返回：命中是表值（零值也算命中）；空输入或未命中是 (V 的零值, *UnknownCountryError)，Country 为归一化码（空输入为 ""）。
func lookupCountry[V any](table map[string]V, country string) (V, error) {
	var zero V
	cc := normalizeCountryKey(country)
	if cc == "" {
		return zero, &UnknownCountryError{Country: ""}
	}
	v, ok := table[cc]
	if !ok {
		return zero, &UnknownCountryError{Country: cc}
	}
	return v, nil
}
