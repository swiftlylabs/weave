package fuzz_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/swiftlylabs/weave/kv/memory"
	"github.com/swiftlylabs/weave/kv/studio"
)

const studioToken = "fuzz-token"

// FuzzStudioAPI sends arbitrary methods, targets, bodies and Host headers to the key-value studio. Requests must not
// panic or answer 5xx, JSON answers must be valid JSON, requests without the token must not succeed (except the
// page), and a Host that is neither localhost nor an IP address must be refused.
func FuzzStudioAPI(f *testing.F) {
	f.Add("GET", "/api/keys?prefix=a", "", "127.0.0.1:4984", true)
	f.Add("GET", "/api/key?key=a", "", "localhost", true)
	f.Add("PUT", "/api/key", `{"key":"a","value":{"enc":"text","v":"x"},"ttlSeconds":5}`, "127.0.0.1", true)
	f.Add("PUT", "/api/key", `{"key":"a","value":{"enc":"base64","v":"!!"}}`, "127.0.0.1", true)
	f.Add("DELETE", "/api/key?key=a", "", "127.0.0.1", true)
	f.Add("POST", "/api/op", `{"key":"h","op":"hset","field":"f","value":{"enc":"text","v":"x"}}`, "127.0.0.1", true)
	f.Add("POST", "/api/op", `{"key":"a","op":"xadd","fields":{"f":{"enc":"base64","v":"/w=="}}}`, "127.0.0.1", true)
	f.Add("POST", "/api/op", `{"key":"a","op":"expire","ttlSeconds":9223372036}`, "127.0.0.1", true)
	f.Add("POST", "/api/command", `{"command":"GET \"a"}`, "127.0.0.1", true)
	f.Add("GET", "/", "", "evil.example", false)
	f.Add("GET", "/api/keys", "", "127.0.0.1", false)
	f.Fuzz(func(t *testing.T, method, target, body, host string, withToken bool) {
		ctx := context.Background()
		s := memory.New()
		defer s.Close()
		if err := s.Set(ctx, "a", []byte("1"), 0); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, "http://127.0.0.1"+target, strings.NewReader(body))
		if err != nil {
			t.Skip()
		}
		req.Host = host
		if withToken {
			req.Header.Set("X-Weave-Token", studioToken)
		}
		rec := httptest.NewRecorder()
		studio.Handler(s, studioToken).ServeHTTP(rec, req)

		if rec.Code >= 500 {
			t.Fatalf("%s %s answered %d: %s", method, target, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "application/json") && !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s %s answered invalid JSON: %q", method, target, rec.Body.String())
		}
		isPage := req.Method == http.MethodGet && req.URL.Path == "/"
		if !withToken && !isPage && rec.Code >= 200 && rec.Code < 300 {
			t.Fatalf("%s %s without the token answered %d", method, target, rec.Code)
		}
		hostname := host
		if h, _, err := net.SplitHostPort(host); err == nil {
			hostname = h
		}
		if hostname != "localhost" && net.ParseIP(hostname) == nil && rec.Code >= 200 && rec.Code < 300 {
			t.Fatalf("%s %s with Host %q answered %d", method, target, host, rec.Code)
		}
	})
}
