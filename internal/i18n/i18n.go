// Package i18n provides bilingual English (en) and Finnish (fi) UI translations.
package i18n

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

const (
	// LangEN is the English language code.
	LangEN = "en"
	// LangFI is the Finnish language code.
	LangFI = "fi"
	// CookieName is the cookie storing the user's selected language.
	CookieName = "lang"
)

// Normalize normalizes a language code to either "fi" or "en" (defaulting to "en").
func Normalize(lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), LangFI) {
		return LangFI
	}
	return LangEN
}

// DetectLang selects the active language from the lang cookie or Accept-Language header.
// Per spec: defaults to "fi" if Accept-Language starts with "fi", otherwise "en".
func DetectLang(r *http.Request) string {
	if r == nil {
		return LangEN
	}
	if c, err := r.Cookie(CookieName); err == nil {
		switch strings.ToLower(strings.TrimSpace(c.Value)) {
		case LangFI:
			return LangFI
		case LangEN:
			return LangEN
		}
	}
	accept := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept-Language")))
	if strings.HasPrefix(accept, LangFI) {
		return LangFI
	}
	return LangEN
}

// T translates key in lang, formatting optional args via fmt.Sprintf.
// If key is missing, it returns "MISSING:" + key so missing translations are immediately visible.
func T(lang, key string, args ...any) string {
	cat := enMessages
	if Normalize(lang) == LangFI {
		cat = fiMessages
	}
	msg, ok := cat[key]
	if !ok {
		return "MISSING:" + key
	}
	if len(args) > 0 {
		return fmt.Sprintf(msg, args...)
	}
	return msg
}

// HasKey reports whether key exists in the catalogue for lang.
func HasKey(lang, key string) bool {
	cat := enMessages
	if Normalize(lang) == LangFI {
		cat = fiMessages
	}
	_, ok := cat[key]
	return ok
}

// Keys returns the sorted list of translation keys for lang.
func Keys(lang string) []string {
	cat := enMessages
	if Normalize(lang) == LangFI {
		cat = fiMessages
	}
	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
