package store

import (
	"strings"
	"testing"
)

func TestSubstrateWithDefaults(t *testing.T) {
	t.Parallel()
	got := SubstrateSettings{}.WithDefaults("https://pergent.example.com")
	if got.Address != DefaultSubstrateAddress {
		t.Errorf("Address = %q, want %q", got.Address, DefaultSubstrateAddress)
	}
	if got.CallbackURL != "https://pergent.example.com" {
		t.Errorf("CallbackURL = %q, want the given URL", got.CallbackURL)
	}
	set := SubstrateSettings{Address: "a.b:1", CallbackURL: "http://x:9", Atespace: "team"}.WithDefaults("https://other")
	if set.Address != "a.b:1" || set.CallbackURL != "http://x:9" || set.Atespace != "team" {
		t.Errorf("set values changed: %+v", set)
	}
}

func TestSubstrateCheck(t *testing.T) {
	t.Parallel()
	good := SubstrateSettings{Atespace: "team", Address: "api.ate-system.svc:443", CallbackURL: "https://pergent.example.com"}
	for _, tc := range []struct {
		name string
		mod  func(*SubstrateSettings)
		want string // substring of the one reason; "" means none
	}{
		{"good", func(*SubstrateSettings) {}, ""},
		{"empty atespace", func(s *SubstrateSettings) { s.Atespace = "" }, "atespace"},
		{"empty address", func(s *SubstrateSettings) { s.Address = "" }, "address"},
		{"address without port", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc" }, "address"},
		{"address with scheme", func(s *SubstrateSettings) { s.Address = "https://api.ate-system.svc:443" }, "address"},
		{"empty callback", func(s *SubstrateSettings) { s.CallbackURL = "" }, "callback URL"},
		{"ftp callback", func(s *SubstrateSettings) { s.CallbackURL = "ftp://x" }, "callback URL"},
		{"callback with user info", func(s *SubstrateSettings) { s.CallbackURL = "https://u:p@x.example.com" }, "callback URL"},
		{"callback without host", func(s *SubstrateSettings) { s.CallbackURL = "https://" }, "callback URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := good
			tc.mod(&s)
			got := s.Check()
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("Check() = %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("Check() = %q, want one reason naming %q", got, tc.want)
			}
			if strings.Contains(got[0], "u:p") {
				t.Errorf("reason leaks user info: %q", got[0])
			}
		})
	}
	if got := (SubstrateSettings{}).Check(); len(got) != 3 {
		t.Errorf("empty settings gave %d reasons, want 3: %q", len(got), got)
	}
}
