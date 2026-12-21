package hub

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Device kinds, used by the web page to pick an icon.
const (
	KindPhone   = "phone"
	KindTablet  = "tablet"
	KindDesktop = "desktop"
)

// GuessName derives a default device name and kind from a User-Agent.
// touch reports whether the browser has a touch screen; iPadOS Safari sends a
// Mac User-Agent, so that is the only way to tell an iPad from a Mac.
func GuessName(ua string, touch bool) (name, kind string) {
	has := func(s string) bool { return strings.Contains(ua, s) }
	switch {
	case has("iPhone") || has("iPod"):
		return "iPhone", KindPhone
	case has("iPad") || (has("Macintosh") && touch):
		return "iPad", KindTablet
	case has("Android"):
		if has("Mobile") {
			return "Android 手機", KindPhone
		}
		return "Android 平板", KindTablet
	}

	name = "電腦"
	switch {
	case has("Windows"):
		name = "Windows 電腦"
	case has("Macintosh") || has("Mac OS X"):
		name = "Mac"
	case has("CrOS"):
		name = "Chromebook"
	case has("Linux"):
		name = "Linux 電腦"
	}
	// Two browsers on one computer are two devices; the browser tells them apart.
	if b := browserName(ua); b != "" {
		name += "（" + b + "）"
	}
	return name, KindDesktop
}

func browserName(ua string) string {
	has := func(s string) bool { return strings.Contains(ua, s) }
	switch {
	case has("Edg/"):
		return "Edge"
	case has("OPR/") || has("Opera"):
		return "Opera"
	case has("Firefox/"):
		return "Firefox"
	case has("Chrome/") || has("Chromium/"):
		return "Chrome"
	case has("Safari/"):
		return "Safari"
	}
	return ""
}

// MaxNameRunes limits device names.
const MaxNameRunes = 32

// CleanName tidies a user supplied device name: control characters are
// dropped, runs of white space become one space, and it is cut to
// MaxNameRunes. It returns "" if nothing usable is left.
func CleanName(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	space := false
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if unicode.IsControl(r) || r == '\u200b' || r == '\ufeff' {
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			n++
		}
		space = false
		if n >= MaxNameRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
