package browserlogin

import "testing"

func TestPickSelectsSessionDomain(t *testing.T) {
	all := []cdpCookie{
		{Name: "ndus", Value: "abc", Domain: ".terabox.com"},
		{Name: "lang", Value: "en", Domain: ".terabox.com"},
		{Name: "other", Value: "zzz", Domain: ".example.com"},
		{Name: "bad", Value: "a;b", Domain: ".terabox.com"},
	}
	r := pick(all)
	if r == nil || r.Cookie != "lang=en; ndus=abc" || r.Domain != "terabox.com" {
		t.Fatalf("unexpected: %+v", r)
	}
	if pick([]cdpCookie{{Name: "ndus", Value: "", Domain: ".terabox.com"}}) != nil {
		t.Fatal("empty ndus must not count as logged in")
	}
}
