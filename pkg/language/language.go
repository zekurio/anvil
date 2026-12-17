// Package language normalizes language names and codes used across metadata and streams.
package language

import "strings"

// Normalize returns the ISO 639-2/T code of a language given as a two-letter
// code, either three-letter form, a tag with a region ("pt-BR"), or one of a
// few names. A value it does not know comes back lowercased and without its
// region, and an unknown language ("und", "") is "".
func Normalize(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "_", "-")
	if IsUnknown(value) {
		return ""
	}
	if i := strings.Index(value, "-"); i >= 0 {
		value = value[:i]
	}
	if code, ok := known[value]; ok {
		return code
	}
	return value
}

// Code is Normalize for a value that may not name a language at all, such
// as one part of a file name: ok is false for anything but a known code,
// name, or BCP 47 tag with a known script or region subtag (such as "pt-BR",
// "zh-Hans", or "es-419"). Unknown suffixes such as "en-forced" or "no-subs"
// are rejected rather than silently stripped.
func Code(value string) (code string, ok bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "_", "-")
	if IsUnknown(value) {
		return "", false
	}
	base, rest, hasSubtag := strings.Cut(value, "-")
	if !hasSubtag {
		code, ok = known[base]
		return code, ok
	}
	code, ok = isoCodes[base]
	if !ok {
		return "", false
	}
	subtags := strings.Split(rest, "-")
	switch len(subtags) {
	case 1:
		if scripts[subtags[0]] || validRegion(subtags[0]) {
			return code, true
		}
	case 2:
		if scripts[subtags[0]] && validRegion(subtags[1]) {
			return code, true
		}
	}
	return "", false
}

// validRegion reports whether subtag is an ISO 3166-1 alpha-2 region code
// (plus the colloquial "uk", excluding "cc" which names closed captions in
// subtitle files) or a three-digit UN M.49 region code such as "419".
func validRegion(subtag string) bool {
	if len(subtag) == 3 {
		return subtag[0] >= '0' && subtag[0] <= '9' &&
			subtag[1] >= '0' && subtag[1] <= '9' &&
			subtag[2] >= '0' && subtag[2] <= '9'
	}
	return regions[subtag]
}

// Bibliographic returns the ISO 639-2/B form of a normalized code, which is
// the one Matroska's language element holds: "ger" for "deu". A code without
// a separate B form, or one Normalize does not know, comes back unchanged.
func Bibliographic(code string) string {
	if form := bibliographic[code]; form != "" {
		return form
	}
	return code
}

func IsUnknown(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value == "" || value == "und" || value == "unknown" || value == "undefined"
}

// known maps every spelling Normalize accepts to its ISO 639-2/T code,
// isoCodes maps only the ISO 639 codes (never prose names), and bibliographic
// maps each normalized code to its 639-2/B form.
var known, isoCodes, bibliographic = func() (map[string]string, map[string]string, map[string]string) {
	spellings := make(map[string]string, 3*len(codes)+len(names))
	iso := make(map[string]string, 3*len(codes))
	forms := make(map[string]string, len(codes))
	for _, entry := range codes {
		if entry.alpha2 != "" {
			spellings[entry.alpha2] = entry.alpha3
			iso[entry.alpha2] = entry.alpha3
		}
		spellings[entry.alpha3] = entry.alpha3
		iso[entry.alpha3] = entry.alpha3
		forms[entry.alpha3] = entry.alpha3
		if entry.bibliographic != "" {
			spellings[entry.bibliographic] = entry.alpha3
			iso[entry.bibliographic] = entry.alpha3
			forms[entry.alpha3] = entry.bibliographic
		}
	}
	for name, code := range names {
		spellings[name] = code
	}
	return spellings, iso, forms
}()

// scripts are the ISO 15924 script subtags used in BCP 47 language tags for
// media and subtitles.
var scripts = map[string]bool{
	"arab": true, "armn": true, "beng": true, "cyrl": true, "deva": true,
	"ethi": true, "geor": true, "grek": true, "gujr": true, "guru": true,
	"hang": true, "hani": true, "hans": true, "hant": true, "hebr": true,
	"jpan": true, "khmr": true, "knda": true, "kore": true, "laoo": true,
	"latn": true, "mlym": true, "mong": true, "mymr": true, "orya": true,
	"sinh": true, "taml": true, "telu": true, "thaa": true, "thai": true,
	"tibt": true,
}

