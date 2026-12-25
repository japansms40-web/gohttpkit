package geo

// timezone_iana_extended.go —— 国家码 → IANA 时区名称（扩展表）与新画像入口。
// 和基础表分开存放：IANATimezoneForCountry 对这些国家要一直返回「未收录」。早先建好的账号已经按未收录时的
// 回落语言与时区对外出现过，同一个国家突然查得到，这些账号下次打开就会换时区。

// countryToIANATimezoneExtended 基础表 countryToIANATimezone 没有的国家，两表合起来覆盖偏移表的全部国家。
//
// 数据源：IANA tzdata 2026f 的 zone.tab（国家码 → 时区名）。取该国自己的名称，不换成合并后的代表区
// （如安提瓜不写 America/Puerto_Rico）；列了多个时区的国家取首都所在的一个，基础表里跨时区的国家也都是这样。
//
// 维护规约：与基础表没有重复的键；新国家加在这里，不加进基础表。
// 由 TestIANATimezoneForNewProfile_ 开头的用例守护。
var countryToIANATimezoneExtended = map[string]string{
	// 欧洲：各国在 zone.tab 只有一个时区
	"AD": "Europe/Andorra",     // 安道尔
	"AL": "Europe/Tirane",      // 阿尔巴尼亚
	"BA": "Europe/Sarajevo",    // 波黑
	"BY": "Europe/Minsk",       // 白俄罗斯
	"EE": "Europe/Tallinn",     // 爱沙尼亚
	"FO": "Atlantic/Faroe",     // 法罗群岛
	"GG": "Europe/Guernsey",    // 根西岛
	"GI": "Europe/Gibraltar",   // 直布罗陀
	"HR": "Europe/Zagreb",      // 克罗地亚
	"IM": "Europe/Isle_of_Man", // 马恩岛
	"IS": "Atlantic/Reykjavik", // 冰岛
	"JE": "Europe/Jersey",      // 泽西岛
	"LI": "Europe/Vaduz",       // 列支敦士登
	"LT": "Europe/Vilnius",     // 立陶宛
	"LU": "Europe/Luxembourg",  // 卢森堡
	"LV": "Europe/Riga",        // 拉脱维亚
	"MC": "Europe/Monaco",      // 摩纳哥
	"MD": "Europe/Chisinau",    // 摩尔多瓦
	"ME": "Europe/Podgorica",   // 黑山
	"MK": "Europe/Skopje",      // 北马其顿
	"MT": "Europe/Malta",       // 马耳他
	"RS": "Europe/Belgrade",    // 塞尔维亚
	"SI": "Europe/Ljubljana",   // 斯洛文尼亚
	"SK": "Europe/Bratislava",  // 斯洛伐克
	"SM": "Europe/San_Marino",  // 圣马力诺
	"VA": "Europe/Vatican",     // 梵蒂冈

	// 亚洲、中东与高加索：各国在 zone.tab 只有一个时区
	"AF": "Asia/Kabul",      // 阿富汗
	"AM": "Asia/Yerevan",    // 亚美尼亚
	"AZ": "Asia/Baku",       // 阿塞拜疆
	"BH": "Asia/Bahrain",    // 巴林
	"BN": "Asia/Brunei",     // 文莱
	"BT": "Asia/Thimphu",    // 不丹
	"GE": "Asia/Tbilisi",    // 格鲁吉亚
	"IR": "Asia/Tehran",     // 伊朗
	"KG": "Asia/Bishkek",    // 吉尔吉斯斯坦
	"MV": "Indian/Maldives", // 马尔代夫
	"OM": "Asia/Muscat",     // 阿曼
	"SY": "Asia/Damascus",   // 叙利亚
	"TJ": "Asia/Dushanbe",   // 塔吉克斯坦
	"TM": "Asia/Ashgabat",   // 土库曼斯坦
	"YE": "Asia/Aden",       // 也门

	// 非洲与印度洋：各国在 zone.tab 只有一个时区
	"AO": "Africa/Luanda",       // 安哥拉
	"BF": "Africa/Ouagadougou",  // 布基纳法索
	"BI": "Africa/Bujumbura",    // 布隆迪
	"BJ": "Africa/Porto-Novo",   // 贝宁
	"BW": "Africa/Gaborone",     // 博茨瓦纳
	"CF": "Africa/Bangui",       // 中非
	"CG": "Africa/Brazzaville",  // 刚果（布）
	"CI": "Africa/Abidjan",      // 科特迪瓦
	"CM": "Africa/Douala",       // 喀麦隆
	"CV": "Atlantic/Cape_Verde", // 佛得角
	"DJ": "Africa/Djibouti",     // 吉布提
	"GA": "Africa/Libreville",   // 加蓬
	"GM": "Africa/Banjul",       // 冈比亚
	"GN": "Africa/Conakry",      // 几内亚
	"GQ": "Africa/Malabo",       // 赤道几内亚
	"GW": "Africa/Bissau",       // 几内亚比绍
	"KM": "Indian/Comoro",       // 科摩罗
	"LR": "Africa/Monrovia",     // 利比里亚
	"LS": "Africa/Maseru",       // 莱索托
	"LY": "Africa/Tripoli",      // 利比亚
	"MG": "Indian/Antananarivo", // 马达加斯加
	"ML": "Africa/Bamako",       // 马里
	"MR": "Africa/Nouakchott",   // 毛里塔尼亚
	"MU": "Indian/Mauritius",    // 毛里求斯
	"MW": "Africa/Blantyre",     // 马拉维
	"MZ": "Africa/Maputo",       // 莫桑比克
	"NA": "Africa/Windhoek",     // 纳米比亚
	"NE": "Africa/Niamey",       // 尼日尔
	"RE": "Indian/Reunion",      // 留尼汪
	"RW": "Africa/Kigali",       // 卢旺达
	"SC": "Indian/Mahe",         // 塞舌尔
	"SD": "Africa/Khartoum",     // 苏丹
	"SL": "Africa/Freetown",     // 塞拉利昂
	"SN": "Africa/Dakar",        // 塞内加尔
	"SO": "Africa/Mogadishu",    // 索马里
	"SS": "Africa/Juba",         // 南苏丹
	"ST": "Africa/Sao_Tome",     // 圣多美和普林西比
	"SZ": "Africa/Mbabane",      // 斯威士兰
	"TD": "Africa/Ndjamena",     // 乍得
	"TG": "Africa/Lome",         // 多哥
	"YT": "Indian/Mayotte",      // 马约特
	"ZM": "Africa/Lusaka",       // 赞比亚
	"ZW": "Africa/Harare",       // 津巴布韦

	// 美洲与加勒比：各国在 zone.tab 只有一个时区
	"AG": "America/Antigua",        // 安提瓜和巴布达
	"AI": "America/Anguilla",       // 安圭拉
	"AW": "America/Aruba",          // 阿鲁巴
	"BB": "America/Barbados",       // 巴巴多斯
	"BM": "Atlantic/Bermuda",       // 百慕大
	"BQ": "America/Kralendijk",     // 荷兰加勒比区
	"BS": "America/Nassau",         // 巴哈马
	"BZ": "America/Belize",         // 伯利兹
	"CR": "America/Costa_Rica",     // 哥斯达黎加
	"CU": "America/Havana",         // 古巴
	"CW": "America/Curacao",        // 库拉索
	"DM": "America/Dominica",       // 多米尼克
	"DO": "America/Santo_Domingo",  // 多米尼加
	"GD": "America/Grenada",        // 格林纳达
	"GF": "America/Cayenne",        // 法属圭亚那
	"GP": "America/Guadeloupe",     // 瓜德罗普
	"GT": "America/Guatemala",      // 危地马拉
	"GY": "America/Guyana",         // 圭亚那
	"HN": "America/Tegucigalpa",    // 洪都拉斯
	"HT": "America/Port-au-Prince", // 海地
	"JM": "America/Jamaica",        // 牙买加
	"KN": "America/St_Kitts",       // 圣基茨和尼维斯
	"KY": "America/Cayman",         // 开曼群岛
	"LC": "America/St_Lucia",       // 圣卢西亚
	"MF": "America/Marigot",        // 法属圣马丁
	"MQ": "America/Martinique",     // 马提尼克
	"NI": "America/Managua",        // 尼加拉瓜
	"PA": "America/Panama",         // 巴拿马
	"PM": "America/Miquelon",       // 圣皮埃尔和密克隆
	"PR": "America/Puerto_Rico",    // 波多黎各
	"SR": "America/Paramaribo",     // 苏里南
	"SV": "America/El_Salvador",    // 萨尔瓦多
	"SX": "America/Lower_Princes",  // 荷属圣马丁
	"TC": "America/Grand_Turk",     // 特克斯和凯科斯群岛
	"TT": "America/Port_of_Spain",  // 特立尼达和多巴哥
	"VC": "America/St_Vincent",     // 圣文森特和格林纳丁斯
	"VG": "America/Tortola",        // 英属维尔京群岛
	"VI": "America/St_Thomas",      // 美属维尔京群岛

	// 大洋洲：各国在 zone.tab 只有一个时区
	"FJ": "Pacific/Fiji",   // 斐济
	"GU": "Pacific/Guam",   // 关岛
	"NC": "Pacific/Noumea", // 新喀里多尼亚
	"PW": "Pacific/Palau",  // 帕劳
	"WF": "Pacific/Wallis", // 瓦利斯和富图纳
	"WS": "Pacific/Apia",   // 萨摩亚

	// zone.tab 列了多个时区：取首都（首府、行政中心）所在的一个
	"CD": "Africa/Kinshasa",      // 刚果（金）：首都金沙萨；东部另用 Africa/Lubumbashi
	"CY": "Asia/Nicosia",         // 塞浦路斯：首都尼科西亚；北部另列 Asia/Famagusta
	"GL": "America/Nuuk",         // 格陵兰：首府努克；另三个是东海岸与西北部小聚居点
	"KZ": "Asia/Almaty",          // 哈萨克斯坦：首都阿斯塔纳与最大城市阿拉木图同用；另六个各管一个州或地区
	"MN": "Asia/Ulaanbaatar",     // 蒙古：首都乌兰巴托；西部三省另用 Asia/Hovd
	"PF": "Pacific/Tahiti",       // 法属波利尼西亚：首府帕皮提在塔希提岛；另两个是马克萨斯、甘比尔群岛
	"PG": "Pacific/Port_Moresby", // 巴布亚新几内亚：首都莫尔兹比港；布干维尔另用 Pacific/Bougainville
	"PS": "Asia/Hebron",          // 巴勒斯坦：行政中心拉姆安拉在约旦河西岸；加沙另用 Asia/Gaza
	"UZ": "Asia/Tashkent",        // 乌兹别克斯坦：首都塔什干；西部另用 Asia/Samarkand

	// IANA 没有单列
	"XK": "Europe/Belgrade", // 科索沃：XK 是用户自定义码，zone.tab 不收；当地与塞尔维亚同用中欧时间，取 Europe/Belgrade
}

// IANATimezoneForNewProfile 按国家代码查 IANA 时区名，覆盖 TimezoneOffsetForCountry 认识的全部国家。
// 给「第一次为账号定画像」的场景用（如注册新号）。结果要随账号存下来，之后打开同一个账号用存下的值，不再查表；
// 账号还没有地方存时区时不要接入，否则注册时是一个时区、再打开变成回落时区。
// 已有账号没存过时区时用 IANATimezoneForCountry，未收录就沿用原来的回落值；改用本函数会让它们换时区。
// 输入 country：ISO 3166-1 alpha-2，大小写不敏感，自动 trim。
// 返回：命中是 (IANA 名, nil)，基础表已有的国家与 IANATimezoneForCountry 取值相同；空输入或未命中是 ("", *UnknownCountryError)。
// 例："us" → ("America/New_York", nil)；"kz" → ("Asia/Almaty", nil)；"xx" → ("", *UnknownCountryError{Country:"XX"})。
func IANATimezoneForNewProfile(country string) (string, error) {
	if tz, ok := IANATimezoneForCountry(country); ok {
		return tz, nil
	}
	return LookupCountry(countryToIANATimezoneExtended, country)
}
