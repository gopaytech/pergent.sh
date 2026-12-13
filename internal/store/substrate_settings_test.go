package store

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"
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

func TestSubstrateWithDefaultsTrims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   SubstrateSettings
		want SubstrateSettings
	}{
		{"set values are trimmed",
			SubstrateSettings{Atespace: "  team\t", Address: " a.b:1 ", CallbackURL: " http://x:9\n"},
			SubstrateSettings{Atespace: "team", Address: "a.b:1", CallbackURL: "http://x:9"}},
		{"spaces only is empty and takes the defaults",
			SubstrateSettings{Atespace: "   ", Address: "  ", CallbackURL: " "},
			SubstrateSettings{Address: DefaultSubstrateAddress, CallbackURL: "https://pergent.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in.WithDefaults(" https://pergent.example.com ")
			if got.Atespace != tc.want.Atespace || got.Address != tc.want.Address || got.CallbackURL != tc.want.CallbackURL {
				t.Errorf("WithDefaults = %+v, want %+v", got, tc.want)
			}
		})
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
		{"address with a space", func(s *SubstrateSettings) { s.Address = "api.ate-system .svc:443" }, "address"},
		{"address with a trailing space", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:443 " }, "address"},
		{"port zero", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:0" }, "address"},
		{"port too big", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:65536" }, "address"},
		{"port not a number", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:https" }, "address"},
		{"port with a sign", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:+443" }, "address"},
		{"empty port", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:" }, "address"},
		{"empty host", func(s *SubstrateSettings) { s.Address = ":443" }, "address"},
		{"lowest port", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:1" }, ""},
		{"highest port", func(s *SubstrateSettings) { s.Address = "api.ate-system.svc:65535" }, ""},
		{"ipv6 address", func(s *SubstrateSettings) { s.Address = "[2001:db8::1]:443" }, ""},
		{"empty callback", func(s *SubstrateSettings) { s.CallbackURL = "" }, "callback URL"},
		{"ftp callback", func(s *SubstrateSettings) { s.CallbackURL = "ftp://x" }, "callback URL"},
		{"callback with user info", func(s *SubstrateSettings) { s.CallbackURL = "https://u:p@x.example.com" }, "callback URL"},
		{"callback without host", func(s *SubstrateSettings) { s.CallbackURL = "https://" }, "callback URL"},
		{"callback is an IP", func(s *SubstrateSettings) { s.CallbackURL = "https://198.51.100.7" }, "callback URL"},
		{"callback with underscore", func(s *SubstrateSettings) { s.CallbackURL = "http://my_host:80" }, "callback URL"},
		{"callback port too big", func(s *SubstrateSettings) { s.CallbackURL = "https://pergent.example.com:99999" }, "callback URL"},
		{"callback port zero", func(s *SubstrateSettings) { s.CallbackURL = "https://pergent.example.com:0" }, "callback URL"},
		{"callback with a query", func(s *SubstrateSettings) { s.CallbackURL = "https://pergent.example.com/?a=1" }, "callback URL"},
		{"callback with an empty query", func(s *SubstrateSettings) { s.CallbackURL = "https://pergent.example.com/?" }, "callback URL"},
		{"callback with a fragment", func(s *SubstrateSettings) { s.CallbackURL = "https://pergent.example.com/#top" }, "callback URL"},
		{"callback with a path and port", func(s *SubstrateSettings) { s.CallbackURL = "http://pergent.svc:8080/base" }, ""},
		{"address with a path", func(s *SubstrateSettings) { s.Address = "a/b:443" }, "address"},
		{"address with an underscore", func(s *SubstrateSettings) { s.Address = "my_host:443" }, "address"},
		{"address in capitals", func(s *SubstrateSettings) { s.Address = "API.ate-system.svc:443" }, ""},
		{"address with digit labels", func(s *SubstrateSettings) { s.Address = "198.51.100.300:443" }, "address"},
		{"address is an IP", func(s *SubstrateSettings) { s.Address = "198.51.100.7:443" }, ""},
		{"atespace with a capital", func(s *SubstrateSettings) { s.Atespace = "Team" }, "atespace"},
		{"atespace with a dot", func(s *SubstrateSettings) { s.Atespace = "a.b" }, "atespace"},
		{"atespace with a space", func(s *SubstrateSettings) { s.Atespace = "a b" }, "atespace"},
		{"atespace of 63", func(s *SubstrateSettings) { s.Atespace = strings.Repeat("a", 63) }, ""},
		{"atespace of 64", func(s *SubstrateSettings) { s.Atespace = strings.Repeat("a", 64) }, "atespace"},
		{"good labels", func(s *SubstrateSettings) {
			s.WorkerLabels = map[string]string{"example.com/pool": "fast", "tier": ""}
		}, ""},
		{"label key with a space", func(s *SubstrateSettings) { s.WorkerLabels = map[string]string{"a b": "v"} }, "worker label"},
		{"empty label key", func(s *SubstrateSettings) { s.WorkerLabels = map[string]string{"": "v"} }, "worker label"},
		{"label value with a space", func(s *SubstrateSettings) { s.WorkerLabels = map[string]string{"a": "v w"} }, "worker label"},
		{"label value of 64", func(s *SubstrateSettings) { s.WorkerLabels = map[string]string{"a": strings.Repeat("v", 64)} }, "worker label"},
		{"11 labels", func(s *SubstrateSettings) {
			s.WorkerLabels = map[string]string{}
			for i := 0; i < 11; i++ {
				s.WorkerLabels[fmt.Sprintf("k%d", i)] = "v"
			}
		}, "at most 10 worker labels"},
		{"10 labels", func(s *SubstrateSettings) {
			s.WorkerLabels = map[string]string{}
			for i := 0; i < 10; i++ {
				s.WorkerLabels[fmt.Sprintf("k%d", i)] = "v"
			}
		}, ""},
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

// A callback URL from the config that Substrate can't use says to set it on
// the card; one typed on the card does not.
func TestSubstrateCheckBadConfigCallback(t *testing.T) {
	t.Parallel()
	typed := SubstrateSettings{Atespace: "team", CallbackURL: "https://198.51.100.7"}.WithDefaults("https://pergent.example.com")
	if got := typed.Check(); len(got) != 1 || strings.Contains(got[0], "config file") {
		t.Errorf("typed callback: %q", got)
	}
	cfg := SubstrateSettings{Atespace: "team"}.WithDefaults("https://198.51.100.7")
	if got := cfg.Check(); len(got) != 1 || !strings.Contains(got[0], "callback_url, or public_url when it is not set") || !strings.Contains(got[0], "Set the callback URL on the Substrate card in Global settings") {
		t.Errorf("config callback: %q", got)
	}
	if got := (SubstrateSettings{Atespace: "team"}).WithDefaults("https://pergent.example.com").Check(); len(got) != 0 {
		t.Errorf("good config callback: %q", got)
	}
}

// CheckValues leaves an empty field alone and refuses a value that does not
// parse.
func TestSubstrateCheckValues(t *testing.T) {
	t.Parallel()
	if got := (SubstrateSettings{}).CheckValues(); len(got) != 0 {
		t.Errorf("empty: %q", got)
	}
	if got := (SubstrateSettings{Atespace: "A", Address: "x", CallbackURL: "ftp://x"}).CheckValues(); len(got) != 3 {
		t.Errorf("3 bad values: %q", got)
	}
}

func TestSubstrateSettingsDefaultsEmptyAndOff(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	got, err := s.SubstrateSettings(ctx)
	if err != nil || got.Enabled || got.Address != "" || got.Atespace != "" || got.CallbackURL != "" || got.WorkerLabels != nil {
		t.Fatalf("new store = %+v, %v; want the zero value", got, err)
	}
}

func TestSaveSubstrateSettings(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	first := SubstrateSettings{Enabled: true, Address: "api.ate-system.svc:443", Atespace: "team",
		CallbackURL: "https://pergent.example.com", WorkerLabels: map[string]string{"pool": "review", "zone": "a"}}

	t.Run("first save", func(t *testing.T) {
		before, err := s.SaveSubstrateSettings(ctx, first, t0)
		if err != nil || before.Enabled || before.Atespace != "" || before.WorkerLabels != nil {
			t.Fatalf("Save = before %+v, %v; want the zero value", before, err)
		}
		got, err := s.SubstrateSettings(ctx)
		if err != nil || !got.Enabled || got.Address != first.Address || got.Atespace != "team" ||
			got.CallbackURL != first.CallbackURL || !maps.Equal(got.WorkerLabels, first.WorkerLabels) {
			t.Errorf("read = %+v, %v; want %+v", got, err, first)
		}
	})
	t.Run("second save returns the first", func(t *testing.T) {
		second := SubstrateSettings{Enabled: false, Address: "other.svc:8443", Atespace: "ops", CallbackURL: "http://x:9",
			WorkerLabels: map[string]string{"pool": "scan"}}
		before, err := s.SaveSubstrateSettings(ctx, second, t0.Add(time.Hour))
		if err != nil || before.Atespace != "team" || !before.Enabled || !maps.Equal(before.WorkerLabels, first.WorkerLabels) {
			t.Fatalf("Save = before %+v, %v; want the first values", before, err)
		}
		got, err := s.SubstrateSettings(ctx)
		if err != nil || got.Enabled || got.Address != "other.svc:8443" || !maps.Equal(got.WorkerLabels, second.WorkerLabels) {
			t.Errorf("read = %+v, %v; want %+v", got, err, second)
		}
	})
	t.Run("empty values are NULL", func(t *testing.T) {
		for _, labels := range []map[string]string{nil, {}} {
			if _, err := s.SaveSubstrateSettings(ctx, SubstrateSettings{Enabled: true, Atespace: "team", WorkerLabels: labels}, t0); err != nil {
				t.Fatalf("Save with labels %v: %v", labels, err)
			}
			got, err := s.SubstrateSettings(ctx)
			if err != nil || !got.Enabled || got.Address != "" || got.CallbackURL != "" || got.WorkerLabels != nil {
				t.Errorf("read after labels %v = %+v, %v; want no address, URL or labels", labels, got, err)
			}
			var nulls int
			if err := s.pool.QueryRow(ctx, `SELECT (substrate_address IS NULL)::int + (substrate_callback_url IS NULL)::int
				+ (substrate_worker_labels IS NULL)::int FROM repo_defaults WHERE id = 1`).Scan(&nulls); err != nil || nulls != 3 {
				t.Errorf("NULL columns after labels %v = %d, %v; want 3", labels, nulls, err)
			}
		}
	})
}

// The Substrate columns and the other repo_defaults columns are written by
// different calls, and neither call touches the other's columns.
func TestSubstrateSettingsKeepOtherDefaults(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	want := SubstrateSettings{Enabled: true, Address: "a.svc:443", Atespace: "team", CallbackURL: "https://p.example.com",
		WorkerLabels: map[string]string{"pool": "review"}}
	same := func(t *testing.T, step string) {
		t.Helper()
		got, err := s.SubstrateSettings(ctx)
		if err != nil || got.Enabled != want.Enabled || got.Address != want.Address || got.Atespace != want.Atespace ||
			got.CallbackURL != want.CallbackURL || !maps.Equal(got.WorkerLabels, want.WorkerLabels) {
			t.Errorf("after %s: SubstrateSettings = %+v, %v; want %+v", step, got, err, want)
		}
	}

	if _, err := s.SaveSubstrateSettings(ctx, want, t0); err != nil {
		t.Fatal(err)
	}
	// The admin defaults save, then the security switch, leave the 5 columns.
	if err := s.PutRepoDefaults(ctx, RepoDefaults{Approve: ptrTo(true), MaxTurns: ptrTo(30), Skills: nil}); err != nil {
		t.Fatal(err)
	}
	same(t, "PutRepoDefaults")
	if _, _, err := s.SetSecurityScansEnabled(ctx, false, "off", t0); err != nil {
		t.Fatal(err)
	}
	same(t, "SetSecurityScansEnabled")

	// The other way: a Substrate save leaves the defaults and the switch.
	d0, err := s.RepoDefaults(ctx)
	if err != nil || d0.Approve == nil || !*d0.Approve {
		t.Fatalf("RepoDefaults = %+v, %v", d0, err)
	}
	want = SubstrateSettings{Enabled: false, Atespace: "ops", WorkerLabels: map[string]string{"a": "b"}}
	if _, err := s.SaveSubstrateSettings(ctx, want, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d1, err := s.RepoDefaults(ctx)
	if err != nil || d1.Approve == nil || !*d1.Approve || d1.MaxTurns == nil || *d1.MaxTurns != 30 || !d1.UpdatedAt.Equal(d0.UpdatedAt) {
		t.Errorf("RepoDefaults after a Substrate save = %+v, %v; want %+v", d1, err, d0)
	}
	if on, err := s.SecurityScansEnabled(ctx); err != nil || on {
		t.Errorf("security switch after a Substrate save = %v, %v; want off", on, err)
	}
	same(t, "SaveSubstrateSettings")
}

// A save on a store with no repo_defaults row creates it; the admin defaults
// save then fills the same row without touching the Substrate columns.
func TestSubstrateSettingsFirstRowThenDefaults(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	if _, err := s.SaveSubstrateSettings(ctx, SubstrateSettings{Enabled: true, Atespace: "team"}, t0); err != nil {
		t.Fatal(err)
	}
	d, err := s.RepoDefaults(ctx)
	if err != nil || d.Approve != nil || d.Skills != nil {
		t.Errorf("RepoDefaults after a Substrate save = %+v, %v; want only NULLs", d, err)
	}
	if err := s.PutRepoDefaults(ctx, RepoDefaults{Approve: ptrTo(false)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SubstrateSettings(ctx); err != nil || !got.Enabled || got.Atespace != "team" {
		t.Errorf("SubstrateSettings = %+v, %v; want the saved values", got, err)
	}
}
