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
// as one part of a file name: ok is false for anything but a known code or
// name.
func Code(value string) (code string, ok bool) {
	code = Normalize(value)
	if code == "" {
		return "", false
	}
	_, ok = bibliographic[code]
	return code, ok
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

// known maps every spelling Normalize accepts to its ISO 639-2/T code, and
// bibliographic maps each of those codes to its 639-2/B form.
var known, bibliographic = func() (map[string]string, map[string]string) {
	spellings := make(map[string]string, 3*len(codes)+len(names))
	forms := make(map[string]string, len(codes))
	for _, entry := range codes {
		spellings[entry.alpha2] = entry.alpha3
		spellings[entry.alpha3] = entry.alpha3
		forms[entry.alpha3] = entry.alpha3
		if entry.bibliographic != "" {
			spellings[entry.bibliographic] = entry.alpha3
			forms[entry.alpha3] = entry.bibliographic
		}
	}
	for name, code := range names {
		spellings[name] = code
	}
	return spellings, forms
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
}