// regions are the ISO 3166-1 alpha-2 country codes (plus "uk", commonly
// written for "gb" in subtitle names), excluding "cc" which means closed
// captions in subtitle file names.
var regions = func() map[string]bool {
	const list = "" +
		"ad ae af ag ai al am ao aq ar as at au aw ax az " +
		"ba bb bd be bf bg bh bi bj bl bm bn bo bq br bs bt bv bw by bz " +
		"ca cd cf cg ch ci ck cl cm cn co cr cu cv cw cx cy cz " +
		"de dj dk dm do dz ec ee eg eh er es et fi fj fk fm fo fr " +
		"ga gb gd ge gf gg gh gi gl gm gn gp gq gr gs gt gu gw gy " +
		"hk hm hn hr ht hu id ie il im in io iq ir is it je jm jo jp " +
		"ke kg kh ki km kn kp kr kw ky kz la lb lc li lk lr ls lt lu lv ly " +
		"ma mc md me mf mg mh mk ml mm mn mo mp mq mr ms mt mu mv mw mx my mz " +
		"na nc ne nf ng ni nl no np nr nu nz om pa pe pf pg ph pk pl pm pn pr ps pt pw py " +
		"qa re ro rs ru rw sa sb sc sd se sg sh si sj sk sl sm sn so sr ss st sv sx sy sz " +
		"tc td tf tg th tj tk tl tm tn to tr tt tv tw tz ua ug uk um us uy uz " +
		"va vc ve vg vi vn vu wf ws xk ye yt za zm zw"
	set := make(map[string]bool, 256)
	for _, code := range strings.Fields(list) {
		set[code] = true
	}
	return set
}()

// names are the spellings beyond ISO 639 that release names and Arr
// metadata use.
var names = map[string]string{
	"german": "deu", "deutsch": "deu",
	"english":  "eng",
	"japanese": "jpn", "jp": "jpn",
	"french": "fra", "francais": "fra",
	"spanish": "spa", "espanol": "spa",
	"italian": "ita",
	"korean":  "kor",
	"chinese": "zho",
}

