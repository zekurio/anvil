package webapi

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
)

func TestCrossOriginComparesSchemeHostAndDefaultPort(t *testing.T) {
	for _, test := range []struct {
		name    string
		host    string
		tls     bool
		headers map[string]string
		origin  string
		refused bool
	}{
		{name: "same host", host: "anvil.lan:8484", origin: "http://anvil.lan:8484"},
		{name: "explicit default port", host: "anvil.lan", tls: true, origin: "https://anvil.lan:443"},
		{name: "request with the default port", host: "anvil.lan:443", tls: true, origin: "https://anvil.lan"},
		{name: "http origin against TLS", host: "anvil.lan", tls: true, origin: "http://anvil.lan", refused: true},
		{name: "http origin behind an https proxy", host: "anvil.lan", headers: map[string]string{"X-Forwarded-Proto": "https"}, origin: "http://anvil.lan", refused: true},
		{name: "unknown scheme", host: "anvil.lan", origin: "https://anvil.lan"},
		{
			name: "first forwarded entries", host: "127.0.0.1:8484",
			headers: map[string]string{"X-Forwarded-Proto": " https , http", "X-Forwarded-Host": " media.example:443 , internal"},
			origin:  "https://media.example",
		},
		{
			name: "a later forwarded host", host: "127.0.0.1:8484",
			headers: map[string]string{"X-Forwarded-Host": "internal, media.example"},
			origin:  "http://media.example", refused: true,
		},
		{name: "other port", host: "anvil.lan", origin: "http://anvil.lan:8080", refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("POST", "/api/v1/flows", nil)
			request.Host = test.host
			if test.tls {
				request.TLS = &tls.ConnectionState{}
			}
			for name, value := range test.headers {
				request.Header.Set(name, value)
			}
			request.Header.Set("Origin", test.origin)
			if refused := crossOrigin(request) != ""; refused != test.refused {
				t.Fatalf("crossOrigin refused = %t, want %t", refused, test.refused)
			}
		})
	}
}

func TestSessionCookieIsSecureBehindAnHTTPSProxy(t *testing.T) {
	request := httptest.NewRequest("POST", "/api/v1/session", nil)
	request.Header.Set("X-Forwarded-Proto", "https, http")
	if !sessionCookieFor(request, "", "token").Secure {
		t.Fatal("cookie is not Secure behind a proxy that says https first")
	}
	request.Header.Set("X-Forwarded-Proto", "http, https")
	if sessionCookieFor(request, "", "token").Secure {
		t.Fatal("cookie is Secure although the browser used http")
	}
}
