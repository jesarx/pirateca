package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPIgnoresSpoofedForwardedFor(t *testing.T) {
	tests := []struct {
		name     string
		xRealIP  string
		xff      string
		remote   string
		expected string
	}{
		// nginx: X-Real-IP = $remote_addr y XFF = lo del cliente + $remote_addr.
		{"falso XFF del cliente", "189.156.251.193", "8.8.8.8, 189.156.251.193", "127.0.0.1:5000", "189.156.251.193"},
		{"sin X-Real-IP usa el último XFF", "", "8.8.8.8, 189.156.251.193", "127.0.0.1:5000", "189.156.251.193"},
		{"sin cabeceras usa la conexión", "", "", "203.0.113.9:4444", "203.0.113.9"},
		{"X-Real-IP basura", "no-es-ip", "", "203.0.113.9:4444", "203.0.113.9"},
		{"IPv6", "2001:db8::1", "", "127.0.0.1:5000", "2001:db8::1"},
	}
	for _, tc := range tests {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xRealIP != "" {
			r.Header.Set("X-Real-IP", tc.xRealIP)
		}
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := clientIP(r); got != tc.expected {
			t.Errorf("%s: clientIP = %q, se esperaba %q", tc.name, got, tc.expected)
		}
	}
}

func TestCountryHeaderIsOptIn(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("CF-IPCountry", "US")

	app := testApp()
	if got := app.countryFromHeaders(r); got != "" {
		t.Errorf("sin configurar, la cabecera del cliente no debe contar; dio %q", got)
	}
	app.config.countryHeader = "CF-IPCountry"
	if got := app.countryFromHeaders(r); got != "US" {
		t.Errorf("configurada, se esperaba US; dio %q", got)
	}
	r.Header.Set("CF-IPCountry", "T1")
	if got := app.countryFromHeaders(r); got != "" {
		t.Errorf("T1 (Tor) no es un país; dio %q", got)
	}
}

func TestCountable(t *testing.T) {
	const chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	app := testApp()
	app.sessionSecret = []byte("secreto-de-prueba-de-al-menos-32-caracteres")

	newReq := func(ua, lang string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/books", nil)
		r.Header.Set("User-Agent", ua)
		if lang != "" {
			r.Header.Set("Accept-Language", lang)
		}
		return r
	}

	if !app.countable(newReq(chrome, "es-MX,es;q=0.9")) {
		t.Error("un navegador normal debe contar")
	}
	if app.countable(newReq(chrome, "")) {
		t.Error("un User-Agent de navegador sin Accept-Language es un scraper")
	}
	for _, ua := range []string{
		"", "Mozilla/5.0 (compatible; GPTBot/1.2)", "python-requests/2.32", "Go-http-client/2.0",
		"Mozilla/5.0 HeadlessChrome/120.0", "facebookexternalhit/1.1", "Scrapy/2.11",
	} {
		if app.countable(newReq(ua, "en")) {
			t.Errorf("%q no debe contar", ua)
		}
	}

	pre := newReq(chrome, "es")
	pre.Header.Set("Sec-Purpose", "prefetch;prerender")
	if app.countable(pre) {
		t.Error("una precarga no es una visita")
	}

	admin := newReq(chrome, "es")
	rec := httptest.NewRecorder()
	app.setSessionCookie(rec, admin)
	for _, c := range rec.Result().Cookies() {
		admin.AddCookie(c)
	}
	if !app.isAuthenticated(admin) {
		t.Fatal("la cookie de prueba no autentica")
	}
	if app.countable(admin) {
		t.Error("las visitas del admin no deben contar")
	}
}