// codes lists the languages of ISO 639-1: the two-letter code, the 639-2/T
// code, and the 639-2/B code where it differs.
var codes = [...]struct{ alpha2, alpha3, bibliographic string }{
	{"aa", "aar", ""}, {"ab", "abk", ""}, {"ae", "ave", ""}, {"af", "afr", ""}, {"ak", "aka", ""},
	{"am", "amh", ""}, {"an", "arg", ""}, {"ar", "ara", ""}, {"as", "asm", ""}, {"av", "ava", ""},
	{"ay", "aym", ""}, {"az", "aze", ""}, {"ba", "bak", ""}, {"be", "bel", ""}, {"bg", "bul", ""},
	{"bi", "bis", ""}, {"bm", "bam", ""}, {"bn", "ben", ""}, {"bo", "bod", "tib"}, {"br", "bre", ""},
	{"bs", "bos", ""}, {"ca", "cat", ""}, {"ce", "che", ""}, {"ch", "cha", ""}, {"co", "cos", ""},
	{"cr", "cre", ""}, {"cs", "ces", "cze"}, {"cu", "chu", ""}, {"cv", "chv", ""}, {"cy", "cym", "wel"},
	{"da", "dan", ""}, {"de", "deu", "ger"}, {"dv", "div", ""}, {"dz", "dzo", ""}, {"ee", "ewe", ""},
	{"el", "ell", "gre"}, {"en", "eng", ""}, {"eo", "epo", ""}, {"es", "spa", ""}, {"et", "est", ""},
	{"eu", "eus", "baq"}, {"fa", "fas", "per"}, {"ff", "ful", ""}, {"fi", "fin", ""}, {"fj", "fij", ""},
	{"fo", "fao", ""}, {"fr", "fra", "fre"}, {"fy", "fry", ""}, {"ga", "gle", ""}, {"gd", "gla", ""},
	{"gl", "glg", ""}, {"gn", "grn", ""}, {"gu", "guj", ""}, {"gv", "glv", ""}, {"ha", "hau", ""},
	{"he", "heb", ""}, {"hi", "hin", ""}, {"ho", "hmo", ""}, {"hr", "hrv", ""}, {"ht", "hat", ""},
	{"hu", "hun", ""}, {"hy", "hye", "arm"}, {"hz", "her", ""}, {"ia", "ina", ""}, {"id", "ind", ""},
	{"ie", "ile", ""}, {"ig", "ibo", ""}, {"ii", "iii", ""}, {"ik", "ipk", ""}, {"io", "ido", ""},
	{"is", "isl", "ice"}, {"it", "ita", ""}, {"iu", "iku", ""}, {"ja", "jpn", ""}, {"jv", "jav", ""},
	{"ka", "kat", "geo"}, {"kg", "kon", ""}, {"ki", "kik", ""}, {"kj", "kua", ""}, {"kk", "kaz", ""},
	{"kl", "kal", ""}, {"km", "khm", ""}, {"kn", "kan", ""}, {"ko", "kor", ""}, {"kr", "kau", ""},
	{"ks", "kas", ""}, {"ku", "kur", ""}, {"kv", "kom", ""}, {"kw", "cor", ""}, {"ky", "kir", ""},
	{"la", "lat", ""}, {"lb", "ltz", ""}, {"lg", "lug", ""}, {"li", "lim", ""}, {"ln", "lin", ""},
	{"lo", "lao", ""}, {"lt", "lit", ""}, {"lu", "lub", ""}, {"lv", "lav", ""}, {"mg", "mlg", ""},
	{"mh", "mah", ""}, {"mi", "mri", "mao"}, {"mk", "mkd", "mac"}, {"ml", "mal", ""}, {"mn", "mon", ""},
	{"mr", "mar", ""}, {"ms", "msa", "may"}, {"mt", "mlt", ""}, {"my", "mya", "bur"}, {"na", "nau", ""},
	{"nb", "nob", ""}, {"nd", "nde", ""}, {"ne", "nep", ""}, {"ng", "ndo", ""}, {"nl", "nld", "dut"},
	{"nn", "nno", ""}, {"no", "nor", ""}, {"nr", "nbl", ""}, {"nv", "nav", ""}, {"ny", "nya", ""},
	{"oc", "oci", ""}, {"oj", "oji", ""}, {"om", "orm", ""}, {"or", "ori", ""}, {"os", "oss", ""},
	{"pa", "pan", ""}, {"pi", "pli", ""}, {"pl", "pol", ""}, {"ps", "pus", ""}, {"pt", "por", ""},
	{"qu", "que", ""}, {"rm", "roh", ""}, {"rn", "run", ""}, {"ro", "ron", "rum"}, {"ru", "rus", ""},
	{"rw", "kin", ""}, {"sa", "san", ""}, {"sc", "srd", ""}, {"sd", "snd", ""}, {"se", "sme", ""},
	{"sg", "sag", ""}, {"si", "sin", ""}, {"sk", "slk", "slo"}, {"sl", "slv", ""}, {"sm", "smo", ""},
	{"sn", "sna", ""}, {"so", "som", ""}, {"sq", "sqi", "alb"}, {"sr", "srp", ""}, {"ss", "ssw", ""},
	{"st", "sot", ""}, {"su", "sun", ""}, {"sv", "swe", ""}, {"sw", "swa", ""}, {"ta", "tam", ""},
	{"te", "tel", ""}, {"tg", "tgk", ""}, {"th", "tha", ""}, {"ti", "tir", ""}, {"tk", "tuk", ""},
	{"tl", "tgl", ""}, {"tn", "tsn", ""}, {"to", "ton", ""}, {"tr", "tur", ""}, {"ts", "tso", ""},
	{"tt", "tat", ""}, {"tw", "twi", ""}, {"ty", "tah", ""}, {"ug", "uig", ""}, {"uk", "ukr", ""},
	{"ur", "urd", ""}, {"uz", "uzb", ""}, {"ve", "ven", ""}, {"vi", "vie", ""}, {"vo", "vol", ""},
	{"wa", "wln", ""}, {"wo", "wol", ""}, {"xh", "xho", ""}, {"yi", "yid", ""}, {"yo", "yor", ""},
	{"za", "zha", ""}, {"zh", "zho", "chi"}, {"zu", "zul", ""},
	// Common ISO 639-2/3 media languages without an ISO 639-1 two-letter code.
	{"", "fil", ""}, {"", "yue", ""},
}
