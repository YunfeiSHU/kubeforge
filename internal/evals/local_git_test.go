package evals_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type localGit struct {
	*httptest.Server
	previous      string
	content, head atomic.Value
	merged        atomic.Bool
	pulls         atomic.Int32
}

func newLocalGit(t *testing.T, previous string) *localGit {
	g := &localGit{previous: previous}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(401)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/repos/local/fixture/")
		enc := json.NewEncoder(w)
		switch {
		case p == "git/ref/heads/main":
			w.Write([]byte(`{"object":{"sha":"base"}}`))
		case p == "git/refs" && r.Method == "POST":
			w.WriteHeader(201)
		case strings.HasPrefix(p, "contents/") && r.Method == "GET":
			if r.URL.Query().Get("ref") != "base" {
				t.Error("wrong base")
			}
			if g.previous == "" {
				w.WriteHeader(404)
				return
			}
			enc.Encode(map[string]any{"sha": "previous", "content": []byte(g.previous)})
		case strings.HasPrefix(p, "contents/") && r.Method == "PUT":
			var b struct {
				SHA     string
				Content []byte
				Branch  string
			}
			if json.NewDecoder(r.Body).Decode(&b) != nil {
				w.WriteHeader(400)
				return
			}
			if !strings.Contains(p, "/deployment-") || (g.previous != "" && b.SHA != "previous") {
				t.Error("missing stable path or CAS")
			}
			g.content.Store(string(b.Content))
			g.head.Store(b.Branch)
			w.WriteHeader(201)
		case p == "pulls" && r.Method == "POST":
			g.pulls.Add(1)
			enc.Encode(map[string]any{"number": 1, "html_url": "http://" + r.Host + "/local/fixture/pull/1"})
		case p == "pulls/1":
			enc.Encode(map[string]any{"merged": g.merged.Load(), "base": map[string]string{"ref": "main"}, "head": map[string]any{"ref": g.head.Load()}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.Close)
	return g
}
