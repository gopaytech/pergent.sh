package endpoint

import (
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  string
		want Endpoint
		err  error
	}{
		"https default port": {"https://Pergent.Example.com/x", Endpoint{"https", "pergent.example.com", 443}, nil},
		"http default port":  {"http://pergent.svc", Endpoint{"http", "pergent.svc", 80}, nil},
		"port":               {"http://pergent.svc:8080/base", Endpoint{"http", "pergent.svc", 8080}, nil},
		"trailing dot":       {"https://pergent.example.com./", Endpoint{"https", "pergent.example.com", 443}, nil},
		"empty":              {" ", Endpoint{}, ErrEmpty},
		"ftp":                {"ftp://x.example.com", Endpoint{}, ErrScheme},
		"no scheme":          {"pergent.example.com", Endpoint{}, ErrScheme},
		"user info":          {"https://u:p@x.example.com", Endpoint{}, ErrUserInfo},
		"no host":            {"https://", Endpoint{}, ErrNoHost},
		"ipv4":               {"https://198.51.100.7", Endpoint{}, ErrHost},
		"ipv6":               {"https://[2001:db8::1]:443", Endpoint{}, ErrHost},
		"underscore":         {"http://my_host:80", Endpoint{}, ErrHost},
		"wildcard":           {"https://*.example.com", Endpoint{}, ErrHost},
		"port too big":       {"https://x.example.com:99999", Endpoint{}, ErrPort},
		"port zero":          {"https://x.example.com:0", Endpoint{}, ErrPort},
		"empty port":         {"https://x.example.com:", Endpoint{}, ErrPort},
		"query":              {"https://x.example.com/?a=1", Endpoint{}, ErrExtra},
		"empty query":        {"https://x.example.com/?", Endpoint{}, ErrExtra},
		"fragment":           {"https://x.example.com/#top", Endpoint{}, ErrExtra},
		"empty fragment":     {"https://x.example.com/#", Endpoint{}, ErrExtra},
	} {
		got, err := Parse(tc.raw)
		if !errors.Is(err, tc.err) || got != tc.want {
			t.Errorf("%s: Parse(%q) = %+v, %v; want %+v, %v", name, tc.raw, got, err, tc.want, tc.err)
		}
		if err != nil && strings.Contains(err.Error(), "example") {
			t.Errorf("%s: error repeats the URL: %v", name, err)
		}
	}
}
