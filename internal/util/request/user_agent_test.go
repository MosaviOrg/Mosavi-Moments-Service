package request

import "testing"

// Only the format of the User-Agent is checked: an old, the newest and a far-future version are accepted alike, and a
// missing or malformed version is refused like any malformed header (never served a different response).
func TestCheckUserAgentFormat(t *testing.T) {
	accepted := []string{
		"Version/0.0.1 Build/1 OS/ios Language/en",
		"Version/1 Build/1 OS/android Language/ja-JP",
		"Version/2.0.0 Build/300 OS/ios Language/zh-Hans",
		"Version/99.0.1 Build/9 OS/android Language/ru",
		"Language/en Version/3.1", // order does not matter
	}

	for _, ua := range accepted {
		if err := CheckUserAgentFormat(ua); err != nil {
			t.Errorf("CheckUserAgentFormat(%q) = %v, want nil", ua, err)
		}
	}

	refused := []string{
		"",
		"Build/1 OS/ios Language/en",       // no version
		"Version/ Build/1 Language/en",     // empty version
		"Version/abc Build/1 Language/en",  // not numeric
		"Version/-1 Build/1 Language/en",   // not numeric
		"Version/2.0.0 Build/1 OS/ios",     // no language
		"Version/2.0.0 Build/1 Language/",  // empty language
		"curl/8.4.0",                       // not an app User-Agent
		"Mozilla/5.0 (Macintosh) Safari/1", // not an app User-Agent
	}

	for _, ua := range refused {
		if err := CheckUserAgentFormat(ua); err == nil {
			t.Errorf("CheckUserAgentFormat(%q) = nil, want an error", ua)
		}
	}
}
