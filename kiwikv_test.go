package kiwikv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// These check what the client sends and how it reads answers, against a local fake server.

type call struct {
	method, path, body string
	header             http.Header
}

func fake(t *testing.T, answer func(call, http.ResponseWriter)) (*Client, *[]call) {
	t.Helper()
	calls := &[]call{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c := call{r.Method, r.RequestURI, string(body), r.Header}
		if r.ContentLength >= 0 {
			c.header.Set("Content-Length", fmt.Sprint(r.ContentLength))
		}
		*calls = append(*calls, c)
		answer(c, w)
	}))
	t.Cleanup(s.Close)
	kv, err := New("kiwi_test", WithBaseURL(s.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	return kv, calls
}

func send(w http.ResponseWriter, status int, body string, header ...string) {
	w.Header()["Content-Type"] = nil
	for i := 0; i < len(header); i += 2 {
		w.Header().Set(header[i], header[i+1])
	}
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func same(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

var ctx = context.Background()

func TestReads(t *testing.T) {
	kv, calls := fake(t, func(c call, w http.ResponseWriter) {
		if strings.Contains(c.path, "missing") {
			send(w, 404, "not found")
			return
		}
		send(w, 200, `{"a":"é"}`, "Content-Type", "application/json", "X-Version-Id", "v1", "X-Updated-At", "2026-01-01T00:00:00.5Z", "Kiwi-Expires-At", "2000000000")
	})
	e, err := kv.GetVersion(ctx, "k", "v 1")
	must(t, err)
	var v map[string]string
	must(t, e.JSON(&v))
	same(t, v, map[string]string{"a": "é"})
	same(t, e.String(), `{"a":"é"}`)
	same(t, e.VersionID, "v1")
	same(t, e.UpdatedAt, time.Date(2026, 1, 1, 0, 0, 0, 5e8, time.UTC))
	same(t, e.ExpiresAt.Unix(), int64(2000000000))
	same(t, (*calls)[0].path, "/kv/k?version=v+1")
	same(t, (*calls)[0].header.Get("Authorization"), "Bearer kiwi_test")

	_, err = kv.Get(ctx, "missing")
	same(t, errors.Is(err, ErrNotFound), true)
	for key, want := range map[string]bool{"missing": false, "k": true} {
		has, err := kv.Has(ctx, key)
		must(t, err)
		same(t, has, want)
	}
	same(t, strings.Contains(fmt.Sprintf("%v %+v", kv, kv), "kiwi_test"), false)
}

func TestKeys(t *testing.T) {
	kv, calls := fake(t, func(_ call, w http.ResponseWriter) { send(w, 200, "x") })
	_, err := kv.Get(ctx, "user:1 é?#%+&")
	must(t, err)
	same(t, (*calls)[0].path, "/kv/user:1%20%C3%A9%3F%23%25+&")
	for _, bad := range []string{"", "a/b", ".", "..", strings.Repeat("é", 257)} {
		if _, err := kv.Get(ctx, bad); err == nil {
			t.Fatalf("took the key %q", bad)
		}
	}
	same(t, len(*calls), 1)
}

func TestPut(t *testing.T) {
	kv, calls := fake(t, func(_ call, w http.ResponseWriter) { send(w, 200, "", "X-Version-Id", "v2") })
	saved, err := kv.Put(ctx, "k", "text", &PutOptions{IfMatch: "v1", ExpiresIn: 1500 * time.Millisecond, MaxVersions: 3})
	must(t, err)
	same(t, saved, VersionInfo{VersionID: "v2"})
	_, err = kv.Put(ctx, "k", map[string]any{"s": "é<b>"}, &PutOptions{OnlyIfNew: true, ExpiresAt: time.Unix(2e9, 0), MaxVersions: DefaultVersions})
	must(t, err)
	one, two := (*calls)[0], (*calls)[1]
	same(t, []string{one.method, one.body, one.header.Get("Content-Type"), one.header.Get("If-Match"), one.header.Get("Kiwi-Expires-In"), one.header.Get("Kiwi-Max-Versions"), one.header.Get("If-None-Match")},
		[]string{"PUT", "text", "text/plain; charset=utf-8", "v1", "2", "3", ""})
	same(t, []string{two.body, two.header.Get("Content-Type"), two.header.Get("If-None-Match"), two.header.Get("Kiwi-Expires-At"), two.header.Get("Kiwi-Max-Versions")},
		[]string{`{"s":"é<b>"}`, "application/json", "*", "2000000000", "default"})

	name := filepath.Join(t.TempDir(), "f")
	must(t, os.WriteFile(name, []byte("skip"+strings.Repeat("x", 300_000)), 0o600))
	f, err := os.Open(name)
	must(t, err)
	defer f.Close()
	_, err = f.Seek(4, io.SeekStart)
	must(t, err)
	r, w := io.Pipe()
	go func() { io.WriteString(w, "piped"); w.Close() }()
	for _, c := range []struct {
		value      any
		body, kind string
	}{
		{[]byte{1, 255}, "\x01\xff", "application/octet-stream"},
		{f, strings.Repeat("x", 300_000), "application/octet-stream"},
		{f, "", "application/octet-stream"}, // nothing left to read
		{r, "piped", "application/octet-stream"},
		{bytes.NewBufferString("buf"), "buf", "application/octet-stream"},
		{"", "", "text/plain; charset=utf-8"},
		{nil, "null", "application/json"},
		{json.RawMessage(`[1]`), "[1]", "application/json"},
	} {
		_, err := kv.Put(ctx, "k", c.value, nil)
		must(t, err)
		got := (*calls)[len(*calls)-1]
		if got.body != c.body || got.header.Get("Content-Type") != c.kind || got.header.Get("Content-Length") != fmt.Sprint(len(c.body)) {
			t.Fatalf("%T: sent %d bytes as %s", c.value, len(got.body), got.header.Get("Content-Type"))
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal("Put closed the caller's file:", err)
	}
	if _, err := kv.Put(ctx, "k", func() {}, nil); err == nil {
		t.Fatal("saved a func")
	}
}

func TestRefusals(t *testing.T) {
	kv, _ := fake(t, func(c call, w http.ResponseWriter) {
		switch c.method {
		case "PUT":
			send(w, 412, "version changed\n")
		case "DELETE":
			send(w, 403, `{"status":"denied","message":"read-only key"}`, "Content-Type", "application/json")
		case "HEAD":
			send(w, 401, "")
		default:
			send(w, 429, "slow down", "Retry-After", "7")
		}
	})
	_, err := kv.Put(ctx, "k", "v", nil)
	same(t, errors.Is(err, ErrConflict), true)
	same(t, err.Error(), "kiwikv: version changed (412)")
	err = kv.Delete(ctx, "k")
	same(t, errors.Is(err, ErrReadOnly), true)
	same(t, err.Error(), "kiwikv: read-only key (403)")
	_, err = kv.Usage(ctx)
	var e *Error
	same(t, errors.As(err, &e) && errors.Is(err, ErrRateLimited) && !errors.Is(err, ErrConflict), true)
	same(t, e.RetryAfter, 7*time.Second)
	_, err = kv.Has(ctx, "k")
	same(t, err.Error(), "kiwikv answered 401 Unauthorized")
	if _, err := New(""); err == nil {
		t.Fatal("took an empty key")
	}
}

func TestCountsVersionsPagesAndUsage(t *testing.T) {
	kv, calls := fake(t, func(c call, w http.ResponseWriter) {
		switch {
		case strings.HasSuffix(c.path, "/incr"):
			send(w, 200, "6\n")
		case strings.HasSuffix(c.path, "/versions"):
			send(w, 200, `[{"VersionID":"v2","ETag":"","LastModified":"2026-01-02T00:00:00Z","IsDeleteMarker":true,"Size":3}]`)
		case c.path == "/usage":
			send(w, 200, `{"plan":"free","month":"2026-12","used":5,"storage":{"used":5,"included":1000000000,"cap":7},"requests":{"used":2},"downloads":{"used":1,"included":"unlimited"},"more":1}`)
		case strings.Contains(c.path, "cursor=c1"):
			send(w, 200, `{"keys":[{"Key":"b","Size":1,"LastModified":"2026-01-02T00:00:00Z","VersionID":"v"}],"cursor":null}`)
		default:
			send(w, 200, `{"keys":[{"Key":"a","Size":1,"LastModified":"2026-01-02T00:00:00Z","VersionID":"v"}],"cursor":"c1"}`)
		}
	})
	n, err := kv.Incr(ctx, "n", 5, nil)
	must(t, err)
	same(t, n, int64(6))
	same(t, (*calls)[0].method+(*calls)[0].body, "POST5")
	vs, err := kv.Versions(ctx, "doc")
	must(t, err)
	same(t, vs, []KeyVersion{{"v2", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), true, 3}})
	var keys []string
	for k, err := range kv.Keys(ctx, "p") {
		must(t, err)
		keys = append(keys, k.Key)
	}
	same(t, keys, []string{"a", "b"})
	same(t, (*calls)[3].path, "/kv?cursor=c1&prefix=p")
	u, err := kv.Usage(ctx)
	must(t, err)
	same(t, []any{u.Plan, u.Storage.Used, *u.Storage.Included, u.Requests.Included, u.Downloads.Included}, []any{"free", int64(5), int64(1e9), (*int64)(nil), (*int64)(nil)})
	same(t, strings.Contains(string(u.Raw), `"more":1`), true)
}

func TestDoStaysOnTheSameHost(t *testing.T) {
	kv, calls := fake(t, func(_ call, w http.ResponseWriter) { send(w, 200, "x") })
	for i, want := range []string{"/usage", "/usage", "/@other.test/x", "/.other.test/x"} {
		path := []string{"/usage", "usage", "@other.test/x", ".other.test/x"}[i]
		res, err := kv.Do(ctx, http.MethodGet, path, nil, nil)
		must(t, err)
		res.Body.Close()
		same(t, (*calls)[i].path, want)
	}
}

func TestConnect(t *testing.T) {
	polls := 0
	kv, calls := fake(t, func(c call, w http.ResponseWriter) {
		if c.path == "/agent/connect" {
			send(w, 201, `{"code":"ABCD-1234","url":"https://kv.test/connect","token":"t","expiresIn":600,"interval":0}`)
			return
		}
		if polls++; polls < 2 {
			send(w, 202, `{}`)
			return
		}
		send(w, 200, `{"apiKey":"kiwi_new","keyId":"k1","namespace":"default","readOnly":true}`)
	})
	var seen ConnectRequest
	got, err := Connect(ctx, "bot", func(r ConnectRequest) error { seen = r; return nil }, WithBaseURL(kv.baseURL))
	must(t, err)
	same(t, seen, ConnectRequest{"ABCD-1234", "https://kv.test/connect", 10 * time.Minute})
	same(t, []any{got.APIKey, got.KeyID, got.Namespace, got.ReadOnly, got.Client.apiKey}, []any{"kiwi_new", "k1", "default", true, "kiwi_new"})
	same(t, []string{(*calls)[0].body, (*calls)[1].body, (*calls)[0].header.Get("Authorization")}, []string{`{"name":"bot"}`, `{"token":"t"}`, ""})

	stopped, stop := context.WithCancel(ctx)
	polls = -1000
	_, err = Connect(stopped, "", func(ConnectRequest) error { stop(); return nil }, WithBaseURL(kv.baseURL))
	same(t, errors.Is(err, context.Canceled), true)
}
