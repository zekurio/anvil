package language

import "testing"

func TestNormalize(t *testing.T) {
	for value, want := range map[string]string{
		"":        "",
		"und":     "",
		"Unknown": "",
		"de":      "deu",
		"GER":     "deu",
		"deu":     "deu",
		"Deutsch": "deu",
		"pt":      "por",
		"pt-BR":   "por",
		"pt_br":   "por",
		"dut":     "nld",
		"nl":      "nld",
		"chi":     "zho",
		"jp":      "jpn",
		// What it does not know passes through, as a stream tag may hold
		// anything.
		"xx":      "xx",
		"tlh":     "tlh",
		"mis-foo": "mis",
	} {
		if got := Normalize(value); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestCodeKnowsOnlyLanguages(t *testing.T) {
	for value, want := range map[string]string{
		"en": "eng", "fre": "fra", "zh-TW": "zho", "zh-Hans": "zho", "zh-Hans-CN": "zho",
		"pt-BR": "por", "pt_br": "por", "es-419": "spa", "en-UK": "eng",
		"english": "eng", "hi": "hin", "fil": "fil", "yue": "yue",
	} {
		if got, ok := Code(value); !ok || got != want {
			t.Errorf("Code(%q) = %q, %t, want %q, true", value, got, ok, want)
		}
	}
	for _, value := range []string{
		"", "und", "forced", "sdh", "xx", "extended", "1080p",
		// Hyphenated or underscored suffixes that are not BCP 47 script/region subtags.
		"en-forced", "en_forced", "en-sdh", "en-hi", "en-cc", "en-commentary", "en-2",
		"hi-res", "no-subs", "it-temp", "english-us", "zh-CN-Hans", "en-", "en--us",
	} {
		if got, ok := Code(value); ok {
			t.Errorf("Code(%q) = %q, true, want it unknown", value, got)
		}
	}
}

func TestBibliographic(t *testing.T) {
	for code, want := range map[string]string{"deu": "ger", "fra": "fre", "zho": "chi", "eng": "eng", "por": "por", "tlh": "tlh"} {
		if got := Bibliographic(code); got != want {
			t.Errorf("Bibliographic(%q) = %q, want %q", code, got, want)
		}
	}
}

// Every code must be distinct, or one language would shadow another.
func TestCodesAreDistinct(t *testing.T) {
	seen := make(map[string]string)
	for _, entry := range codes {
		for _, code := range []string{entry.alpha2, entry.alpha3, entry.bibliographic} {
			if code == "" {
				continue
			}
			if other, dup := seen[code]; dup && other != entry.alpha3 {
				t.Errorf("code %q names both %q and %q", code, other, entry.alpha3)
			}
			seen[code] = entry.alpha3
		}
	}
}
