package hub

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type fakeHub func(*http.Request) (*http.Response, error)

func (f fakeHub) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUser(t *testing.T) {
	reply := func(code int, body string) fakeHub {
		return func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/api/whoami-v2" || r.Header.Get("Authorization") != "Bearer hf_test" {
				t.Errorf("asked %s with %q", r.URL, r.Header.Get("Authorization"))
			}
			return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	for _, c := range []struct {
		name, user    string
		hub           fakeHub
		fails, denied bool
	}{
		{"valid", "ada", reply(200, `{"type":"user","name":"ada","orgs":[{"name":"other"}]}`), false, false},
		{"rejected", "", reply(401, `{"error":"Invalid username or password."}`), true, true},
		{"hub down", "", reply(503, ``), true, false},
		{"offline", "", func(*http.Request) (*http.Response, error) { return nil, errors.New("no route to host") }, true, false},
	} {
		user, err := (&Client{http: &http.Client{Transport: c.hub}, token: "hf_test"}).User(context.Background())
		if user != c.user || (err != nil) != c.fails || errors.Is(err, ErrToken) != c.denied {
			t.Errorf("%s: got %q, %v", c.name, user, err)
		}
	}
}
