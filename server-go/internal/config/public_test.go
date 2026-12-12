package config

import "testing"

func TestInternalURL(t *testing.T) {
	for u, internal := range map[string]bool{
		"http://emby-openlist:5244":      true,
		"http://127.0.0.1:15244":         true,
		"http://192.168.1.2:5244":        true,
		"http://172.18.0.1:5244":         true,
		"http://localhost:5244":          true,
		"https://media.example.com:8920": false,
		"https://203.0.113.7:8920":       false,
		"":                               true,
	} {
		if got := InternalURL(u) != ""; got != internal {
			t.Errorf("%q: internal=%v, want %v", u, got, internal)
		}
	}
}
